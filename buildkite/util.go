package buildkite

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/retry"
	"github.com/shurcooL/graphql"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

var (
	resourceNotFoundRegex = regexp.MustCompile(`(?i)(No\s+\w+(\s+\w+)*\s+found|not\s+found|no\s+longer\s+exists)`)
	activeJobsRegex       = regexp.MustCompile(`(?i)(active\s+(builds|jobs)|running\s+(builds|jobs)|builds?\s+are\s+running|jobs?\s+are\s+running)`)
	alreadyExistsRegex    = regexp.MustCompile(`(?i)(already\s+been\s+added|already\s+exists)`)
	transientErrorRegex   = regexp.MustCompile(`(?i)currently\s+busy`)
	// Matches "" or a value that starts and ends with a non-whitespace character. The class adds \v, NUL,
	// U+0085 and Unicode spaces to Go's \s, because the API strips or blanks those too.
	noSurroundingWhitespaceRegex = regexp.MustCompile(`(?s)^([^\s\v\x00\x85\p{Z}](.*[^\s\v\x00\x85\p{Z}])?)?$`)
)

// noSurroundingWhitespace rejects values with leading or trailing whitespace. The API strips it from
// attributes such as emoji and color, so the value it reads back would never match the configuration.
// An empty string is allowed.
func noSurroundingWhitespace() validator.String {
	return stringvalidator.RegexMatches(noSurroundingWhitespaceRegex, "must not have leading or trailing whitespace")
}

// refreshedStringValue returns the state value for an optional string attribute read from the API.
// The API stores a blank value as null for attributes such as emoji and color, and "" is the way to
// clear them from configuration. So an empty string in state is kept when the API reports null.
func refreshedStringValue(current types.String, fromAPI *string) types.String {
	if fromAPI == nil && !current.IsNull() && current.ValueString() == "" {
		return current
	}
	return types.StringPointerValue(fromAPI)
}

// isResourceNotFoundError returns true if the error indicates the resource was not found
func isResourceNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	// Neither a request that ran out of time nor a retried 429 or 5xx says anything about whether the
	// resource exists, but their messages can carry the body of a proxy's error page, which the
	// fallback below would otherwise read, and a Read acting on that removes a live resource from state.
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return false
	}
	var tokenErr *tokenSourceError
	if errors.As(err, &tokenErr) {
		return false
	}
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		// The status field is authoritative for REST failures: the body is never rendered into the
		// message, so the regex fallback below cannot see it.
		if apiErr.StatusCode == http.StatusNotFound {
			return true
		}
		if apiErr.StatusCode == 0 || apiErr.StatusCode == http.StatusTooManyRequests || apiErr.StatusCode >= 500 {
			return false
		}
	}
	var errList gqlerror.List
	if errors.As(err, &errList) {
		for _, e := range errList {
			if resourceNotFoundRegex.MatchString(e.Message) {
				return true
			}
		}
		return false
	}
	return resourceNotFoundRegex.MatchString(err.Error())
}

// isPipelineScheduleNotFoundError reports whether err indicates the pipeline schedule itself is
// missing. It is tighter than isResourceNotFoundError, which also matches "No pipeline found" —
// a message pipelineScheduleDelete returns when the schedule's parent pipeline is invisible to
// the viewer (archived pipeline, missing RBAC, token in the wrong org). The schedule may still
// exist upstream in that case, so a schedule Delete must surface the error rather than swallow it.
func isPipelineScheduleNotFoundError(err error) bool {
	if !isResourceNotFoundError(err) {
		return false
	}
	var errList gqlerror.List
	if errors.As(err, &errList) {
		for _, e := range errList {
			if strings.Contains(strings.ToLower(e.Message), "schedule") {
				return true
			}
		}
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "schedule")
}

// isActiveJobsError returns true if the error indicates the pipeline has active jobs/builds preventing deletion
func isActiveJobsError(err error) bool {
	if err == nil {
		return false
	}
	var errList gqlerror.List
	if errors.As(err, &errList) {
		for _, e := range errList {
			if activeJobsRegex.MatchString(e.Message) {
				return true
			}
		}
		return false
	}
	return activeJobsRegex.MatchString(err.Error())
}

// isAlreadyExistsError returns true if the error indicates the resource already exists
func isAlreadyExistsError(err error) bool {
	if err == nil {
		return false
	}
	var errList gqlerror.List
	if errors.As(err, &errList) {
		for _, e := range errList {
			if alreadyExistsRegex.MatchString(e.Message) {
				return true
			}
		}
		return false
	}
	return alreadyExistsRegex.MatchString(err.Error())
}

// isTransientError returns true if the error is a transient, retryable backend condition
// (e.g. "clusterCreate Cluster creation is currently busy, please try again"). These arrive
// in a GraphQL 200 response body, so the retryablehttp client never retries them.
func isTransientError(err error) bool {
	if err == nil {
		return false
	}
	// A REST failure is never the 200-body throttle this matches, and its retryable statuses have
	// already been retried by the http client. Reading the phrase out of a 5xx body would re-run the
	// whole operation on top of those attempts, creates included.
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		return false
	}
	var tokenErr *tokenSourceError
	if errors.As(err, &tokenErr) {
		return false
	}
	var errList gqlerror.List
	if errors.As(err, &errList) {
		for _, e := range errList {
			if transientErrorRegex.MatchString(e.Message) {
				return true
			}
		}
		return false
	}
	return transientErrorRegex.MatchString(err.Error())
}

// gqlErrorContains reports whether any GraphQL error in err contains substring s.
// Falls back to strings.Contains(err.Error(), s) for non-gqlerror errors.
func gqlErrorContains(err error, s string) bool {
	if err == nil {
		return false
	}
	var errList gqlerror.List
	if errors.As(err, &errList) {
		for _, e := range errList {
			if strings.Contains(e.Message, s) {
				return true
			}
		}
		return false
	}
	return strings.Contains(err.Error(), s)
}

// GetOrganizationID retrieves the Buildkite organization ID associated with the supplied slug
func GetOrganizationID(ctx context.Context, slug string, client *graphql.Client) (string, error) {
	var query struct {
		Organization struct {
			ID graphql.ID
		} `graphql:"organization(slug: $slug)"`
	}
	vars := map[string]interface{}{
		"slug": slug,
	}
	err := client.Query(ctx, &query, vars)
	if err != nil {
		return "", err
	}

	id, ok := query.Organization.ID.(string)
	if !ok {
		return "", fmt.Errorf("organization %s not found", slug)
	}

	return id, nil
}

// GetTeamID retrieves the Buildkite team ID associated with the supplied team slug
func GetTeamID(slug string, client *Client) (string, error) {
	// Make sure the slug is prefixed with the organization
	prefix := fmt.Sprintf("%s/", client.organization)
	if !strings.HasPrefix(slug, prefix) {
		slug = prefix + slug
	}
	var query struct {
		Team TeamNode `graphql:"team(slug: $slug)"`
	}
	params := map[string]interface{}{
		"slug": graphql.ID(slug),
	}
	err := client.graphql.Query(context.Background(), &query, params)
	if err != nil {
		return "", err
	}
	id := string(query.Team.ID)
	log.Printf("Found id '%s' for team '%s'.", id, slug)
	return id, nil
}

var uuidRegex = regexp.MustCompile("^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$")

func isUUID(uuid string) bool {
	return uuidRegex.MatchString(uuid)
}

func getenv(key string) string {
	val, ok := os.LookupEnv(key)
	if !ok {
		return os.Getenv("BUILDKITE_ORGANIZATION")
	}
	return val
}

func createCidrSliceFromList(cidrList types.List) []string {
	cidrs := make([]string, len(cidrList.Elements()))
	for i, v := range cidrList.Elements() {
		cidrs[i] = strings.Trim(v.String(), "\"")
	}

	return cidrs
}

// retryContextError wraps an error for use with hashicorp/terraform-plugin-sdk/v2/helper/retry.
// The underlying http client already retries transport and status errors, so we treat errors as
// non-retryable here to avoid duplicate retries. The exception is transient backend errors that
// arrive in a GraphQL 200 body (e.g. "... is currently busy, please try again"): the http client
// can't act on those, so we mark them retryable and let RetryContext back off within its timeout.
func retryContextError(err error) *retry.RetryError {
	if err == nil {
		return nil
	}
	if isTransientError(err) {
		return retry.RetryableError(err)
	}
	return retry.NonRetryableError(err)
}

var (
	// https://buildkite.com/docs/apis/rest-api/pipelines#deriving-a-pipeline-slug-from-the-pipelines-name
	importPipelineSlugRegex = regexp.MustCompile(`^[a-zA-Z0-9]+[a-zA-Z0-9-]*$`)
	importTeamSlugRegex     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	importUuidRegex         = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	graphqlIDRegex          = regexp.MustCompile(`^[A-Za-z]+---[0-9a-f-]{36}$`)
)

// isGraphqlID reports whether id is a Buildkite GraphQL ID, which is the base64 encoding of "<Type>---<uuid>"
func isGraphqlID(id string) bool {
	decoded, err := base64.StdEncoding.DecodeString(id)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(id)
	}
	return err == nil && graphqlIDRegex.Match(decoded)
}

// parsePipelineImportID returns the pipeline slug when id is one rather than a GraphQL ID
func parsePipelineImportID(id string) (string, bool) {
	if isGraphqlID(id) || !importPipelineSlugRegex.MatchString(id) {
		return "", false
	}
	return id, true
}

// parseTeamImportID returns the team slug when id is one rather than a GraphQL ID
func parseTeamImportID(id string) (string, bool) {
	if isGraphqlID(id) || !importTeamSlugRegex.MatchString(id) {
		return "", false
	}
	return id, true
}

// parsePipelineScheduleImportID splits "<pipeline slug>/<schedule uuid>"
func parsePipelineScheduleImportID(id string) (pipeline, uuid string, ok bool) {
	pipeline, uuid, ok = strings.Cut(id, "/")
	if !ok || !importPipelineSlugRegex.MatchString(pipeline) || !importUuidRegex.MatchString(uuid) {
		return "", "", false
	}
	return pipeline, uuid, true
}

// parsePipelineTeamImportID splits "<pipeline slug>/<team slug>"
func parsePipelineTeamImportID(id string) (pipeline, team string, ok bool) {
	pipeline, team, ok = strings.Cut(id, "/")
	if !ok || !importPipelineSlugRegex.MatchString(pipeline) || !importTeamSlugRegex.MatchString(team) {
		return "", "", false
	}
	return pipeline, team, true
}

// parseTeamMemberImportID splits "<team slug>/<email>", leaving the email for the lookup to validate
func parseTeamMemberImportID(id string) (team, email string, ok bool) {
	team, email, ok = strings.Cut(id, "/")
	if !ok || !importTeamSlugRegex.MatchString(team) || !strings.Contains(email, "@") {
		return "", "", false
	}
	return team, email, true
}

// parseClusterQueueImportID splits "<cluster uuid>/<queue key>", leaving the key for the lookup to validate
func parseClusterQueueImportID(id string) (cluster, key string, ok bool) {
	cluster, key, ok = strings.Cut(id, "/")
	if !ok || !importUuidRegex.MatchString(cluster) || key == "" {
		return "", "", false
	}
	return cluster, key, true
}
