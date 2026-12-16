package buildkite

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
)

// Keep diagnostics in the test binary, without enabling broad Terraform or HTTP
// logging. Only the live agent-image test opts into this provider wrapper.
func agentImageDiagnosticProviderFactories(t *testing.T) map[string]func() (tfprotov6.ProviderServer, error) {
	t.Helper()
	if os.Getenv("BUILDKITE_AGENT_IMAGE_DIAGNOSTIC") != "1" {
		return protoV6ProviderFactories()
	}
	p := &agentImageDiagnosticProvider{
		Provider: New("testing"),
		started:  time.Now(),
		logf:     t.Logf,
	}
	return map[string]func() (tfprotov6.ProviderServer, error){
		"buildkite": providerserver.NewProtocol6WithError(p),
	}
}

type agentImageDiagnosticProvider struct {
	provider.Provider
	started time.Time
	logf    func(string, ...any)
}

func (p *agentImageDiagnosticProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	p.Provider.Configure(ctx, req, resp)
	if resp.Diagnostics.HasError() {
		return
	}
	client, ok := resp.ResourceData.(*Client)
	if !ok {
		return
	}
	client.http.Transport = &agentImageDiagnosticTransport{
		next: client.http.Transport, started: p.started, logf: p.logf,
	}
}

type agentImageDiagnosticTransport struct {
	next    http.RoundTripper
	started time.Time
	logf    func(string, ...any)
}

func (d *agentImageDiagnosticTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	parts := strings.Split(strings.Trim(req.URL.Path, "/"), "/")
	if len(parts) < 6 || len(parts) > 7 || parts[0] != "v2" || parts[1] != "organizations" || parts[3] != "clusters" || parts[5] != "agent-images" {
		return d.next.RoundTrip(req)
	}
	profile := ""
	if len(parts) == 7 {
		profile = parts[6]
	}
	started := time.Now()
	d.logf("agent-image diagnostic time=%s elapsed=%s phase=request method=%s cluster=%q profile=%q",
		started.UTC().Format(time.RFC3339Nano), time.Since(d.started).Round(time.Millisecond), req.Method, parts[4], profile)
	resp, err := d.next.RoundTrip(req)
	if err != nil {
		// Errors can contain URLs or response bodies, so report only their type.
		d.logf("agent-image diagnostic time=%s elapsed=%s phase=request-error error_type=%T",
			time.Now().UTC().Format(time.RFC3339Nano), time.Since(d.started).Round(time.Millisecond), err)
		return resp, err
	}
	resp.Body = &agentImageDiagnosticBody{ReadCloser: resp.Body, record: func(body []byte) {
		// Decode only allowlisted identifiers and status, never Dockerfiles,
		// headers, error bodies, image contents, or credentials.
		var image struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		}
		decoded := false
		if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated {
			decoded = json.Unmarshal(body, &image) == nil
		}
		d.logf("agent-image diagnostic time=%s elapsed=%s phase=response method=%s cluster=%q profile=%q http_status=%d duration=%s decoded=%t response_profile=%q status=%q",
			time.Now().UTC().Format(time.RFC3339Nano), time.Since(d.started).Round(time.Millisecond), req.Method, parts[4], profile,
			resp.StatusCode, time.Since(started).Round(time.Millisecond), decoded, image.ID, image.Status)
	}}
	return resp, nil
}

// Observe bytes as the real client reads them, preserving body, errors, and Close
// behavior. Bound the diagnostic copy independently of the client's response read.
type agentImageDiagnosticBody struct {
	io.ReadCloser
	body   bytes.Buffer
	once   sync.Once
	record func([]byte)
}

func (b *agentImageDiagnosticBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	const limit = 64 * 1024
	if remaining := limit - b.body.Len(); remaining > 0 {
		_, _ = b.body.Write(p[:min(n, remaining)])
	}
	return n, err
}

func (b *agentImageDiagnosticBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(func() { b.record(b.body.Bytes()) })
	return err
}
