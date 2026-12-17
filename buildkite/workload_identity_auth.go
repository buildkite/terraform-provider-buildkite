package buildkite

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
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

const workloadIdentityTokenExpiryBuffer = 15 * time.Second

var errWorkloadTokenLookupExpired = errors.New("workload identity token exchange ran out of time")

type workloadIdentityTokenSource struct {
	httpClient       *http.Client
	clientID         string
	oidcTokenFile    string
	oidcURL          string
	agentAccessToken string
	audience         string
	scope            string
	oauthURL         string
	userAgent        string
	readTimeout      time.Duration
	backoff          time.Duration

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

	if wi.ClientID.IsUnknown() || wi.OIDCTokenFile.IsUnknown() || wi.Scopes.IsUnknown() {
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
	readTimeout time.Duration,
) (*workloadIdentityTokenSource, error) {
	if clientID == "" {
		return nil, errors.New("workload_identity.client_id or BUILDKITE_WORKLOAD_IDENTITY_CLIENT_ID must be set")
	}

	parsedOAuthURL, err := url.Parse(oauthURL)
	if err != nil || (parsedOAuthURL.Scheme != "http" && parsedOAuthURL.Scheme != "https") || parsedOAuthURL.Host == "" || parsedOAuthURL.Fragment != "" {
		return nil, fmt.Errorf("invalid oauth_url %q: must be an http or https URL", oauthURL)
	}

	var oidcURL, agentAccessToken, audience string
	if oidcTokenFile == "" {
		jobID := strings.TrimSpace(os.Getenv("BUILDKITE_JOB_ID"))
		if jobID == "" {
			return nil, errors.New("workload_identity requires oidc_token_file (or BUILDKITE_OIDC_TOKEN_FILE) when not running inside a Buildkite job (BUILDKITE_JOB_ID is not set)")
		}
		agentEndpoint := strings.TrimSpace(os.Getenv("BUILDKITE_AGENT_ENDPOINT"))
		if agentEndpoint == "" {
			return nil, errors.New("BUILDKITE_AGENT_ENDPOINT must be set when minting a Buildkite job OIDC token, or set oidc_token_file")
		}
		parsedAgentURL, err := url.Parse(agentEndpoint)
		if err != nil || (parsedAgentURL.Scheme != "http" && parsedAgentURL.Scheme != "https") || parsedAgentURL.Host == "" || parsedAgentURL.RawQuery != "" || parsedAgentURL.Fragment != "" {
			return nil, fmt.Errorf("invalid BUILDKITE_AGENT_ENDPOINT %q: must be an http or https URL", agentEndpoint)
		}
		agentAccessToken = strings.TrimSpace(os.Getenv("BUILDKITE_AGENT_ACCESS_TOKEN"))
		if agentAccessToken == "" {
			return nil, errors.New("BUILDKITE_AGENT_ACCESS_TOKEN must be set when minting a Buildkite job OIDC token, or set oidc_token_file")
		}
		orgID := strings.TrimSpace(os.Getenv("BUILDKITE_ORGANIZATION_ID"))
		if orgID == "" {
			return nil, errors.New("BUILDKITE_ORGANIZATION_ID must be set when minting a Buildkite job OIDC token, or set oidc_token_file")
		}

		audience = defaultOIDCAudience(oauthURL, orgID)
		oidcURL = fmt.Sprintf("%s/jobs/%s/oidc/tokens", strings.TrimRight(agentEndpoint, "/"), strings.ReplaceAll(url.PathEscape(jobID), ".", "%2E"))
	}

	sortedScopes := slices.Clone(scopes)
	slices.Sort(sortedScopes)

	return &workloadIdentityTokenSource{
		httpClient: &http.Client{
			Timeout:   60 * time.Second,
			Transport: http.DefaultTransport.(*http.Transport).Clone(),
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		clientID:         clientID,
		oidcTokenFile:    oidcTokenFile,
		oidcURL:          oidcURL,
		agentAccessToken: agentAccessToken,
		audience:         audience,
		scope:            strings.Join(sortedScopes, " "),
		oauthURL:         oauthURL,
		userAgent:        userAgent,
		readTimeout:      effectiveTimeout(readTimeout),
		backoff:          2 * time.Second,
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

			token, refreshAt, err := s.exchangeWithRetry(lookupCtx)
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

		var (
			assertion string
			err       error
		)
		if s.oidcTokenFile != "" {
			assertion, err = readOIDCTokenFile(s.oidcTokenFile)
		} else {
			assertion, err = s.mintJobOIDCToken(ctx)
		}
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

	var tokenResp struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tokenResp); err != nil {
		return "", time.Time{}, &retryableTokenError{err: errors.New("exchanging OIDC token: could not decode response body")}
	}
	if tokenResp.AccessToken == "" {
		return "", time.Time{}, &retryableTokenError{err: errors.New("exchanging OIDC token: response contained an empty access_token")}
	}
	if tokenResp.ExpiresIn <= 0 {
		return "", time.Time{}, &retryableTokenError{err: errors.New("exchanging OIDC token: response contained an invalid expires_in")}
	}

	ttl := time.Duration(tokenResp.ExpiresIn) * time.Second
	refreshAt := requestedAt.Add(ttl - min(workloadIdentityTokenExpiryBuffer, ttl/2))
	return tokenResp.AccessToken, refreshAt, nil
}

func (s *workloadIdentityTokenSource) mintJobOIDCToken(ctx context.Context) (string, error) {
	payload, err := json.Marshal(struct {
		Audience string `json:"audience"`
		Lifetime int    `json:"lifetime"`
	}{
		Audience: s.audience,
		Lifetime: 3600,
	})
	if err != nil {
		return "", fmt.Errorf("requesting Buildkite job OIDC token: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.oidcURL, bytes.NewReader(payload))
	if err != nil {
		return "", fmt.Errorf("requesting Buildkite job OIDC token: %w", err)
	}
	req.Header.Set("Authorization", "Token "+s.agentAccessToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	if s.userAgent != "" {
		req.Header.Set("User-Agent", s.userAgent)
	}

	resp, err := s.httpClient.Do(req)
	if err != nil {
		wrapped := fmt.Errorf("requesting Buildkite job OIDC token: %w", unwrapURLError(err))
		if retryable, _ := retryablehttp.DefaultRetryPolicy(ctx, nil, err); retryable {
			return "", &retryableTokenError{err: wrapped}
		}
		return "", wrapped
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", parseTokenHTTPError("requesting Buildkite job OIDC token", s.oidcURL, resp)
	}

	var minted struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&minted); err != nil {
		return "", &retryableTokenError{err: errors.New("requesting Buildkite job OIDC token: could not decode response body")}
	}
	if minted.Token == "" {
		return "", &retryableTokenError{err: errors.New("requesting Buildkite job OIDC token: response contained an empty token")}
	}

	return minted.Token, nil
}

func readOIDCTokenFile(path string) (string, error) {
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

func defaultOIDCAudience(oauthEndpoint, orgID string) string {
	origin := "https://api.buildkite.com"
	if u, err := url.Parse(oauthEndpoint); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		host := u.Hostname()
		if strings.Contains(host, ".") && net.ParseIP(host) == nil {
			if !strings.HasPrefix(host, "api.") {
				host = "api." + host
			}
			if port := u.Port(); port != "" {
				host = net.JoinHostPort(host, port)
			}
			origin = u.Scheme + "://" + host
		}
	}
	return origin + "/v2/organizations/" + url.PathEscape(orgID)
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
		if httpErr.statusCode < 400 {
			return false
		}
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
