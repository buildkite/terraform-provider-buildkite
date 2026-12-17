package buildkite

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/go-retryablehttp"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"golang.org/x/sync/singleflight"
)

const workloadIdentityTokenExpiryBuffer = 60 * time.Second

var errWorkloadTokenLookupExpired = errors.New("workload identity token exchange ran out of time")

type workloadIdentityTokenSource struct {
	httpClient    *http.Client
	agentBin      string
	clientID      string
	oidcTokenFile string
	scopes        []string
	scope         string
	lifetime      int64
	oauthURL      string
	userAgent     string
	readTimeout   time.Duration
	backoff       time.Duration

	mu          sync.Mutex
	accessToken string
	refreshAt   time.Time
	lookup      singleflight.Group
}

type tokenSourceError struct {
	err error
}

func (e *tokenSourceError) Error() string { return e.err.Error() }
func (e *tokenSourceError) Unwrap() error { return e.err }

type retryableTokenError struct {
	err error
}

func (e *retryableTokenError) Error() string { return e.err.Error() }
func (e *retryableTokenError) Unwrap() error { return e.err }

type tokenHTTPError struct {
	statusCode int
	retryAfter *time.Duration
	msg        string
}

func (e *tokenHTTPError) Error() string { return e.msg }

func unknownWorkloadIdentityTokenFunc(context.Context) (string, error) {
	return "", errors.New("cannot authenticate with workload_identity: provider configuration contains unknown values during plan")
}

func configureWorkloadIdentity(
	ctx context.Context,
	data providerModel,
	apiToken string,
	ua string,
	diags *diag.Diagnostics,
) func(context.Context) (string, error) {
	envClientID := strings.TrimSpace(os.Getenv("BUILDKITE_WORKLOAD_IDENTITY_CLIENT_ID"))
	envOIDCTokenFile := strings.TrimSpace(os.Getenv("BUILDKITE_OIDC_TOKEN_FILE"))
	if data.WorkloadIdentity.IsNull() && envClientID == "" && envOIDCTokenFile == "" {
		return nil
	}

	if apiToken != "" || data.ApiToken.IsUnknown() || (!data.ApiToken.IsNull() && !data.WorkloadIdentity.IsNull()) {
		diags.AddError(
			"Conflicting authentication configuration",
			"workload_identity conflicts with api_token and BUILDKITE_API_TOKEN; configure only one authentication method.",
		)
		return nil
	}

	if data.WorkloadIdentity.IsUnknown() || data.OAuthURL.IsUnknown() {
		return unknownWorkloadIdentityTokenFunc
	}

	var wi providerWorkloadIdentityModel
	if !data.WorkloadIdentity.IsNull() {
		diags.Append(data.WorkloadIdentity.As(ctx, &wi, basetypes.ObjectAsOptions{})...)
		if diags.HasError() {
			return nil
		}
	}

	if wi.ClientID.IsUnknown() || wi.OIDCTokenFile.IsUnknown() || wi.Scopes.IsUnknown() || wi.Lifetime.IsUnknown() {
		return unknownWorkloadIdentityTokenFunc
	}

	var scopes []string
	if !wi.Scopes.IsNull() {
		for _, elem := range wi.Scopes.Elements() {
			if elem.IsUnknown() {
				return unknownWorkloadIdentityTokenFunc
			}
		}
		diags.Append(wi.Scopes.ElementsAs(ctx, &scopes, false)...)
		if diags.HasError() {
			return nil
		}
	}

	var lifetime int64
	if !wi.Lifetime.IsNull() {
		lifetime = wi.Lifetime.ValueInt64()
	}

	clientID := envClientID
	if wi.ClientID.ValueString() != "" {
		clientID = wi.ClientID.ValueString()
	}

	oidcTokenFile := envOIDCTokenFile
	if wi.OIDCTokenFile.ValueString() != "" {
		oidcTokenFile = wi.OIDCTokenFile.ValueString()
	}

	oauthURL := defaultOAuthEndpoint
	if data.OAuthURL.ValueString() != "" {
		oauthURL = data.OAuthURL.ValueString()
	} else if v, ok := os.LookupEnv("BUILDKITE_OAUTH_URL"); ok {
		oauthURL = v
	}

	readTimeout, timeoutDiags := data.Timeouts.Read(ctx, DefaultTimeout)
	diags.Append(timeoutDiags...)
	if diags.HasError() {
		return nil
	}

	src, err := newWorkloadIdentityTokenSource(
		clientID,
		oidcTokenFile,
		strings.TrimSpace(oauthURL),
		ua,
		scopes,
		lifetime,
		effectiveTimeout(readTimeout),
	)
	if err != nil {
		diags.AddError("Invalid workload_identity configuration", err.Error())
		return nil
	}

	return src.Token
}

func newWorkloadIdentityTokenSource(
	clientID string,
	oidcTokenFile string,
	oauthURL string,
	userAgent string,
	scopes []string,
	lifetime int64,
	readTimeout time.Duration,
) (*workloadIdentityTokenSource, error) {
	if clientID == "" {
		return nil, errors.New("workload_identity.client_id or BUILDKITE_WORKLOAD_IDENTITY_CLIENT_ID must be set")
	}

	parsedOAuthURL, err := url.Parse(oauthURL)
	if err != nil || (parsedOAuthURL.Scheme != "http" && parsedOAuthURL.Scheme != "https") || parsedOAuthURL.Host == "" || parsedOAuthURL.Fragment != "" {
		return nil, fmt.Errorf("invalid oauth_url %q: must be an http or https URL", oauthURL)
	}

	var agentBin string
	if oidcTokenFile == "" {
		if strings.TrimSpace(os.Getenv("BUILDKITE_JOB_ID")) == "" {
			return nil, errors.New("workload_identity requires oidc_token_file (or BUILDKITE_OIDC_TOKEN_FILE) when not running inside a Buildkite job (BUILDKITE_JOB_ID is not set)")
		}
		agentBin, err = exec.LookPath("buildkite-agent")
		if err != nil {
			return nil, errors.New("buildkite-agent executable not found on PATH: automatic token requests require buildkite-agent v4.23.0 or later, or set oidc_token_file (BUILDKITE_OIDC_TOKEN_FILE)")
		}
	}

	sortedScopes := slices.Clone(scopes)
	slices.Sort(sortedScopes)

	return &workloadIdentityTokenSource{
		httpClient:    &http.Client{Timeout: 60 * time.Second},
		agentBin:      agentBin,
		clientID:      clientID,
		oidcTokenFile: oidcTokenFile,
		scopes:        sortedScopes,
		scope:         strings.Join(sortedScopes, " "),
		lifetime:      lifetime,
		oauthURL:      oauthURL,
		userAgent:     userAgent,
		readTimeout:   effectiveTimeout(readTimeout),
		backoff:       2 * time.Second,
	}, nil
}

func (s *workloadIdentityTokenSource) Token(ctx context.Context) (string, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.readTimeout)
		defer cancel()
	}

	for {
		if token := s.cachedToken(); token != "" {
			return token, nil
		}

		lookup := s.lookup.DoChan("", func() (any, error) {
			if token := s.cachedToken(); token != "" {
				return token, nil
			}

			lookupCtx := context.WithoutCancel(ctx)
			if deadline, ok := ctx.Deadline(); ok {
				var cancel context.CancelFunc
				lookupCtx, cancel = context.WithDeadline(lookupCtx, deadline)
				defer cancel()
			}

			var (
				token     string
				refreshAt time.Time
				err       error
			)
			if s.oidcTokenFile == "" {
				token, refreshAt, err = s.requestTokenViaAgent(lookupCtx)
			} else {
				token, refreshAt, err = s.exchangeWithRetry(lookupCtx)
			}
			if err != nil {
				if lookupCtx.Err() != nil {
					return "", fmt.Errorf("%w: %w", errWorkloadTokenLookupExpired, err)
				}
				return "", err
			}

			s.mu.Lock()
			s.accessToken = token
			s.refreshAt = refreshAt
			s.mu.Unlock()

			return token, nil
		})

		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case result := <-lookup:
			if result.Err == nil {
				return result.Val.(string), nil
			}
			if errors.Is(result.Err, errWorkloadTokenLookupExpired) && ctx.Err() == nil {
				continue
			}
			return "", result.Err
		}
	}
}

func (s *workloadIdentityTokenSource) cachedToken() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.accessToken == "" || !time.Now().Before(s.refreshAt) {
		return ""
	}
	return s.accessToken
}

func (s *workloadIdentityTokenSource) requestTokenViaAgent(ctx context.Context) (string, time.Time, error) {
	args := []string{
		"api", "request-token",
		"--format", "json",
		"--client-id", s.clientID,
		"--oauth-endpoint", s.oauthURL,
	}
	for _, scope := range s.scopes {
		args = append(args, "--scope", scope)
	}
	if s.lifetime > 0 {
		args = append(args, "--lifetime", strconv.FormatInt(s.lifetime, 10))
	}
	if strings.TrimSpace(os.Getenv("BUILDKITE_AGENT_JOB_API_SOCKET")) == "" {
		args = append(args, "--skip-redaction")
	}

	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, s.agentBin, args...)
	cmd.Env = append(
		os.Environ(),
		"BUILDKITE_AGENT_DEBUG=false",
		"BUILDKITE_AGENT_DEBUG_HTTP=false",
		"BUILDKITE_AGENT_TRACE_HTTP=false",
	)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.WaitDelay = 5 * time.Second

	requestedAt := time.Now()
	if err := cmd.Run(); err != nil {
		stderrMsg := strings.TrimSpace(stderr.String())
		if len(stderrMsg) > maxCapturedBodyBytes {
			stderrMsg = strings.ToValidUTF8(stderrMsg[:maxCapturedBodyBytes], "")
		}
		var exitErr *exec.ExitError
		isRefusal := errors.As(err, &exitErr) && exitErr.ExitCode() == 77
		if !isRefusal && (isUnsupportedAgentCLIOutput(stderrMsg) || isUnsupportedAgentCLIOutput(stdout.String())) {
			return "", time.Time{}, errors.New("installed buildkite-agent does not support 'api request-token' (requires v4.23.0 or later); upgrade buildkite-agent or set oidc_token_file (BUILDKITE_OIDC_TOKEN_FILE)")
		}
		if stderrMsg != "" && !strings.Contains(stderrMsg, "bkwi_") {
			return "", time.Time{}, fmt.Errorf("requesting token via buildkite-agent: %w: %s", err, stderrMsg)
		}
		return "", time.Time{}, fmt.Errorf("requesting token via buildkite-agent: %w", err)
	}

	return parseExchangedToken(&stdout, requestedAt, "requesting token via buildkite-agent")
}

func isUnsupportedAgentCLIOutput(stderrMsg string) bool {
	return strings.Contains(stderrMsg, "unknown subcommand") ||
		strings.Contains(stderrMsg, "No help topic") ||
		strings.Contains(stderrMsg, "is not a buildkite-agent command") ||
		strings.Contains(stderrMsg, "flag provided but not defined")
}

func (s *workloadIdentityTokenSource) exchangeWithRetry(ctx context.Context) (string, time.Time, error) {
	var lastErr error
	for attempt := range 5 {
		if attempt > 0 {
			wait := s.backoff * (1 << (attempt - 1))
			var httpErr *tokenHTTPError
			if errors.As(lastErr, &httpErr) && httpErr.retryAfter != nil {
				wait = max(*httpErr.retryAfter, min(time.Second, s.backoff))
			}
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return "", time.Time{}, errors.Join(lastErr, ctx.Err())
			case <-timer.C:
			}
		}

		assertion, err := readOIDCTokenFile(s.oidcTokenFile)
		if err != nil {
			return "", time.Time{}, err
		}

		token, refreshAt, err := s.exchangeOIDCToken(ctx, assertion)
		if err != nil {
			if ctx.Err() != nil {
				return "", time.Time{}, errors.Join(lastErr, err)
			}
			if !isRetryableTokenError(err) {
				return "", time.Time{}, err
			}
			lastErr = err
			continue
		}

		return token, refreshAt, nil
	}

	return "", time.Time{}, lastErr
}

func (s *workloadIdentityTokenSource) exchangeOIDCToken(ctx context.Context, assertion string) (string, time.Time, error) {
	form := url.Values{
		"grant_type":            {"client_credentials"},
		"client_id":             {s.clientID},
		"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"},
		"client_assertion":      {assertion},
	}
	if s.scope != "" {
		form.Set("scope", s.scope)
	}
	if s.lifetime > 0 {
		form.Set("expires_in", strconv.FormatInt(s.lifetime, 10))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.oauthURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", time.Time{}, fmt.Errorf("exchanging OIDC token: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if s.userAgent != "" {
		req.Header.Set("User-Agent", s.userAgent)
	}

	requestedAt := time.Now()
	resp, err := s.httpClient.Do(req)
	if err != nil {
		wrapped := fmt.Errorf("exchanging OIDC token: %w", unwrapURLError(err))
		if retryable, _ := retryablehttp.DefaultRetryPolicy(ctx, nil, err); retryable {
			return "", time.Time{}, &retryableTokenError{err: wrapped}
		}
		return "", time.Time{}, wrapped
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", time.Time{}, parseTokenHTTPError("exchanging OIDC token", s.oauthURL, resp)
	}

	token, refreshAt, err := parseExchangedToken(resp.Body, requestedAt, "exchanging OIDC token")
	if err != nil {
		return "", time.Time{}, &retryableTokenError{err: err}
	}
	return token, refreshAt, nil
}

func parseExchangedToken(r io.Reader, requestedAt time.Time, action string) (string, time.Time, error) {
	var tokenResp struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.NewDecoder(r).Decode(&tokenResp); err != nil {
		return "", time.Time{}, fmt.Errorf("%s: could not decode response body", action)
	}
	if tokenResp.AccessToken == "" {
		return "", time.Time{}, fmt.Errorf("%s: response contained an empty access_token", action)
	}
	if tokenResp.ExpiresIn <= 0 {
		return "", time.Time{}, fmt.Errorf("%s: response contained an invalid expires_in", action)
	}

	ttl := time.Duration(tokenResp.ExpiresIn) * time.Second
	refreshAt := requestedAt.Add(ttl - min(workloadIdentityTokenExpiryBuffer, ttl/2))
	return tokenResp.AccessToken, refreshAt, nil
}

func readOIDCTokenFile(path string) (string, error) {
	path = strings.TrimPrefix(path, "file://")
	if path == "" {
		return "", errors.New("OIDC token file path must not be empty")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("reading OIDC token file: %w", err)
	}
	token := strings.TrimSpace(string(b))
	if token == "" {
		return "", fmt.Errorf("OIDC token file %q is empty", path)
	}
	return token, nil
}

func parseTokenHTTPError(action, fallbackURL string, resp *http.Response) error {
	retryHeader := resp.Header.Get("Retry-After")
	if retryHeader == "" {
		retryHeader = resp.Header.Get("RateLimit-WorkloadIdentityTokenExchange-Reset")
	}
	var retryAfter *time.Duration
	if d, ok := parseRetryAfterValue(retryHeader); ok {
		retryAfter = &d
	}

	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxCapturedBodyBytes+1))
	var detail string
	if readErr == nil && len(data) > 0 && len(data) <= maxCapturedBodyBytes {
		var errBody struct {
			Error            string `json:"error"`
			ErrorDescription string `json:"error_description"`
			Message          string `json:"message"`
		}
		if json.Unmarshal(data, &errBody) == nil {
			detail = cmp.Or(errBody.ErrorDescription, errBody.Error, errBody.Message)
		}
	}

	reqURL := fallbackURL
	if resp.Request != nil && resp.Request.URL != nil {
		reqURL = resp.Request.URL.Redacted()
	}

	msg := fmt.Sprintf("%s: POST %s (status: %d)", action, reqURL, resp.StatusCode)
	if detail != "" {
		msg += ": " + detail
	}

	return &tokenHTTPError{
		statusCode: resp.StatusCode,
		retryAfter: retryAfter,
		msg:        msg,
	}
}

func parseRetryAfterValue(header string) (time.Duration, bool) {
	if header == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseUint(header, 10, 32); err == nil {
		return time.Duration(seconds) * time.Second, true
	}
	if date, err := http.ParseTime(header); err == nil {
		return max(time.Until(date), 0), true
	}
	return 0, false
}

func isRetryableTokenError(err error) bool {
	var retryErr *retryableTokenError
	if errors.As(err, &retryErr) {
		return true
	}
	var httpErr *tokenHTTPError
	if errors.As(err, &httpErr) {
		switch httpErr.statusCode {
		case http.StatusBadRequest,
			http.StatusUnauthorized,
			http.StatusForbidden,
			http.StatusNotFound,
			http.StatusGone,
			http.StatusUnprocessableEntity:
			return false
		default:
			return true
		}
	}
	return false
}
