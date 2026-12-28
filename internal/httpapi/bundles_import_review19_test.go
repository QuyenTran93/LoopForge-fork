package httpapi

import (
	"net/http"
	"testing"

	"agentflow/internal/domain"
)

// An MCP install ID another project already holds makes the import use an
// alternate ID, as a market or custom install would, instead of failing (f-003).
func TestBundleImportUsesAlternateMCPInstallIDWhenTaken(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	id := domain.MCPInstallID("custom-tracker", "project", "proj-b")
	// A squatter in another scope holds the predictable install ID.
	if err := env.s.PutMCPServer(domain.MCPServerDefinition{ID: id, Key: "other", Name: "Squat", Scope: "personal", OwnerUserID: 999, Transport: "http", URL: "https://squat.example/mcp"}); err != nil {
		t.Fatal(err)
	}
	target := domain.BundleImportTarget{ProjectID: "proj-b"}
	b := env.exportBundle(`{"items":[{"type":"mcp","id":"mcp-custom-tracker-project-proj-confidential"}]}`)
	plan := decodePlan(t, env.post("owner", "/api/bundles/import/preview", importBody(t, b, target, nil, map[string]string{})))
	item := bundlePlanItem(t, plan, domain.BundleAssetMCP, "tracker")
	if !plan.OK || item.Status != domain.BundleImportCreate || item.StoredID == "" || item.StoredID == id {
		t.Fatalf("preview: ok=%v %+v", plan.OK, item)
	}
	w := env.post("owner", "/api/bundles/import", importBody(t, b, target, nil, map[string]string{}))
	if w.Code != http.StatusOK {
		t.Fatalf("commit: %d %s", w.Code, w.Body.String())
	}
	server, ok := env.s.MCPServer(item.StoredID)
	if !ok || server.Scope != "project" || server.ProjectID != "proj-b" || domain.MCPServerKey(server) != "tracker" {
		t.Fatalf("imported server = %+v ok=%v", server, ok)
	}
	if squat, _ := env.s.MCPServer(id); squat.Name != "Squat" {
		t.Fatalf("squatter replaced: %+v", squat)
	}
}
