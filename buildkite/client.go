package buildkite

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	genqlient "github.com/Khan/genqlient/graphql"
	"github.com/hashicorp/go-retryablehttp"
	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/retry"
	"github.com/shurcooL/graphql"
	"golang.org/x/sync/singleflight"
)

// Client can be used to interact with the Buildkite API
type Client struct {
	graphql          *graphql.Client
	genqlient        genqlient.Client
	http             *http.Client
	organization     string
	organizationId   *string
	organizationIdMu sync.Mutex // guards organizationId
	// organizationIdLookup shares one in-flight lookup between concurrent callers.
	organizationIdLookup singleflight.Group
	restURL              string
	timeouts             timeouts.Value

	// Retained so tests can assert the retry configuration and shorten the waits.
	restRetry    *retryablehttp.Client
	graphqlRetry *retryablehttp.Client
}

type clientConfig struct {
	org        string
	apiToken   string
	tokenFunc  func(context.Context) (string, error)
	graphqlURL string
	restURL    string
	userAgent  string
	timeouts   timeouts.Value
	maxRetries int
}

type headerRoundTripper struct {
	next      http.RoundTripper
	Header    http.Header
	tokenFunc func(context.Context) (string, error)
}

// GetOrganizationID resolves and caches the organization ID. Concurrent callers share one in-flight
// lookup, and each waits for it only until its own context is done, so a caller never outlives its
// deadline waiting on a lookup another caller started. Like makeRequest, a caller with no deadline
// falls back to the read timeout.
func (client *Client) GetOrganizationID(ctx context.Context) (*string, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		readTimeout, diags := client.readTimeout(ctx)
		if !diags.HasError() {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, readTimeout)
			defer cancel()
		}
	}

	for {
		if id := client.cachedOrganizationID(); id != nil {
			return id, nil
		}

		// The lookup outlives the caller that started it, so a caller giving up does not fail it for
		// the others waiting on it, but it keeps that caller's deadline so it stays bounded.
		lookup := client.organizationIdLookup.DoChan("", func() (any, error) {
			// Another lookup may have cached the ID and left the group since the check above.
			if id := client.cachedOrganizationID(); id != nil {
				return id, nil
			}

			lookupCtx := context.WithoutCancel(ctx)
			if deadline, ok := ctx.Deadline(); ok {
				var cancel context.CancelFunc
				lookupCtx, cancel = context.WithDeadline(lookupCtx, deadline)
				defer cancel()
			}

			orgId, err := GetOrganizationID(lookupCtx, client.organization, client.graphql)
			if err != nil {
				if lookupCtx.Err() != nil {
					return nil, fmt.Errorf("%w: %w", errOrganizationIDLookupExpired, err)
				}
				return nil, err
			}
			// Cache only on success; a cached empty ID would be served on later retries.
			client.organizationIdMu.Lock()
			defer client.organizationIdMu.Unlock()
			client.organizationId = &orgId

			return client.organizationId, nil
		})

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case result := <-lookup:
			if result.Err == nil {
				return result.Val.(*string), nil
			}
			// A lookup started by a caller with a shorter deadline ran out of time, not ours: start
			// another under ours rather than failing with a budget that was never this caller's.
			if errors.Is(result.Err, errOrganizationIDLookupExpired) && ctx.Err() == nil {
				continue
			}
			return nil, result.Err
		}
	}
}

// errOrganizationIDLookupExpired marks a shared lookup that ended because the deadline it was started
// under passed, which a caller with more time left can retry.
var errOrganizationIDLookupExpired = errors.New("organization ID lookup ran out of time")

func (client *Client) cachedOrganizationID() *string {
	client.organizationIdMu.Lock()
	defer client.organizationIdMu.Unlock()

	return client.organizationId
}

// effectiveTimeout falls back to DefaultTimeout for a timeout that is not positive. The timeouts
// validator accepts "0s" and "-1h" because they parse, and the default is only substituted when the
// attribute is unset, so without this a configured zero reaches callers as zero: context.WithTimeout
// returns an already-expired context, and retry.RetryContext usually gives up before its first
// attempt and never retries.
func effectiveTimeout(timeout time.Duration) time.Duration {
	if timeout <= 0 {
		return DefaultTimeout
	}

	return timeout
}

// createTimeout, readTimeout, updateTimeout and deleteTimeout read the configured timeout for an
// operation. Use these rather than client.timeouts directly so a non-positive value is treated as
// unset everywhere.
func (client *Client) createTimeout(ctx context.Context) (time.Duration, diag.Diagnostics) {
	timeout, diags := client.timeouts.Create(ctx, DefaultTimeout)
	return effectiveTimeout(timeout), diags
}

func (client *Client) readTimeout(ctx context.Context) (time.Duration, diag.Diagnostics) {
	timeout, diags := client.timeouts.Read(ctx, DefaultTimeout)
	return effectiveTimeout(timeout), diags
}

func (client *Client) updateTimeout(ctx context.Context) (time.Duration, diag.Diagnostics) {
	timeout, diags := client.timeouts.Update(ctx, DefaultTimeout)
	return effectiveTimeout(timeout), diags
}

func (client *Client) deleteTimeout(ctx context.Context) (time.Duration, diag.Diagnostics) {
	timeout, diags := client.timeouts.Delete(ctx, DefaultTimeout)
	return effectiveTimeout(timeout), diags
}

// mutationGracePeriod matches the refresh grace period in terraform-plugin-sdk's helper/retry: once
// retry.RetryContext reaches its timeout it waits this long for the attempt in flight, and returns
// that attempt's result if it succeeded.
const mutationGracePeriod = 30 * time.Second

// mutationContext bounds the API calls of one step of a create, update or delete. A step that
// retries uses retryMutation, which derives this context itself, so call this directly only for calls
// made outside a retry block. The deadline runs mutationGracePeriod past the timeout so a mutation
// that lands just after it is still returned and recorded in state rather than cancelled, which would
// leave it applied in Buildkite and missing from state. Derive one per step, so a slow step does not
// leave the steps after it without a budget once the first has changed something. A step that only
// looks something up has nothing to record, so it takes a plain context.WithTimeout instead.
func mutationContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, timeout+mutationGracePeriod)
}

// retryMutation runs fn under retry.RetryContext for one step of a create, update or delete. It
// passes the parent context to retry.RetryContext and hands fn a mutationContext, so the step's API
// calls get the grace period without cutting retry.RetryContext's own wait short. fn's context is
// shared by every attempt, so the step has one deadline however many times it retries. Name fn's
// parameter ctx so it shadows the parent, leaving the block no way to reach the wrong context.
func retryMutation(ctx context.Context, timeout time.Duration, fn func(ctx context.Context) *retry.RetryError) error {
	requestCtx, cancel := mutationContext(ctx, timeout)
	defer cancel()

	return retry.RetryContext(ctx, timeout, func() *retry.RetryError {
		return fn(requestCtx)
	})
}

// retryRead waits for the request itself to finish, rather than racing an SDK waiter against its
// callback at the same deadline. HTTP retries stay in the client; only GraphQL 200-body backend
// throttles need another attempt here. Callers supply the read's shared operation context.
func retryRead(ctx context.Context, fn func() error) error {
	var lastErr error
	for wait := 500 * time.Millisecond; ; wait = min(2*wait, 10*time.Second) {
		if err := ctx.Err(); err != nil {
			return errors.Join(lastErr, err)
		}
		err := fn()
		if err == nil {
			return nil
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return errors.Join(lastErr, err)
		}
		if !isTransientError(err) {
			return err
		}
		lastErr = err
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return errors.Join(lastErr, ctx.Err())
		case <-timer.C:
		}
	}
}

// NewClient creates a client for interacting with the Buildkite API.
//
// https://buildkite.com/docs/apis/rest-api/limits
//
// For REST API calls:
//  1. Uses hashicorp/go-retryablehttp to provide automatic retries with smart backoff
//  2. Maximum of 10 retry attempts for requests that fail with retryable errors
//  3. Rate limiting strategy:
//     - Checks RateLimit-Reset header (seconds until reset) to determine how long to wait
//     - Waits for the specified duration plus a small buffer before retrying
//     - Falls back to Retry-After header if reset time isn't available
//  4. Also retries server errors (HTTP 500-599), doubling the wait after each attempt
//  5. Retryable requests wait a minimum of 15 seconds and a maximum of 180 seconds, except that a
//     Retry-After this code does not handle itself is passed through to retryablehttp and honoured
//     as given, which can fall below the minimum or exceed the maximum
//  6. For REST, makeRequest uses the caller's deadline when one is set and otherwise derives one
//     from the read timeout. That deadline bounds the whole request including waits between attempts,
//     so it, not max_retries, is usually what ends a sustained failure. GraphQL requests get the same
//     fallback from boundedGraphQLClient. HTTPClient.Timeout below only bounds each attempt, because
//     StandardClient runs the whole retry loop inside one RoundTrip.
func NewClient(config *clientConfig) *Client {
	readTimeout, diags := config.timeouts.Read(context.Background(), DefaultTimeout)
	readTimeout = effectiveTimeout(readTimeout)

	commonHeaders := make(http.Header)
	if config.tokenFunc == nil {
		commonHeaders.Set("Authorization", "Bearer "+config.apiToken)
	}
	commonHeaders.Set("User-Agent", config.userAgent)

	// Common Backoff strategy for retryable clients
	sharedBackoff := func(min, max time.Duration, attemptNum int, resp *http.Response) time.Duration {
		if resp != nil && resp.StatusCode == http.StatusTooManyRequests {
			// Try RateLimit-Reset first (seconds until reset)
			if resetHeader := resp.Header.Get("RateLimit-Reset"); resetHeader != "" {
				if resetSeconds, err := strconv.ParseInt(resetHeader, 10, 64); err == nil {
					// Add a 2-second buffer to ensure we're past the reset time
					waitTime := time.Duration(resetSeconds)*time.Second + (2 * time.Second)
					tflog.Debug(context.Background(), fmt.Sprintf("Rate limit hit, retry after: %v", waitTime))
					if waitTime < min {
						return min
					}
					if waitTime > max {
						return max
					}
					return waitTime
				}
			}
			// Fall back to Retry-After header if available
			if retryAfter := resp.Header.Get("Retry-After"); retryAfter != "" {
				if seconds, err := strconv.ParseInt(retryAfter, 10, 64); err == nil {
					waitTime := time.Duration(seconds)*time.Second + (2 * time.Second)
					tflog.Debug(context.Background(), fmt.Sprintf("Rate limit hit, retry after: %v", waitTime))
					if waitTime < min {
						return min
					}
					if waitTime > max {
						return max
					}
					return waitTime
				}
			}
		}

		// Use exponential backoff for server errors (min * 2^attempt, capped at max)
		return retryablehttp.DefaultBackoff(min, max, attemptNum, resp)
	}

	// Common CheckRetry policy for retryable clients
	sharedCheckRetry := func(ctx context.Context, resp *http.Response, err error) (bool, error) {
		capture := captureFrom(ctx)

		if err != nil {
			capture.noteAttempt()
			var tokenErr *tokenSourceError
			if errors.As(err, &tokenErr) {
				return false, nil
			}
			return retryablehttp.DefaultRetryPolicy(ctx, resp, err)
		}
		if resp.StatusCode == http.StatusTooManyRequests || (resp.StatusCode >= 500 && resp.StatusCode < 600) {
			// Only the retried statuses can lose their response, so only they are worth keeping.
			capture.noteResponse(resp)
			tflog.Debug(ctx, fmt.Sprintf("Buildkite API returned %d - retrying (RateLimit-Remaining: %s, RateLimit-Reset: %s)",
				resp.StatusCode, resp.Header.Get("RateLimit-Remaining"), resp.Header.Get("RateLimit-Reset")))
			return true, nil
		}

		capture.noteAttempt()
		return false, nil
	}

	// By default retryablehttp drains the final response and reports only how many attempts it made,
	// so a request that exhausts its retries loses the status code and whatever the API said was
	// wrong. Hand the response back and let the caller report it; the caller closes the body as it
	// does for any other response.
	//
	// This is deliberately only installed on the REST client. genqlient turns a non-200 into an
	// *HTTPError carrying the raw body and no Unwrap, which drops isResourceNotFoundError (util.go)
	// into a regex fallback over that body, so a 5xx page containing "not found" would remove a live
	// resource from state. Enabling it here means every caller-side matcher has to key off the status
	// rather than the prose around it, which is why the REST callers anchor on "status: 404" and why
	// isTransientError ignores errors carrying a status at all.
	restErrorHandler := func(resp *http.Response, err error, numTries int) (*http.Response, error) {
		if resp != nil && err == nil {
			return resp, nil
		}
		if resp != nil {
			// net/http hands back a response alongside an error when it stops following redirects, and
			// has already closed the body; a second Close is harmless.
			logCtx := context.Background()
			if resp.Request != nil {
				logCtx = resp.Request.Context()
			}
			if closeErr := resp.Body.Close(); closeErr != nil {
				tflog.Warn(logCtx, "Failed to close response body", map[string]interface{}{"error": closeErr.Error()})
			}
		}
		if err == nil {
			// Unreachable with the current library, which only gives up without an error when it has a
			// response. Guarded anyway: returning (nil, nil) would nil-dereference in the caller.
			err = errors.New("no attempt produced a response")
		}

		// The count is carried rather than formatted in. makeRequest renders its own from the capture,
		// alongside the request itself, and strips this one; the registry resources call client.http.Do
		// directly and keep no capture, so for them this is the only place the count survives.
		return nil, &attemptsError{attempts: numTries, err: unwrapURLError(err)}
	}

	// REST Client Setup
	restRetryClient := retryablehttp.NewClient()
	restRetryClient.RetryMax = config.maxRetries
	// Hardcode wait times following AWS provider pattern
	restRetryClient.RetryWaitMin = DefaultRetryWaitMinSeconds * time.Second
	restRetryClient.RetryWaitMax = DefaultRetryWaitMaxSeconds * time.Second
	restRetryClient.Logger = nil // Using tflog directly
	restRetryClient.Backoff = sharedBackoff
	restRetryClient.CheckRetry = sharedCheckRetry
	restRetryClient.ErrorHandler = restErrorHandler
	if !diags.HasError() {
		restRetryClient.HTTPClient.Timeout = readTimeout
	}
	// Add auth headers to the underlying transport of the REST retry client
	restRetryClient.HTTPClient.Transport = newHeaderRoundTripper(restRetryClient.HTTPClient.Transport, commonHeaders, config.tokenFunc)
	restHttpClient := restRetryClient.StandardClient()

	// GraphQL Client Setup. Note it gets no ErrorHandler: see restErrorHandler above before adding one.
	graphqlRetryClient := retryablehttp.NewClient()
	graphqlRetryClient.RetryMax = config.maxRetries // Same retry policy as REST
	graphqlRetryClient.RetryWaitMin = DefaultRetryWaitMinSeconds * time.Second
	graphqlRetryClient.RetryWaitMax = DefaultGraphQLWaitMaxSeconds * time.Second
	graphqlRetryClient.Logger = nil // Using tflog directly
	graphqlRetryClient.Backoff = sharedBackoff
	graphqlRetryClient.CheckRetry = sharedCheckRetry
	if !diags.HasError() {
		graphqlRetryClient.HTTPClient.Timeout = readTimeout
	}
	// Add auth headers to the underlying transport of the GraphQL retry client
	graphqlRetryClient.HTTPClient.Transport = newHeaderRoundTripper(graphqlRetryClient.HTTPClient.Transport, commonHeaders, config.tokenFunc)
	graphqlHttpClient := graphqlRetryClient.StandardClient()

	graphqlClient := graphql.NewClient(config.graphqlURL, graphqlHttpClient)

	client := &Client{
		graphql:        graphqlClient,
		http:           restHttpClient,
		organization:   config.org,
		organizationId: nil,
		restURL:        config.restURL,
		timeouts:       config.timeouts,
		restRetry:      restRetryClient,
		graphqlRetry:   graphqlRetryClient,
	}
	client.genqlient = boundedGraphQLClient{
		inner:  genqlient.NewClient(config.graphqlURL, graphqlHttpClient),
		client: client,
		url:    config.graphqlURL,
	}

	return client
}

// boundedGraphQLClient gives a GraphQL request the read timeout as a deadline when its caller set
// none, the same fallback makeRequest applies to REST. CRUD methods derive deadlines from their own
// operation's timeout and pass them down, which is what should bound them; this is the floor under a
// call that does not, so it cannot run the retry schedule out (just under an hour for GraphQL).
type boundedGraphQLClient struct {
	inner  genqlient.Client
	client *Client
	url    string
}

func (c boundedGraphQLClient) MakeRequest(ctx context.Context, req *genqlient.Request, resp *genqlient.Response) error {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		readTimeout, diags := c.client.readTimeout(ctx)
		if !diags.HasError() {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, readTimeout)
			defer cancel()
		}
	}

	// Record the retried responses as makeRequest does, so a request that runs out of time or retries
	// can say what the API was answering rather than only that it gave up. Only a failure with no
	// response behind it is wrapped; a response that did arrive, including an HTTP error genqlient
	// reports itself, passes through unchanged.
	capture := &lastResponseCapture{}
	ctx = context.WithValue(ctx, lastResponseKey{}, capture)

	err := c.inner.MakeRequest(ctx, req, resp)
	var urlErr *url.Error
	if errors.As(err, &urlErr) && capture.status != 0 {
		return capture.requestError(http.MethodPost, c.url, err)
	}

	return err
}

func newHeaderRoundTripper(next http.RoundTripper, header http.Header, tokenFunc func(context.Context) (string, error)) *headerRoundTripper {
	if next == nil {
		next = http.DefaultTransport
	}
	return &headerRoundTripper{
		next:      next,
		Header:    header,
		tokenFunc: tokenFunc,
	}
}

func (rt *headerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if rt.tokenFunc != nil {
		tok, err := rt.tokenFunc(req.Context())
		if err != nil {
			if req.Body != nil {
				_ = req.Body.Close()
			}
			return nil, &tokenSourceError{err: err}
		}
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	if rt.Header != nil {
		for k, v := range rt.Header {
			req.Header[k] = v
		}
	}
	return rt.next.RoundTrip(req)
}

// Enough to carry an API error message without letting an unexpected payload into an error string.
const maxCapturedBodyBytes = 2048

// apiRequestFailedPrefix opens every error describing an HTTP status response.
const apiRequestFailedPrefix = "the Buildkite API request failed:"

type lastResponseKey struct{}

// lastResponseCapture records what the most recent attempt saw. When the read deadline expires
// during a backoff wait, retryablehttp returns the context error and discards the response, so
// without this the caller cannot say what the API was actually complaining about.
type lastResponseCapture struct {
	attempts int
	status   int
	body     string
	// stale marks a stored response as belonging to an earlier attempt than the one that ended the
	// request, so it is reported as context rather than as the cause.
	stale bool
}

// requestError describes a request that failed without a response to hand back. A retryable status
// that never clears usually ends up here: if the deadline lands during a backoff wait, retryablehttp
// returns the context error and the response is already gone, so what this capture kept of it is
// the only record of what the API said.
func (c *lastResponseCapture) requestError(method, requestURL string, err error) *apiError {
	apiErr := &apiError{Method: method, URL: requestURL, Attempts: c.attempts, Err: requestCause(err)}
	switch {
	case c.status != 0 && !c.stale:
		apiErr.StatusCode = c.status
		apiErr.Body = c.body
	case c.status != 0:
		// The last attempt died in flight rather than during a wait, so what the API said earlier
		// is context, not the cause, and no StatusCode is claimed for it.
		apiErr.earlierStatus = c.status
		apiErr.earlierBody = c.body
	}

	return apiErr
}

// reopenedBody hands a body that has already been read back to the next reader while still closing
// the original.
type reopenedBody struct {
	io.Reader
	io.Closer
}

// captureFrom returns the capture carried by a request context, or nil for requests that do not
// install one. Only makeRequest installs one, so GraphQL calls and the registry resources that use
// client.http directly get nil, and the methods below are no-ops for them.
func captureFrom(ctx context.Context) *lastResponseCapture {
	capture, _ := ctx.Value(lastResponseKey{}).(*lastResponseCapture)
	return capture
}

// noteAttempt counts an attempt whose response cannot stand in for the failure, either because the
// request never produced one or because the caller is about to receive it directly. Marking any
// stored response stale matters as much as the count: a status held over from an earlier attempt
// reported as the cause of a later, unrelated failure sends the reader after the wrong problem.
func (c *lastResponseCapture) noteAttempt() {
	if c == nil {
		return
	}

	c.attempts++
	c.stale = true
}

// noteResponse counts an attempt and keeps a bounded prefix of its body, putting the prefix back so
// the response stays readable for whoever consumes it next. retryablehttp passes CheckRetry the
// response before draining it, which is the last point the body is available. io.ReadAll returns
// what it managed to read alongside any error, so the prefix is stored either way rather than
// leaving this attempt's status paired with an earlier attempt's message.
func (c *lastResponseCapture) noteResponse(resp *http.Response) {
	if c == nil {
		return
	}

	c.attempts++
	c.status = resp.StatusCode
	c.stale = false

	prefix, _ := io.ReadAll(io.LimitReader(resp.Body, maxCapturedBodyBytes))
	c.body = string(prefix)
	if len(prefix) == maxCapturedBodyBytes {
		c.body += " (truncated)"
	}
	resp.Body = reopenedBody{Reader: io.MultiReader(bytes.NewReader(prefix), resp.Body), Closer: resp.Body}
}

// apiError describes a failed REST request, whether the response is in hand or only what the retry
// loop kept of it. Callers switch on StatusCode rather than reading the message: Body is whatever
// the API, or a proxy in front of it, chose to return, and a 5xx page is free to mention "404" or
// "not found" without meaning either.
type apiError struct {
	Method string
	URL    string
	// StatusCode is the status of the response that ended the request, or 0 when a transport or
	// context error ended it instead.
	StatusCode int
	Attempts   int
	Body       string
	// earlierStatus and earlierBody carry what a previous attempt saw when a later one died in
	// flight. They are context rather than the cause, so they stay out of StatusCode.
	earlierStatus int
	earlierBody   string
	// Err is the transport or context error that ended the request, where one did.
	Err error
}

func (e *apiError) Error() string {
	var message string
	if e.StatusCode == 0 {
		message = fmt.Sprintf("failed to send request: %s %s: %s", e.Method, e.URL, e.Err)
	} else {
		message = fmt.Sprintf("%s %s %s (status: %d)", apiRequestFailedPrefix, e.Method, e.URL, e.StatusCode)
	}

	if e.Attempts > 1 {
		message += fmt.Sprintf(" (after %d attempts)", e.Attempts)
	}
	if e.StatusCode != 0 && e.Err != nil {
		message += ": " + e.Err.Error()
	}
	if e.earlierStatus != 0 {
		message += fmt.Sprintf(" (an earlier attempt returned status %d)", e.earlierStatus)
	}

	return message
}

// Unwrap keeps the deadline or transport error reachable, so errors.Is(err, context.DeadlineExceeded)
// still answers for a request that ran out of time part way through the retry schedule.
func (e *apiError) Unwrap() error { return e.Err }

func apiValidationErrorDetail(err error) string {
	var apiErr *apiError
	var validation struct {
		Message string `json:"message"`
	}

	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnprocessableEntity &&
		json.Unmarshal([]byte(apiErr.Body), &validation) == nil && validation.Message != "" {
		return fmt.Sprintf("%s: %s", err, validation.Message)
	}

	return err.Error()
}

// isAPIStatus reports whether err describes a REST response carrying the given status.
func isAPIStatus(err error, status int) bool {
	var apiErr *apiError
	return errors.As(err, &apiErr) && apiErr.StatusCode == status
}

// attemptsError reports how many attempts a request took. retryablehttp does not pass the request to
// its ErrorHandler, so a caller's own state is out of reach there and the count has to travel with
// the error instead. A single attempt says nothing worth saying, so it says nothing.
type attemptsError struct {
	attempts int
	err      error
}

func (e *attemptsError) Error() string {
	if e.attempts > 1 {
		return fmt.Sprintf("after %d attempts: %s", e.attempts, e.err)
	}

	return e.err.Error()
}

func (e *attemptsError) Unwrap() error { return e.err }

// requestCause reduces the error the http client returned to the part worth reporting. The
// *url.Error repeats a request the message names already, and the attempt count belongs to whoever
// is building the message rather than to what restErrorHandler wrote for callers building none.
func requestCause(err error) error {
	var attemptsErr *attemptsError
	if errors.As(err, &attemptsErr) {
		return attemptsErr.err
	}

	return unwrapURLError(err)
}

// unwrapURLError returns the cause net/http wrapped in a *url.Error, so a message that already
// names the request does not repeat the URL.
func unwrapURLError(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err
	}
	return err
}

func (client *Client) makeRequest(ctx context.Context, method string, path string, postData interface{}, responseObject interface{}) error {
	_, err := client.doRequest(ctx, method, path, postData, responseObject)
	return err
}

// doRequest is makeRequest that also returns the response headers, which carry the REST API's
// pagination links.
func (client *Client) doRequest(ctx context.Context, method string, path string, postData interface{}, responseObject interface{}) (http.Header, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		readTimeout, diags := client.readTimeout(ctx)
		if !diags.HasError() {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, readTimeout)
			defer cancel()
		}
	}

	lastResponse := &lastResponseCapture{}
	ctx = context.WithValue(ctx, lastResponseKey{}, lastResponse)

	bodyBytes := io.Reader(nil)
	if postData != nil {
		jsonPayload, err := json.Marshal(postData)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal request: %w", err)
		}
		bodyBytes = bytes.NewBuffer(jsonPayload)
	}

	requestURL := fmt.Sprintf("%s%s", client.restURL, path)

	req, err := http.NewRequestWithContext(ctx, method, requestURL, bodyBytes)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	// JSON request bodies use the same media type regardless of the HTTP method.
	if bodyBytes != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := client.http.Do(req)
	if err != nil {
		return nil, lastResponse.requestError(method, requestURL, err)
	}

	if resp.StatusCode >= 400 {
		defer func() {
			if closeErr := resp.Body.Close(); closeErr != nil {
				tflog.Warn(ctx, "Failed to close response body", map[string]interface{}{"error": closeErr.Error()})
			}
		}()

		apiErr := &apiError{
			Method:     method,
			URL:        requestURL,
			StatusCode: resp.StatusCode,
			Attempts:   lastResponse.attempts,
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxCapturedBodyBytes))
		if readErr == nil {
			apiErr.Body = string(body)
		}
		return nil, apiErr
	} else if resp.StatusCode == 204 {
		if closeErr := resp.Body.Close(); closeErr != nil {
			tflog.Warn(ctx, "Failed to close response body", map[string]interface{}{"error": closeErr.Error()})
		}
		return resp.Header, nil
	}

	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			tflog.Warn(ctx, "Failed to close response body", map[string]interface{}{"error": closeErr.Error()})
		}
	}()

	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if err := json.Unmarshal(responseBody, responseObject); err != nil {
		return nil, fmt.Errorf("failed to unmarshal response: %w", err)
	}

	return resp.Header, nil
}

// getAllPages follows cursor-envelope links.next or the Link header and returns every item.
// Each page is requested with per_page=100, the API's maximum. Links are only followed on the
// same path of the configured REST host. Pass a context with the deadline for the whole read, or
// each page gets its own read timeout.
func getAllPages[T any](ctx context.Context, client *Client, path string) ([]T, error) {
	var all []T
	next := path + "?per_page=100"
	for next != "" {
		var body json.RawMessage
		header, err := client.doRequest(ctx, http.MethodGet, next, nil, &body)
		if err != nil {
			return nil, err
		}
		link := nextPageLink(header.Get("Link"))
		// Offset lists return arrays; cursor lists wrap the same items in an envelope.
		if bytes.HasPrefix(bytes.TrimSpace(body), []byte("{")) {
			var envelope struct {
				Items json.RawMessage
				Links struct{ Next string }
			}
			if err := json.Unmarshal(body, &envelope); err != nil {
				return nil, err
			}
			body = envelope.Items
			if envelope.Links.Next != "" {
				link = envelope.Links.Next
			}
		}
		var page []T
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, err
		}
		all = append(all, page...)

		if link == "" {
			break
		}
		u, err := url.Parse(link)
		if err != nil || u.Path != path || u.RequestURI() == next {
			return nil, fmt.Errorf("invalid pagination link %q for %s", link, path)
		}
		next = u.RequestURI()
	}
	return all, nil
}

// nextPageLink returns the rel="next" URL of a Link header, or "" when there is none.
func nextPageLink(header string) string {
	for _, part := range strings.Split(header, ",") {
		target, params, ok := strings.Cut(strings.TrimSpace(part), ";")
		if !ok {
			continue
		}
		for _, param := range strings.Split(params, ";") {
			if strings.TrimSpace(param) == `rel="next"` {
				return strings.Trim(strings.TrimSpace(target), "<>")
			}
		}
	}
	return ""
}
