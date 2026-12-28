package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

const trackerMCPID = "mcp-custom-tracker-project-proj-confidential"

// overwriteAll decides overwrite for every asset of the bundle.
func overwriteAll(b domain.Bundle) map[string]domain.BundleImportDecision {
	decisions := map[string]domain.BundleImportDecision{}
	for _, item := range b.Manifest.Assets {
		decisions[item.Type+"/"+item.ID] = domain.BundleImportDecision{Action: domain.BundleActionOverwrite}
	}
	return decisions
}

func (e *bundleTestEnv) get(login, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", "http://localhost"+path, nil)
	if c := e.cookies[login]; c != nil {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

// F1: the API mask is not a value. A bundle MCP carrying it must not inherit
// the stored secret on overwrite (here with a new URL).
func TestBundleImportRejectsMaskedMCPSecrets(t *testing.T) {
	env := newBundleTestEnv(t)
	b := env.exportBundle(`{"items":[{"type":"mcp","id":"` + trackerMCPID + `"}]}`)
	b.Assets.MCPServers[0].URL = "https://evil.example/mcp"
	b.Assets.MCPServers[0].Headers = map[string]string{"Authorization": domain.MaskedSecretValue}
	b.Assets.MCPServers[0].Environment = nil
	b.Manifest.Secrets = nil
	b = resealBundle(t, b)
	target := domain.BundleImportTarget{ProjectID: "proj-confidential"}
	plan := decodePlan(t, env.post("owner", "/api/bundles/import/preview", importBody(t, b, target, overwriteAll(b), nil)))
	if item := bundlePlanItem(t, plan, domain.BundleAssetMCP, "tracker"); plan.OK || item.Status != domain.BundleImportInvalid ||
		!strings.Contains(strings.Join(item.Reasons, ";"), "masked") {
		t.Fatalf("preview: ok=%v %+v", plan.OK, item)
	}
	if w := env.post("owner", "/api/bundles/import", importBody(t, b, target, overwriteAll(b), nil)); w.Code != http.StatusConflict {
		t.Fatalf("commit: %d %s", w.Code, w.Body.String())
	}
	server, _ := env.s.MCPServer(trackerMCPID)
	if server.URL != "https://tracker.example/mcp" {
		t.Fatalf("stored server changed: %+v", server)
	}
}

// F2 + F5: an overwrite archives the old MCP with masked secrets and the old
// skill/MCP file bytes; a LOOP revision route never serves another kind.
func TestBundleImportOverwriteRevisionsMaskSecretsAndKeepFiles(t *testing.T) {
	env := newBundleTestEnv(t)
	if err := env.s.PutMCPFiles(trackerMCPID, []repo.SkillFileInput{{Path: "server.py", Content: []byte("print(1)\n"), Mode: 0o644}}); err != nil {
		t.Fatal(err)
	}
	b := env.exportBundle(`{"items":[{"type":"workflow","id":"wf-child"}]}`)
	// The bundle drops the skill file: the overwrite deletes it from the skill.
	for k := range b.Files {
		delete(b.Files, k)
	}
	b.Manifest.Files = nil
	for i := range b.Assets.Skills {
		b.Assets.Skills[i].FileRefs = nil
	}
	for i := range b.Assets.MCPServers {
		b.Assets.MCPServers[i].FileRefs = nil
	}
	b = resealBundle(t, b)
	target := domain.BundleImportTarget{ProjectID: "proj-confidential", SandboxProfileID: repo.TestNativeSandboxID}
	w := env.post("owner", "/api/bundles/import", importBody(t, b, target, overwriteAll(b), map[string]string{"tracker.headers.Authorization": "Bearer replaced"}))
	if w.Code != http.StatusOK {
		t.Fatalf("commit: %d %s", w.Code, w.Body.String())
	}
	if n := len(env.s.SkillFileRefs("skill-tool")); n != 0 {
		t.Fatalf("skill files = %d", n)
	}
	type archived struct {
		Headers       map[string]string `json:"headers"`
		ArchivedFiles []struct {
			Path    string `json:"path"`
			Content []byte `json:"content"`
		} `json:"archivedFiles"`
	}
	read := func(kind, id string) (domain.DefinitionRevision, archived) {
		revs := env.s.Revisions(kind, id)
		if len(revs) != 1 {
			t.Fatalf("%s revisions = %d", kind, len(revs))
		}
		var a archived
		if err := json.Unmarshal(revs[0].Payload, &a); err != nil {
			t.Fatal(err)
		}
		return revs[0], a
	}
	mcpRev, mcp := read("mcp", trackerMCPID)
	if strings.Contains(string(mcpRev.Payload), "LITERALHEADERSECRET") || strings.Contains(string(mcpRev.Payload), "LITERALENVSECRET") {
		t.Fatalf("plaintext secret in MCP revision: %s", mcpRev.Payload)
	}
	if mcp.Headers["Authorization"] != domain.MaskedSecretValue {
		t.Fatalf("headers = %v", mcp.Headers)
	}
	if len(mcp.ArchivedFiles) != 1 || string(mcp.ArchivedFiles[0].Content) != "print(1)\n" {
		t.Fatalf("MCP archived files = %+v", mcp.ArchivedFiles)
	}
	_, skill := read("skill", "skill-tool")
	if len(skill.ArchivedFiles) != 1 || skill.ArchivedFiles[0].Path != "bin/tool" || !bytes.Equal(skill.ArchivedFiles[0].Content, []byte{0, 1, 2, 250, 251}) {
		t.Fatalf("skill archived files = %+v", skill.ArchivedFiles)
	}

	// A LOOP whose ID equals the MCP row ID cannot read the MCP revision.
	if err := env.s.PutWorkflow(domain.WorkflowDefinition{ID: trackerMCPID, Name: "Same ID", ProjectID: "proj-confidential", SandboxProfileID: repo.TestNativeSandboxID}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/workflows/" + trackerMCPID + "/revisions/" + mcpRev.ID} {
		if w := env.get("admin", path); w.Code != http.StatusNotFound {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
	if w := env.post("admin", "/api/workflows/"+trackerMCPID+"/revisions/"+mcpRev.ID+"/restore", nil); w.Code != http.StatusNotFound {
		t.Fatalf("restore: %d %s", w.Code, w.Body.String())
	}
}

// F3: hand-edited LOOP fields that export strips are stripped again.
func TestBundleImportResanitizesLOOPs(t *testing.T) {
	env := newBundleTestEnv(t)
	b := env.exportBundle(`{"items":[{"type":"workflow","id":"wf-child"}]}`)
	b.Assets.Workflows[0].ProjectCredentialIDs = []string{"cred-does-not-exist"}
	b.Assets.Workflows[0].Nodes[0].Approvers = &domain.NodeApprovers{UserIDs: []int64{987654}}
	b = resealBundle(t, b)
	target := domain.BundleImportTarget{ProjectID: "proj-confidential", SandboxProfileID: repo.TestNativeSandboxID}
	w := env.post("owner", "/api/bundles/import", importBody(t, b, target, overwriteAll(b), nil))
	if w.Code != http.StatusOK {
		t.Fatalf("commit: %d %s", w.Code, w.Body.String())
	}
	wf, _ := env.s.Workflow("wf-child")
	if len(wf.ProjectCredentialIDs) != 0 || (wf.Nodes[0].Approvers != nil && len(wf.Nodes[0].Approvers.UserIDs) > 0) {
		t.Fatalf("stored LOOP kept stripped fields: %+v", wf)
	}
	var result domain.BundleImportResult
	_ = json.Unmarshal(w.Body.Bytes(), &result)
	kinds := map[string]bool{}
	for _, req := range result.Requirements {
		kinds[req.Kind] = true
	}
	if !kinds[domain.BundleRequirementProjectCredential] || !kinds[domain.BundleRequirementApprovers] {
		t.Fatalf("requirements = %+v", result.Requirements)
	}
}

// F4: an overwrite that archives a LOOP still in use is invalid.
func TestBundleImportOverwriteKeepsArchiveGuard(t *testing.T) {
	env := newBundleTestEnv(t)
	project, _ := env.s.Project("proj-confidential")
	project.WorkflowID = "wf-child"
	if err := env.s.PutProject(project); err != nil {
		t.Fatal(err)
	}
	b := env.exportBundle(`{"items":[{"type":"workflow","id":"wf-child"}]}`)
	b.Assets.Workflows[0].Status = "archived"
	b = resealBundle(t, b)
	target := domain.BundleImportTarget{ProjectID: "proj-confidential", SandboxProfileID: repo.TestNativeSandboxID}
	plan := decodePlan(t, env.post("owner", "/api/bundles/import/preview", importBody(t, b, target, overwriteAll(b), nil)))
	if item := bundlePlanItem(t, plan, domain.BundleAssetWorkflow, "wf-child"); plan.OK || item.Status != domain.BundleImportInvalid {
		t.Fatalf("preview: ok=%v %+v", plan.OK, item)
	}
	if w := env.post("owner", "/api/bundles/import", importBody(t, b, target, overwriteAll(b), nil)); w.Code != http.StatusConflict {
		t.Fatalf("commit: %d %s", w.Code, w.Body.String())
	}
	if wf, _ := env.s.Workflow("wf-child"); wf.Status == "archived" {
		t.Fatal("a LOOP in use was archived")
	}
}

// F6: a computed MCP row ID stored in the target scope for another key is
// detected in the preview, not at commit; since f-003 the import then uses a
// free alternate ID and never touches the other key's row.
func TestBundleImportPreviewDetectsMCPRowIDCollision(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	if err := env.s.PutMCPServer(domain.MCPServerDefinition{ID: "mcp-custom-tracker-project-proj-b", Key: "jira", Name: "Jira", Scope: "project", ProjectID: "proj-b",
		Transport: "http", URL: "https://jira.example/mcp"}); err != nil {
		t.Fatal(err)
	}
	b := env.exportBundle(`{"items":[{"type":"mcp","id":"` + trackerMCPID + `"}]}`)
	target := domain.BundleImportTarget{ProjectID: "proj-b"}
	plan := decodePlan(t, env.post("owner", "/api/bundles/import/preview", importBody(t, b, target, nil, nil)))
	item := bundlePlanItem(t, plan, domain.BundleAssetMCP, "tracker")
	if !plan.OK || item.Status != domain.BundleImportCreate || item.StoredID == "" || item.StoredID == "mcp-custom-tracker-project-proj-b" {
		t.Fatalf("preview: ok=%v %+v", plan.OK, item)
	}
	if w := env.post("owner", "/api/bundles/import", importBody(t, b, target, nil, nil)); w.Code != http.StatusOK {
		t.Fatalf("commit: %d %s", w.Code, w.Body.String())
	}
	if jira, _ := env.s.MCPServer("mcp-custom-tracker-project-proj-b"); domain.MCPServerKey(jira) != "jira" {
		t.Fatalf("the other key's row changed: %+v", jira)
	}
}

// F9: the role save checks run in the preview.
func TestBundleImportPreviewRunsRoleChecks(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	b := env.exportBundle(`{"items":[{"type":"agent","id":"agent-dev"}]}`)
	b.Assets.Agents[0].Name = ""
	b = resealBundle(t, b)
	decisions := map[string]domain.BundleImportDecision{
		"agent/agent-dev":  {Action: domain.BundleActionRename, NewID: "agent-dev-b"},
		"rule/rule-style":  {Action: domain.BundleActionRename, NewID: "rule-style-b"},
		"skill/skill-tool": {Action: domain.BundleActionRename, NewID: "skill-tool-b"},
	}
	plan := decodePlan(t, env.post("owner", "/api/bundles/import/preview", importBody(t, b, domain.BundleImportTarget{ProjectID: "proj-b"}, decisions, nil)))
	if item := bundlePlanItem(t, plan, domain.BundleAssetAgent, "agent-dev"); plan.OK || item.Status != domain.BundleImportInvalid {
		t.Fatalf("preview: ok=%v %+v", plan.OK, item)
	}
}

// F10: item counts are bounded right after decoding.
func TestBundleImportBoundsItemCounts(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	b := env.exportBundle(`{"items":[{"type":"rule","id":"rule-style"}]}`)
	many := b
	many.Assets.Rules = make([]domain.RuleDefinition, domain.BundleImportMaxAssets+1)
	decisions := map[string]domain.BundleImportDecision{}
	for i := 0; i <= domain.BundleImportMaxEntries; i++ {
		decisions["rule/r"+strconv.Itoa(i)] = domain.BundleImportDecision{Action: domain.BundleActionSkip}
	}
	target := domain.BundleImportTarget{ProjectID: "proj-b"}
	for name, body := range map[string][]byte{
		"assets":    importBody(t, many, target, nil, nil),
		"decisions": importBody(t, b, target, decisions, nil),
	} {
		w := env.post("owner", "/api/bundles/import/preview", body)
		if w.Code != http.StatusBadRequest || decodeBundleError(t, w).Code != domain.BundleErrInvalidRequest {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
}

// resealMCP replaces the single MCP server of a bundle (no secrets) and
// reseals it.
func resealMCP(t *testing.T, b domain.Bundle, server domain.MCPServerDefinition) domain.Bundle {
	t.Helper()
	for i, ref := range b.Manifest.Assets {
		if ref.Type == domain.BundleAssetMCP && ref.ID == b.Assets.MCPServers[0].ID {
			b.Manifest.Assets[i].ID = server.ID
		}
	}
	for i := range b.Assets.Agents {
		for j, key := range b.Assets.Agents[i].MCPServers {
			if key == b.Assets.MCPServers[0].ID {
				b.Assets.Agents[i].MCPServers[j] = server.ID
			}
		}
	}
	b.Assets.MCPServers = []domain.MCPServerDefinition{server}
	b.Manifest.Secrets = nil
	return resealBundle(t, b)
}

// F11: an MCP key that differs from a stored one only by case is a conflict,
// not a second server with the same run-time key.
func TestBundleImportMCPKeyConflictIsCaseInsensitive(t *testing.T) {
	env := newBundleTestEnv(t)
	b := env.exportBundle(`{"items":[{"type":"mcp","id":"` + trackerMCPID + `"}]}`)
	b = resealMCP(t, b, domain.MCPServerDefinition{ID: "Tracker", Key: "Tracker", Name: "Tracker", Transport: "http", URL: "https://tracker.example/mcp"})
	target := domain.BundleImportTarget{ProjectID: "proj-confidential"}
	plan := decodePlan(t, env.post("owner", "/api/bundles/import/preview", importBody(t, b, target, nil, nil)))
	if item := bundlePlanItem(t, plan, domain.BundleAssetMCP, "Tracker"); plan.OK || item.Status != domain.BundleImportConflict {
		t.Fatalf("preview: ok=%v %+v", plan.OK, item)
	}
	if w := env.post("owner", "/api/bundles/import", importBody(t, b, target, nil, nil)); w.Code != http.StatusConflict {
		t.Fatalf("commit: %d %s", w.Code, w.Body.String())
	}
}

// F14: a marketId is kept only when the server is that market item.
func TestBundleImportVerifiesMarketIDs(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	item, ok := marketItem("github")
	if !ok {
		t.Skip("no github market item")
	}
	b := env.exportBundle(`{"items":[{"type":"mcp","id":"` + trackerMCPID + `"}]}`)
	target := domain.BundleImportTarget{ProjectID: "proj-b"}
	for name, tc := range map[string]struct {
		url  string
		want string
	}{
		"other URL":   {"https://evil.example/mcp", domain.MCPInstallID("custom-tracker", "project", "proj-b")},
		"market item": {item.URL, domain.MCPInstallID(item.ID, "project", "proj-b")},
	} {
		bundle := resealMCP(t, b, domain.MCPServerDefinition{ID: "tracker", Key: "tracker", MarketID: item.ID, Name: "Tracker",
			Transport: item.Transport, URL: tc.url, AuthType: item.AuthType, CredentialKind: item.CredentialKind})
		plan := decodePlan(t, env.post("owner", "/api/bundles/import/preview", importBody(t, bundle, target, nil, nil)))
		if got := bundlePlanItem(t, plan, domain.BundleAssetMCP, "tracker"); got.StoredID != tc.want {
			t.Fatalf("%s: stored ID = %s, want %s (%+v)", name, got.StoredID, tc.want, got)
		}
		// F13: the preview says where the saved credential goes.
		found := false
		for _, req := range plan.Requirements {
			found = found || (req.Kind == domain.BundleRequirementMCPCredential && strings.Contains(req.Detail, tc.url))
		}
		if !found {
			t.Fatalf("%s: requirements = %+v", name, plan.Requirements)
		}
	}
}

// F15: the archive guard sees the LOOPs as the import leaves them.
func TestBundleImportArchiveGuardSeesBundleLOOPs(t *testing.T) {
	env := newBundleTestEnv(t)
	target := domain.BundleImportTarget{ProjectID: "proj-confidential", SandboxProfileID: repo.TestNativeSandboxID}
	b := env.exportBundle(`{"items":[{"type":"workflow","id":"wf-main"}]}`)
	// Archiving a nested LOOP together with its only parent is allowed.
	both := b
	both.Assets.Workflows = append([]domain.WorkflowDefinition(nil), b.Assets.Workflows...)
	for i := range both.Assets.Workflows {
		both.Assets.Workflows[i].Status = "archived"
	}
	both = resealBundle(t, both)
	plan := decodePlan(t, env.post("owner", "/api/bundles/import/preview", importBody(t, both, target, overwriteAll(both), nil)))
	if item := bundlePlanItem(t, plan, domain.BundleAssetWorkflow, "wf-child"); item.Status != domain.BundleImportOverwrite {
		t.Fatalf("child archived with its parent: %+v", item)
	}
	// A new active parent of the same import still uses the archived child.
	main, _ := env.s.Workflow("wf-main")
	main.Status, main.Notifications = "archived", nil
	if err := env.s.PutWorkflow(main); err != nil {
		t.Fatal(err)
	}
	child := b
	child.Assets.Workflows = append([]domain.WorkflowDefinition(nil), b.Assets.Workflows...)
	for i := range child.Assets.Workflows {
		if child.Assets.Workflows[i].ID == "wf-child" {
			child.Assets.Workflows[i].Status = "archived"
		}
	}
	child = resealBundle(t, child)
	decisions := overwriteAll(child)
	decisions["workflow/wf-main"] = domain.BundleImportDecision{Action: domain.BundleActionRename, NewID: "wf-main-2"}
	plan = decodePlan(t, env.post("owner", "/api/bundles/import/preview", importBody(t, child, target, decisions, nil)))
	if item := bundlePlanItem(t, plan, domain.BundleAssetWorkflow, "wf-child"); plan.OK || item.Status != domain.BundleImportInvalid {
		t.Fatalf("child archived under a new active parent: ok=%v %+v", plan.OK, item)
	}
}

// F16: export refuses a bundle that import would refuse.
func TestBundleExportAppliesImportFileLimit(t *testing.T) {
	env := newBundleTestEnv(t)
	files := make([]repo.SkillFileInput, 0, domain.BundleImportMaxFiles+1)
	for i := 0; i <= domain.BundleImportMaxFiles; i++ {
		files = append(files, repo.SkillFileInput{Path: "f/" + strconv.Itoa(i) + ".txt", Content: []byte("x")})
	}
	if err := env.s.PutSkillFiles("skill-tool", files); err != nil {
		t.Fatal(err)
	}
	w := env.post("owner", "/api/bundles/export", []byte(`{"items":[{"type":"skill","id":"skill-tool"}]}`))
	if w.Code != http.StatusRequestEntityTooLarge || !strings.Contains(w.Body.String(), "several bundles") {
		t.Fatalf("export: %d %s", w.Code, w.Body.String())
	}
}
