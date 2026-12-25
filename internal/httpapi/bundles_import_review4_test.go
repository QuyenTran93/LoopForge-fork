package httpapi

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"net/http/httptest"

	"agentflow/internal/domain"
)

// Review 52a0adaa F14: an over-long asset ID or name is rejected before
// planning, with a short error that does not echo it.
func TestBundleImportRejectsLongIDsAndNames(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	long := strings.Repeat("x", 2<<20)
	for name, mutate := range map[string]func(b *domain.Bundle){
		"rule ID":   func(b *domain.Bundle) { b.Assets.Rules[0].ID = long },
		"rule name": func(b *domain.Bundle) { b.Assets.Rules[0].Name = long },
	} {
		b := env.exportBundle(`{"items":[{"type":"rule","id":"rule-style"}]}`)
		mutate(&b)
		w := env.post("owner", "/api/bundles/import/preview", importBody(t, b, domain.BundleImportTarget{ProjectID: "proj-b"}, nil, nil))
		if w.Code != http.StatusBadRequest || decodeBundleError(t, w).Code != domain.BundleErrInvalidRequest {
			t.Fatalf("%s: %d %.300s", name, w.Code, w.Body.String())
		}
		if w.Body.Len() > 1024 {
			t.Fatalf("%s: error body of %d bytes", name, w.Body.Len())
		}
	}
}

// Review 52a0adaa F10/F14: an over-long provided secret or MCP header value
// is rejected before the secret scan and before any expansion.
func TestBundleImportRejectsLongSecretsAndHeaders(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	b := env.exportBundle(`{"items":[{"type":"mcp","id":"` + trackerMCPID + `"}]}`)
	ref := b.Manifest.Secrets[0].Ref
	target := domain.BundleImportTarget{ProjectID: "proj-b"}
	w := env.post("owner", "/api/bundles/import/preview", importBody(t, b, target, nil, map[string]string{ref: strings.Repeat("s", domain.BundleImportMaxSecretBytes+1)}))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "exceeds") {
		t.Fatalf("long secret: %d %.300s", w.Code, w.Body.String())
	}
	b.Assets.MCPServers[0].Headers["X-Long"] = strings.Repeat("v", domain.BundleImportMaxMCPValueBytes+1)
	w = env.post("owner", "/api/bundles/import/preview", importBody(t, b, target, nil, nil))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "headers.X-Long") {
		t.Fatalf("long header: %d %.300s", w.Code, w.Body.String())
	}
}

// Review 52a0adaa F15: export runs every bundle check of an import, so an
// MCP server whose command an import would refuse is not exported.
func TestBundleExportAppliesImportChecks(t *testing.T) {
	env := newBundleTestEnv(t)
	if err := env.s.PutMCPServer(domain.MCPServerDefinition{
		ID: "mcp-custom-local-project-proj-confidential", Key: "local", Name: "Local", Scope: "project", ProjectID: "proj-confidential",
		Transport: "stdio", Command: "node", Args: []string{strings.Repeat("a", 24<<10)},
	}); err != nil {
		t.Fatal(err)
	}
	w := env.export("owner", `{"items":[{"type":"mcp","id":"mcp-custom-local-project-proj-confidential"}]}`)
	// Review 52a0adaa F19: not bundle_too_large, which means the 64 MiB size.
	if w.Code != http.StatusRequestEntityTooLarge || decodeBundleError(t, w).Code != domain.BundleErrLimitExceeded {
		t.Fatalf("export: %d %.300s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "command and arguments") {
		t.Fatalf("message: %s", w.Body.String())
	}
	rule, _ := env.s.Rule("rule-style")
	rule.Name = strings.Repeat("n", domain.BundleImportMaxNameBytes+1)
	if err := env.s.PutRule(rule); err != nil {
		t.Fatal(err)
	}
	if w := env.export("owner", `{"items":[{"type":"rule","id":"rule-style"}]}`); w.Code != http.StatusRequestEntityTooLarge ||
		decodeBundleError(t, w).Code != domain.BundleErrLimitExceeded || strings.Contains(w.Body.String(), "64 MiB") {
		t.Fatalf("long name export: %d %.300s", w.Code, w.Body.String())
	}
}

// Review 52a0adaa F16: when decoding the body fails the read deadline stays
// set, so the error reaches a client that stalled mid-body instead of
// net/http waiting, without a deadline, for the rest of the body before it
// writes the response.
func TestBundleImportStalledBodyGetsErrorResponse(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	setBundleImportTimings(t, time.Second, 300*time.Millisecond)
	srv := httptest.NewServer(env.h)
	defer srv.Close()

	pr, pw := io.Pipe()
	defer pw.Close()
	// Decoding fails on the syntax error; the client then stops sending
	// without ending the body.
	go func() {
		_, _ = pw.Write([]byte(`{"target":{"projectId":"proj-b"},"bundle":}` + strings.Repeat(" ", 1024)))
	}()
	req, err := http.NewRequest("POST", srv.URL+"/api/bundles/import/preview", pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", srv.URL)
	req.AddCookie(env.cookies["owner"])
	result := make(chan string, 1)
	go func() {
		resp, err := srv.Client().Do(req)
		if err != nil {
			result <- "error: " + err.Error()
			return
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		result <- resp.Status + " " + string(raw)
	}()
	select {
	case got := <-result:
		if !strings.HasPrefix(got, "400") || !strings.Contains(got, domain.BundleErrInvalidRequest) {
			t.Fatalf("stalled body: %.300s", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no error response for the stalled body")
	}
}
