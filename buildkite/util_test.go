package buildkite

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

func TestAccGetOrganizationIDMissing(t *testing.T) {
	if os.Getenv("TF_ACC") == "" {
		t.Skip("set TF_ACC to run live acceptance tests")
	}
	testAccPreCheck(t)

	slug := "doesnt match API key"

	client := getTestClient()
	client.organization = slug
	org, err := client.GetOrganizationID(t.Context())
	if err == nil {
		t.Fatal("No error occurred")
	}
	if org != nil {
		t.Fatalf("Nonexistent organization found")
	}
}

func TestIsResourceNotFoundError(t *testing.T) {
	tests := []struct {
		name        string
		err         error
		shouldMatch bool
	}{
		{
			name:        "nil error",
			err:         nil,
			shouldMatch: false,
		},
		{
			name:        "not found plain error",
			err:         errors.New("Resource not found"),
			shouldMatch: true,
		},
		{
			name:        "no longer exists plain error",
			err:         errors.New("This resource no longer exists"),
			shouldMatch: true,
		},
		{
			name:        "gqlerror.List not found",
			err:         gqlerror.List{&gqlerror.Error{Message: "No Pipeline found"}},
			shouldMatch: true,
		},
		{
			name:        "gqlerror.List no longer exists",
			err:         gqlerror.List{&gqlerror.Error{Message: "This resource no longer exists"}},
			shouldMatch: true,
		},
		{
			name:        "gqlerror.List unrelated",
			err:         gqlerror.List{&gqlerror.Error{Message: "Network connection failed"}},
			shouldMatch: false,
		},
		{
			name:        "unrelated plain error",
			err:         errors.New("Network connection failed"),
			shouldMatch: false,
		},
		{
			name:        "404 with a not found body",
			err:         &apiError{Method: "GET", URL: "/x", StatusCode: 404, Body: `{"message":"Not Found"}`},
			shouldMatch: true,
		},
		// A retried status or a spent deadline says nothing about whether the resource exists, even
		// when the body of a proxy's error page happens to say "not found".
		{
			name:        "retried 503 with a not found body",
			err:         &apiError{Method: "POST", URL: "/v1", StatusCode: 503, Attempts: 4, Body: "upstream not found", Err: context.DeadlineExceeded},
			shouldMatch: false,
		},
		{
			name:        "429 with a not found body",
			err:         &apiError{Method: "POST", URL: "/v1", StatusCode: 429, Body: "not found"},
			shouldMatch: false,
		},
		{
			name:        "deadline wrapping a not found message",
			err:         fmt.Errorf("resource not found yet: %w", context.DeadlineExceeded),
			shouldMatch: false,
		},
		{
			name:        "token exchange 404 is not resource not found",
			err:         fmt.Errorf("POST /v1: %w", &tokenSourceError{err: errors.New("Workload identity not found")}),
			shouldMatch: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isResourceNotFoundError(tt.err)
			if result != tt.shouldMatch {
				t.Errorf("isResourceNotFoundError(%v) = %v, want %v", tt.err, result, tt.shouldMatch)
			}
		})
	}
}

func TestIsPipelineScheduleNotFoundError(t *testing.T) {
	tests := []struct {
		name        string
		err         error
		shouldMatch bool
	}{
		{
			name:        "nil error",
			err:         nil,
			shouldMatch: false,
		},
		// The customer bug: a legitimate "No pipeline found" from pipelineScheduleDelete
		// (returned when the parent pipeline is archived or invisible to this viewer) must
		// NOT be treated as "already deleted" — the schedule can still be live upstream.
		{
			name:        "gqlerror.List no pipeline found is not swallowed",
			err:         gqlerror.List{&gqlerror.Error{Message: "No pipeline found"}},
			shouldMatch: false,
		},
		{
			name:        "gqlerror.List no pipeline schedule found is swallowed",
			err:         gqlerror.List{&gqlerror.Error{Message: "No pipeline schedule found"}},
			shouldMatch: true,
		},
		{
			name:        "gqlerror.List schedule no longer exists is swallowed",
			err:         gqlerror.List{&gqlerror.Error{Message: "This pipeline schedule no longer exists"}},
			shouldMatch: true,
		},
		{
			name:        "plain not found without schedule mention is not swallowed",
			err:         errors.New("Resource not found"),
			shouldMatch: false,
		},
		{
			name:        "plain not found with schedule mention is swallowed",
			err:         errors.New("pipeline schedule not found"),
			shouldMatch: true,
		},
		{
			name:        "unrelated plain error",
			err:         errors.New("Network connection failed"),
			shouldMatch: false,
		},
		// Ambient guards inherited from isResourceNotFoundError still apply.
		{
			name:        "retried 503 with a schedule-not-found body",
			err:         &apiError{Method: "POST", URL: "/v1", StatusCode: 503, Attempts: 4, Body: "schedule not found", Err: context.DeadlineExceeded},
			shouldMatch: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isPipelineScheduleNotFoundError(tt.err); got != tt.shouldMatch {
				t.Errorf("isPipelineScheduleNotFoundError(%v) = %v, want %v", tt.err, got, tt.shouldMatch)
			}
		})
	}
}

func TestIsAlreadyExistsError(t *testing.T) {
	tests := []struct {
		name        string
		err         error
		shouldMatch bool
	}{
		{
			name:        "nil error",
			err:         nil,
			shouldMatch: false,
		},
		{
			name:        "already been added error",
			err:         errors.New("This pipeline has already been added to this team"),
			shouldMatch: true,
		},
		{
			name:        "already exists error",
			err:         errors.New("Resource already exists"),
			shouldMatch: true,
		},
		{
			name:        "case insensitive already exists",
			err:         errors.New("ALREADY EXISTS in the system"),
			shouldMatch: true,
		},
		{
			name:        "unrelated error",
			err:         errors.New("Network connection failed"),
			shouldMatch: false,
		},
		{
			name:        "not found error",
			err:         errors.New("Resource not found"),
			shouldMatch: false,
		},
		{
			name:        "gqlerror.List already been added",
			err:         gqlerror.List{&gqlerror.Error{Message: "This pipeline has already been added to this team"}},
			shouldMatch: true,
		},
		{
			name:        "gqlerror.List unrelated",
			err:         gqlerror.List{&gqlerror.Error{Message: "Network connection failed"}},
			shouldMatch: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isAlreadyExistsError(tt.err)
			if result != tt.shouldMatch {
				t.Errorf("isAlreadyExistsError(%v) = %v, want %v", tt.err, result, tt.shouldMatch)
			}
		})
	}
}

func TestIsActiveJobsError(t *testing.T) {
	tests := []struct {
		name        string
		err         error
		shouldMatch bool
	}{
		{
			name:        "nil error",
			err:         nil,
			shouldMatch: false,
		},
		{
			name:        "active builds error",
			err:         errors.New("Cannot delete pipeline with active builds"),
			shouldMatch: true,
		},
		{
			name:        "running builds error",
			err:         errors.New("Pipeline has running builds"),
			shouldMatch: true,
		},
		{
			name:        "active jobs error",
			err:         errors.New("Cannot delete pipeline with active jobs"),
			shouldMatch: true,
		},
		{
			name:        "running jobs error",
			err:         errors.New("Pipeline has running jobs"),
			shouldMatch: true,
		},
		{
			name:        "builds are running error",
			err:         errors.New("builds are running"),
			shouldMatch: true,
		},
		{
			name:        "jobs are running error",
			err:         errors.New("jobs are running"),
			shouldMatch: true,
		},
		{
			name:        "case insensitive active builds",
			err:         errors.New("ACTIVE BUILDS prevent deletion"),
			shouldMatch: true,
		},
		{
			name:        "case insensitive running builds",
			err:         errors.New("Running Builds Found"),
			shouldMatch: true,
		},
		{
			name:        "unrelated error",
			err:         errors.New("Network connection failed"),
			shouldMatch: false,
		},
		{
			name:        "permission error",
			err:         errors.New("Insufficient permissions"),
			shouldMatch: false,
		},
		{
			name:        "gqlerror.List active builds",
			err:         gqlerror.List{&gqlerror.Error{Message: "Cannot delete pipeline with active builds"}},
			shouldMatch: true,
		},
		{
			name:        "gqlerror.List unrelated",
			err:         gqlerror.List{&gqlerror.Error{Message: "Insufficient permissions"}},
			shouldMatch: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isActiveJobsError(tt.err)
			if result != tt.shouldMatch {
				t.Errorf("isActiveJobsError(%v) = %v, want %v", tt.err, result, tt.shouldMatch)
			}
		})
	}
}

func TestParseImportIDs(t *testing.T) {
	t.Parallel()

	const (
		pipelineID     = "UGlwZWxpbmUtLS00MzVjYWQ1OC1lODFkLTQ1YWYtODYzNy1iMWNmODA3MDIzOGQ="
		teamPipelineID = "VGVhbVBpcGVsaW5lLS0tMmQ5ZmRjYjctMjJjYS00ZDU3LTkwMWMtYmI3NzY1MmM5ZTk2" // no padding, so shaped like a slug
		queueID        = "Q2x1c3RlclF1ZXVlLS0tNGM2YzNkYzEtM2Q5MC00NGQxLWIwNGMtNzBjYzRlZTg3NGJj"
		teamMemberID   = "VGVhbU1lbWJlci0tLTVlZDEyMmY2LTM2NjQtNDI1MS04YzMwLTc4NjRiMDdiZDQ4Zg=="
		uuid           = "0bd5ea7c-89b3-4f40-8ca3-ffac805771eb"
	)

	t.Run("pipeline", func(t *testing.T) {
		for id, want := range map[string]string{"my-pipeline": "my-pipeline", "My-Pipeline": "My-Pipeline", "pipeline2": "pipeline2", pipelineID: "", teamPipelineID: "", "-pipeline": "", "my_pipeline": "", "my-pipeline/x": "", "": ""} {
			if got, ok := parsePipelineImportID(id); got != want || ok != (want != "") {
				t.Errorf("parsePipelineImportID(%q) = %q, %t", id, got, ok)
			}
		}
	})

	t.Run("team", func(t *testing.T) {
		for id, want := range map[string]string{"everyone": "everyone", "deploy-team": "deploy-team", pipelineID: "", teamPipelineID: "", "Deploy-Team": "", "": ""} {
			if got, ok := parseTeamImportID(id); got != want || ok != (want != "") {
				t.Errorf("parseTeamImportID(%q) = %q, %t", id, got, ok)
			}
		}
	})

	t.Run("pipeline schedule", func(t *testing.T) {
		for id, want := range map[string]string{"my-pipeline/" + uuid: "my-pipeline " + uuid, "My-Pipeline/" + uuid: "My-Pipeline " + uuid, "my-pipeline/nightly": "", "my-pipeline": "", pipelineID: "", uuid + "/my-pipeline": ""} {
			pipeline, schedule, ok := parsePipelineScheduleImportID(id)
			if got := strings.TrimSpace(pipeline + " " + schedule); got != want || ok != (want != "") {
				t.Errorf("parsePipelineScheduleImportID(%q) = %q, %t", id, got, ok)
			}
		}
	})

	t.Run("pipeline team", func(t *testing.T) {
		for id, want := range map[string]string{"my-pipeline/deploy-team": "my-pipeline deploy-team", "My-Pipeline/everyone": "My-Pipeline everyone", "my-pipeline": "", "my-pipeline/Deploy": "", teamPipelineID: "", "a/b/c": ""} {
			pipeline, team, ok := parsePipelineTeamImportID(id)
			if got := strings.TrimSpace(pipeline + " " + team); got != want || ok != (want != "") {
				t.Errorf("parsePipelineTeamImportID(%q) = %q, %t", id, got, ok)
			}
		}
	})

	t.Run("team member", func(t *testing.T) {
		for id, want := range map[string]string{"everyone/someone@example.com": "everyone someone@example.com", "deploy-team/first.last+ci@example.com": "deploy-team first.last+ci@example.com", "everyone/someone": "", "Everyone/someone@example.com": "", "someone@example.com": "", teamMemberID: "", teamMemberID + "/someone@example.com": ""} {
			team, email, ok := parseTeamMemberImportID(id)
			if got := strings.TrimSpace(team + " " + email); got != want || ok != (want != "") {
				t.Errorf("parseTeamMemberImportID(%q) = %q, %t", id, got, ok)
			}
		}
	})

	t.Run("cluster queue", func(t *testing.T) {
		for id, want := range map[string]string{uuid + "/default": uuid + " default", uuid + "/linux_small_amd": uuid + " linux_small_amd", uuid + "/Mac-Silicon.1": uuid + " Mac-Silicon.1", uuid + "/": "", uuid: "", "default/" + uuid: "", queueID + "," + uuid: "", queueID: ""} {
			cluster, key, ok := parseClusterQueueImportID(id)
			if got := strings.TrimSpace(cluster + " " + key); got != want || ok != (want != "") {
				t.Errorf("parseClusterQueueImportID(%q) = %q, %t", id, got, ok)
			}
		}
	})
}

func TestNoSurroundingWhitespace(t *testing.T) {
	cases := map[string]bool{
		"":             true,
		"a":            true,
		":rocket:":     true,
		"🚀":            true,
		"#BADA55":      true,
		":a: :b:":      true,
		"\u200b":       true, // not Unicode White_Space, so the API keeps it
		" :rocket:":    false,
		":rocket: ":    false,
		" ":            false,
		"\t#BADA55":    false,
		"#BADA55\n":    false,
		"\v:rocket:":   false,
		":rocket:\x00": false,
		"\u00a0":       false,
		"\u3000":       false,
		"\u0085":       false,
	}
	for value, valid := range cases {
		req := validator.StringRequest{Path: path.Root("emoji"), ConfigValue: types.StringValue(value)}
		resp := &validator.StringResponse{}
		noSurroundingWhitespace().ValidateString(t.Context(), req, resp)
		if resp.Diagnostics.HasError() == valid {
			t.Errorf("%q: valid = %t, want %t", value, !resp.Diagnostics.HasError(), valid)
		}
	}
}
