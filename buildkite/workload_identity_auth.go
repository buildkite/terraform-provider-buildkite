package buildkite

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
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
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"golang.org/x/oauth2"
)

const (
	maxOIDCTokenFileSize              = 64 * 1024
	workloadIdentityTokenExpiryBuffer = 15 * time.Second
)

type workloadIdentityAuthConfig struct {
	clientID      string
	oidcTokenFile string
	scopes        []string
	oauthURL      string
	userAgent     string
	timeout       time.Duration
}

type workloadIdentityTokenSource struct {
	httpClient  *http.Client
	clientID    string
	scope       string
	oauthURL    string
	userAgent   string
	timeout     time.Duration
	backoff     time.Duration
	maxAttempts int
	idTokenFunc func(context.Context) (string, error)
}

type tokenSourceError struct {
	err error
}

func (e *tokenSourceError) Error() string { return e.err.Error() }
func (e *tokenSourceError) Unwrap() error { return e.err }

type nonRetryableTokenError struct {
	err error
}

func (e *nonRetryableTokenError) Error() string { return e.err.Error() }
func (e *nonRetryableTokenError) Unwrap() error { return e.err }

type tokenHTTPError struct {
	action     string
	method     string
	url        string
	statusCode int
	message    string
	retryAfter time.Duration
	hasRetry   bool
}

func (e *tokenHTTPError) Error() string {
	if e.message != "" {
		return fmt.Sprintf("%s: %s %s (status: %d): %s", e.action, e.method, e.url, e.statusCode, e.message)
	}
	return fmt.Sprintf("%s: %s %s (status: %d)", e.action, e.method, e.url, e.statusCode)
}

func configureWorkloadIdentity(
	ctx context.Context,
	data providerModel,
	apiToken string,
	oauthURL string,
	ua string,
	diags *diag.Diagnostics,
) oauth2.TokenSource {
	envClientID := strings.TrimSpace(os.Getenv("BUILDKITE_WORKLOAD_IDENTITY_CLIENT_ID"))
	envOIDCTokenFile := strings.TrimSpace(os.Getenv("BUILDKITE_OIDC_TOKEN_FILE"))
	if data.WorkloadIdentity.IsNull() && envClientID == "" && envOIDCTokenFile == "" {
		return nil
	}

	if apiToken != "" || !data.ApiToken.IsNull() {
		diags.AddError(
			"Conflicting authentication configuration",
			"workload_identity conflicts with api_token and BUILDKITE_API_TOKEN; configure only one authentication method.",
		)
		return nil
	}

	if data.WorkloadIdentity.IsUnknown() || data.OAuthURL.IsUnknown() {
		return nil
	}

	var wi providerWorkloadIdentityModel
	if !data.WorkloadIdentity.IsNull() {
		diags.Append(data.WorkloadIdentity.As(ctx, &wi, basetypes.ObjectAsOptions{})...)
		if diags.HasError() {
			return nil
		}
	}

	if wi.ClientID.IsUnknown() || wi.OIDCTokenFile.IsUnknown() || wi.Scopes.IsUnknown() {
		return nil
	}

	clientID := envClientID
	if wi.ClientID.ValueString() != "" {
		clientID = strings.TrimSpace(wi.ClientID.ValueString())
	}

	oidcTokenFile := envOIDCTokenFile
	if wi.OIDCTokenFile.ValueString() != "" {
		oidcTokenFile = strings.TrimSpace(wi.OIDCTokenFile.ValueString())
	}

	var scopes []string
	if !wi.Scopes.IsNull() {
		diags.Append(wi.Scopes.ElementsAs(ctx, &scopes, false)...)
		if diags.HasError() {
			return nil
		}
		for i := range scopes {
			scopes[i] = strings.TrimSpace(scopes[i])
		}
	}

	readTimeout, timeoutDiags := data.Timeouts.Read(ctx, DefaultTimeout)
	diags.Append(timeoutDiags...)
	if diags.HasError() {
		return nil
	}

	src, err := newWorkloadIdentityTokenSource(workloadIdentityAuthConfig{
		clientID:      clientID,
		oidcTokenFile: oidcTokenFile,
		scopes:        scopes,
		oauthURL:      strings.TrimSpace(oauthURL),
		userAgent:     ua,
		timeout:       effectiveTimeout(readTimeout),
	})
	if err != nil {
		diags.AddError("Invalid workload_identity configuration", err.Error())
		return nil
	}

	return oauth2.ReuseTokenSourceWithExpiry(nil, src, workloadIdentityTokenExpiryBuffer)
}

func newWorkloadIdentityTokenSource(cfg workloadIdentityAuthConfig) (*workloadIdentityTokenSource, error) {
	if cfg.clientID == "" {
		return nil, errors.New("workload_identity.client_id or BUILDKITE_WORKLOAD_IDENTITY_CLIENT_ID must be set")
	}

	parsedOAuthURL, err := url.Parse(cfg.oauthURL)
	if err != nil || (parsedOAuthURL.Scheme != "http" && parsedOAuthURL.Scheme != "https") || parsedOAuthURL.Host == "" {
		return nil, fmt.Errorf("invalid oauth_url %q: must be an http or https URL", cfg.oauthURL)
	}

	httpClient := &http.Client{Timeout: 60 * time.Second}

	var idTokenFunc func(context.Context) (string, error)
	if cfg.oidcTokenFile != "" {
		path := cfg.oidcTokenFile
		idTokenFunc = func(context.Context) (string, error) {
			return readOIDCTokenFile(path)
		}
	} else {
		jobID := strings.TrimSpace(os.Getenv("BUILDKITE_JOB_ID"))
		if jobID == "" {
			return nil, errors.New("workload_identity requires oidc_token_file (or BUILDKITE_OIDC_TOKEN_FILE) when not running inside a Buildkite job (BUILDKITE_JOB_ID is not set)")
		}
		agentEndpoint := strings.TrimSpace(os.Getenv("BUILDKITE_AGENT_ENDPOINT"))
		if agentEndpoint == "" {
			return nil, errors.New("BUILDKITE_AGENT_ENDPOINT must be set when minting a Buildkite job OIDC token, or set oidc_token_file")
		}
		parsedAgentURL, err := url.Parse(agentEndpoint)
		if err != nil || (parsedAgentURL.Scheme != "http" && parsedAgentURL.Scheme != "https") || parsedAgentURL.Host == "" {
			return nil, fmt.Errorf("invalid BUILDKITE_AGENT_ENDPOINT %q: must be an http or https URL", agentEndpoint)
		}
		agentAccessToken := strings.TrimSpace(os.Getenv("BUILDKITE_AGENT_ACCESS_TOKEN"))
		if agentAccessToken == "" {
			return nil, errors.New("BUILDKITE_AGENT_ACCESS_TOKEN must be set when minting a Buildkite job OIDC token, or set oidc_token_file")
		}
		orgID := strings.TrimSpace(os.Getenv("BUILDKITE_ORGANIZATION_ID"))
		if orgID == "" {
			return nil, errors.New("BUILDKITE_ORGANIZATION_ID must be set when minting a Buildkite job OIDC token, or set oidc_token_file")
		}

		audience := defaultOIDCAudience(cfg.oauthURL, orgID)
		oidcURL := fmt.Sprintf("%s/jobs/%s/oidc/tokens", strings.TrimRight(agentEndpoint, "/"), strings.ReplaceAll(url.PathEscape(jobID), ".", "%2E"))
		idTokenFunc = func(ctx context.Context) (string, error) {
			return mintJobOIDCToken(ctx, httpClient, oidcURL, agentAccessToken, audience, cfg.userAgent)
		}
	}

	scopes := slices.Clone(cfg.scopes)
	slices.Sort(scopes)

	timeout := cfg.timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}

	return &workloadIdentityTokenSource{
		httpClient:  httpClient,
		clientID:    cfg.clientID,
		scope:       strings.Join(scopes, " "),
		oauthURL:    cfg.oauthURL,
		userAgent:   cfg.userAgent,
		timeout:     timeout,
		backoff:     2 * time.Second,
		maxAttempts: 5,
		idTokenFunc: idTokenFunc,
	}, nil
}

func (s *workloadIdentityTokenSource) Token() (*oauth2.Token, error) {
	ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
	defer cancel()

	var lastErr error
	for attempt := 0; attempt < s.maxAttempts; attempt++ {
		if attempt > 0 {
			wait := s.backoff * (1 << (attempt - 1))
			var httpErr *tokenHTTPError
			if errors.As(lastErr, &httpErr) && httpErr.hasRetry {
				wait = httpErr.retryAfter
			}
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, errors.Join(lastErr, ctx.Err())
			case <-timer.C:
			}
		}

		assertion, err := s.idTokenFunc(ctx)
		if err != nil {
			lastErr = err
			if !isRetryableTokenError(err) {
				return nil, err
			}
			continue
		}

		tok, err := s.exchangeOIDCToken(ctx, assertion)
		if err != nil {
			lastErr = err
			if !isRetryableTokenError(err) {
				return nil, err
			}
			continue
		}

		return tok, nil
	}

	return nil, lastErr
}

func (s *workloadIdentityTokenSource) exchangeOIDCToken(ctx context.Context, assertion string) (*oauth2.Token, error) {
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
		return nil, &nonRetryableTokenError{err: fmt.Errorf("exchanging OIDC token: %w", err)}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if s.userAgent != "" {
		req.Header.Set("User-Agent", s.userAgent)
	}

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("exchanging OIDC token: %w", unwrapURLError(err))
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, parseTokenHTTPError("exchanging OIDC token", resp)
	}

	var tokenResp struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tokenResp); err != nil {
		return nil, errors.New("exchanging OIDC token: could not decode response body")
	}
	if tokenResp.AccessToken == "" {
		return nil, errors.New("exchanging OIDC token: response contained an empty access_token")
	}

	var expiry time.Time
	if tokenResp.ExpiresIn > 0 {
		expiry = time.Now().Add(time.Duration(tokenResp.ExpiresIn) * time.Second)
	}

	return &oauth2.Token{
		AccessToken: tokenResp.AccessToken,
		TokenType:   tokenResp.TokenType,
		Expiry:      expiry,
	}, nil
}

func mintJobOIDCToken(ctx context.Context, httpClient *http.Client, oidcURL, agentAccessToken, audience, userAgent string) (string, error) {
	payload, err := json.Marshal(struct {
		Audience string `json:"audience"`
		Lifetime int    `json:"lifetime"`
	}{
		Audience: audience,
		Lifetime: 3600,
	})
	if err != nil {
		return "", &nonRetryableTokenError{err: fmt.Errorf("requesting Buildkite job OIDC token: %w", err)}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, oidcURL, bytes.NewReader(payload))
	if err != nil {
		return "", &nonRetryableTokenError{err: fmt.Errorf("requesting Buildkite job OIDC token: %w", err)}
	}
	req.Header.Set("Authorization", "Token "+agentAccessToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("requesting Buildkite job OIDC token: %w", unwrapURLError(err))
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", parseTokenHTTPError("requesting Buildkite job OIDC token", resp)
	}

	var minted struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&minted); err != nil {
		return "", errors.New("requesting Buildkite job OIDC token: could not decode response body")
	}
	if minted.Token == "" {
		return "", errors.New("requesting Buildkite job OIDC token: response contained an empty token")
	}

	return minted.Token, nil
}

func readOIDCTokenFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", &nonRetryableTokenError{err: fmt.Errorf("reading OIDC token file: %w", err)}
	}
	defer func() { _ = f.Close() }()

	b, err := io.ReadAll(io.LimitReader(f, maxOIDCTokenFileSize+1))
	if err != nil {
		return "", &nonRetryableTokenError{err: fmt.Errorf("reading OIDC token file: %w", err)}
	}
	if len(b) > maxOIDCTokenFileSize {
		return "", &nonRetryableTokenError{err: fmt.Errorf("OIDC token file %q exceeds %d bytes", path, maxOIDCTokenFileSize)}
	}

	token := strings.TrimSpace(string(b))
	if token == "" {
		return "", &nonRetryableTokenError{err: fmt.Errorf("OIDC token file %q is empty", path)}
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

func parseTokenHTTPError(action string, resp *http.Response) error {
	retryHeader := resp.Header.Get("Retry-After")
	if retryHeader == "" {
		retryHeader = resp.Header.Get("RateLimit-WorkloadIdentityTokenExchange-Reset")
	}
	retryAfter, hasRetry := parseRetryAfterValue(retryHeader)

	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxCapturedBodyBytes+1))
	var message string
	if readErr == nil && len(data) > 0 && len(data) <= maxCapturedBodyBytes {
		var errBody struct {
			Error            string `json:"error"`
			ErrorDescription string `json:"error_description"`
			Message          string `json:"message"`
		}
		if json.Unmarshal(data, &errBody) == nil {
			message = cmp.Or(errBody.ErrorDescription, errBody.Error, errBody.Message)
			if len(message) > 512 {
				message = strings.ToValidUTF8(message[:512], "") + "…"
			}
		}
	}

	method := http.MethodPost
	var reqURL string
	if resp.Request != nil {
		method = resp.Request.Method
		reqURL = resp.Request.URL.String()
	}

	return &tokenHTTPError{
		action:     action,
		method:     method,
		url:        reqURL,
		statusCode: resp.StatusCode,
		message:    message,
		retryAfter: retryAfter,
		hasRetry:   hasRetry,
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
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var nonRetryable *nonRetryableTokenError
	if errors.As(err, &nonRetryable) {
		return false
	}
	var certErr *tls.CertificateVerificationError
	if errors.As(err, &certErr) {
		return false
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
	return true
}
