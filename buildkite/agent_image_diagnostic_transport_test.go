package buildkite

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAgentImageDiagnosticTransport(t *testing.T) {
	for _, tc := range []struct {
		name, path, body, want string
		status                 int
	}{
		{"building", "/v2/organizations/acme/clusters/cluster/agent-images", `{"id":"profile","status":"BUILDING","dockerfile":"SECRET"}`, `status="BUILDING"`, 201},
		{"ready", "/v2/organizations/acme/clusters/cluster/agent-images/profile", `{"id":"profile","status":"READY","token":"SECRET"}`, `status="READY"`, 200},
		{"unexpected status", "/v2/organizations/acme/clusters/cluster/agent-images/profile", `{"id":"profile","status":"ready"}`, `status="ready"`, 200},
		{"missing status", "/v2/organizations/acme/clusters/cluster/agent-images/profile", `{"id":"profile","token":"SECRET"}`, `status=""`, 200},
		{"invalid JSON", "/v2/organizations/acme/clusters/cluster/agent-images/profile", `SECRET`, `decoded=false`, 200},
		{"API error", "/v2/organizations/acme/clusters/cluster/agent-images/profile", `{"message":"SECRET"}`, `http_status=429`, 429},
		{"unrelated request", "/v2/organizations/acme/clusters/cluster", `{"token":"SECRET"}`, "", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs strings.Builder
			d := &agentImageDiagnosticTransport{
				started: time.Now(),
				logf:    func(f string, args ...any) { fmt.Fprintf(&logs, f+"\n", args...) },
				next: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					if req.Header.Get("Authorization") != "Bearer SECRET" {
						t.Error("request headers were changed")
					}
					return &http.Response{StatusCode: tc.status, Header: http.Header{"X-Secret": {"SECRET"}}, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
				}),
			}
			req := httptest.NewRequest(http.MethodGet, "https://example.test"+tc.path, nil)
			req.Header.Set("Authorization", "Bearer SECRET")
			resp, err := d.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if err := resp.Body.Close(); err != nil {
				t.Fatal(err)
			}
			if string(body) != tc.body || resp.StatusCode != tc.status || resp.Header.Get("X-Secret") != "SECRET" {
				t.Fatal("diagnostics changed the response")
			}
			if strings.Contains(logs.String(), "SECRET") {
				t.Fatal("diagnostics exposed non-allowlisted content")
			}
			if tc.want == "" {
				if logs.Len() != 0 {
					t.Fatalf("unrelated request was logged: %s", logs.String())
				}
			} else if !strings.Contains(logs.String(), tc.want) || !strings.Contains(logs.String(), "phase=request") || !strings.Contains(logs.String(), "elapsed=") {
				t.Fatalf("missing diagnostic fields: %s", logs.String())
			}
		})
	}
}

func TestAgentImageDiagnosticTransportError(t *testing.T) {
	var logs strings.Builder
	wantErr := errors.New("SECRET")
	d := &agentImageDiagnosticTransport{
		started: time.Now(),
		logf:    func(f string, args ...any) { fmt.Fprintf(&logs, f+"\n", args...) },
		next:    roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, wantErr }),
	}
	req := httptest.NewRequest(http.MethodGet, "https://example.test/v2/organizations/acme/clusters/cluster/agent-images/profile", nil)
	_, err := d.RoundTrip(req)
	if !errors.Is(err, wantErr) || !strings.Contains(logs.String(), "phase=request-error") || strings.Contains(logs.String(), "SECRET") {
		t.Fatalf("error was changed or exposed: logs=%s", logs.String())
	}
}

func TestAgentImageDiagnosticBodyPreservesReadAndCloseErrors(t *testing.T) {
	wantErr := errors.New("read or close failed")
	body := &agentImageDiagnosticBody{
		ReadCloser: diagnosticFailingBody{err: wantErr},
		record: func(got []byte) {
			if string(got) != "partial" {
				t.Fatalf("captured body = %q", got)
			}
		},
	}
	got, err := io.ReadAll(body)
	if string(got) != "partial" || !errors.Is(err, wantErr) {
		t.Fatal("response read behavior changed")
	}
	if !errors.Is(body.Close(), wantErr) {
		t.Fatal("response close error was lost")
	}
}

type diagnosticFailingBody struct{ err error }

func (b diagnosticFailingBody) Read(p []byte) (int, error) { return copy(p, "partial"), b.err }
func (b diagnosticFailingBody) Close() error               { return b.err }

func TestAgentImageDiagnosticBodyBoundsCapture(t *testing.T) {
	original := strings.Repeat("x", 128*1024)
	body := &agentImageDiagnosticBody{
		ReadCloser: io.NopCloser(strings.NewReader(original)),
		record: func(got []byte) {
			if len(got) != 64*1024 {
				t.Fatalf("captured %d bytes", len(got))
			}
		},
	}
	got, err := io.ReadAll(body)
	if err != nil || string(got) != original {
		t.Fatal("capture limit changed the response")
	}
	if err := body.Close(); err != nil {
		t.Fatal(err)
	}
}
