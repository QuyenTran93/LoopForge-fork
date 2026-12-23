package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
)

func (e *bundleTestEnv) post(login, path string, body []byte) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "http://localhost"+path, strings.NewReader(string(body)))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://localhost")
	if c := e.cookies[login]; c != nil {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

func (e *bundleTestEnv) exportBundle(body string) domain.Bundle {
	e.t.Helper()
	w := e.export("admin", body)
	if w.Code != http.StatusOK {
		e.t.Fatalf("export: %d %s", w.Code, w.Body.String())
	}
	var b domain.Bundle
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil {
		e.t.Fatal(err)
	}
	return b
}

func importBody(t *testing.T, b any, target domain.BundleImportTarget, decisions map[string]domain.BundleImportDecision, secrets map[string]string) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"bundle": b, "target": target, "decisions": decisions, "secrets": secrets})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func decodePlan(t *testing.T, w *httptest.ResponseRecorder) domain.BundleImportPlan {
	t.Helper()
	var plan domain.BundleImportPlan
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
		t.Fatalf("decode plan: %v %s", err, w.Body.String())
	}
	return plan
}

// importTargetProject adds an empty project owned by "owner" with "viewer"
// as a read-only member.
func (e *bundleTestEnv) importTargetProject(id string) {
	e.t.Helper()
	owner, _ := e.s.UserByLoginName("owner")
	viewer, _ := e.s.UserByLoginName("viewer")
	if err := e.s.PutProject(domain.Project{ID: id, Name: id, OwnerID: owner.ID, Members: []domain.ProjectMember{{UserID: viewer.ID, Role: "viewer"}}}); err != nil {
		e.t.Fatal(err)
	}
}

func catalogRowCounts(t *testing.T, s *repo.Store) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	for _, table := range []string{"agents", "rules", "skills", "skill_files", "mcp_servers", "mcp_files", "workflows", "definition_revisions"} {
		var n int64
		if err := s.DB.Table(table).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		out[table] = n
	}
	return out
}

func TestBundleImportRejectsBadBundles(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	b := env.exportBundle(`{"items":[{"type":"workflow","id":"wf-child"}]}`)
	target := domain.BundleImportTarget{ProjectID: "proj-b", AutoSelectSandbox: true}
	check := func(name string, body []byte, status int, code string) domain.BundleError {
		t.Helper()
		w := env.post("owner", "/api/bundles/import/preview", body)
		if w.Code != status {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
		be := decodeBundleError(t, w)
		if be.Code != code {
			t.Fatalf("%s: code %s, want %s", name, be.Code, code)
		}
		return be
	}
	bad := b
	bad.FormatVersion = 2
	check("format", importBody(t, bad, target, nil, nil), http.StatusBadRequest, domain.BundleErrFormatUnsupported)

	bad = b
	bad.Checksum = strings.Repeat("0", 64)
	check("checksum", importBody(t, bad, target, nil, nil), http.StatusBadRequest, domain.BundleErrChecksumMismatch)

	bad = env.exportBundle(`{"items":[{"type":"workflow","id":"wf-child"}]}`)
	bad.Assets.Skills[0].Description = "tampered"
	bad.Checksum, _ = domain.BundleChecksum(bad)
	be := check("asset hash", importBody(t, bad, target, nil, nil), http.StatusBadRequest, domain.BundleErrAssetChecksumMismatch)
	if len(be.Details) != 1 || be.Details[0].AssetType != "skill" || be.Details[0].AssetID != "skill-tool" {
		t.Fatalf("details = %+v", be.Details)
	}

	bad = env.exportBundle(`{"items":[{"type":"workflow","id":"wf-child"}]}`)
	for k := range bad.Files {
		bad.Files[k] = "AAAA"
	}
	bad.Checksum, _ = domain.BundleChecksum(bad)
	be = check("file hash", importBody(t, bad, target, nil, nil), http.StatusBadRequest, domain.BundleErrAssetChecksumMismatch)
	if len(be.Details) != 1 || be.Details[0].Path != "bin/tool" {
		t.Fatalf("details = %+v", be.Details)
	}

	huge := []byte(`{"bundle":"` + strings.Repeat("a", domain.BundleMaxBytes) + `"}`)
	check("size", huge, http.StatusRequestEntityTooLarge, domain.BundleErrTooLarge)

	check("bad json", []byte(`{"bundle":`), http.StatusBadRequest, domain.BundleErrInvalidRequest)
	check("no bundle", []byte(`{"target":{"projectId":"proj-b"}}`), http.StatusBadRequest, domain.BundleErrInvalidRequest)
	check("bundle type", []byte(`{"bundle":"x"}`), http.StatusBadRequest, domain.BundleErrInvalidRequest)
	check("no project", importBody(t, b, domain.BundleImportTarget{}, nil, nil), http.StatusBadRequest, domain.BundleErrInvalidRequest)
	check("bad scope", importBody(t, b, domain.BundleImportTarget{ProjectID: "proj-b", MCPScope: "team"}, nil, nil), http.StatusBadRequest, domain.BundleErrInvalidRequest)
	check("unknown project", importBody(t, b, domain.BundleImportTarget{ProjectID: "nope"}, nil, nil), http.StatusNotFound, domain.BundleErrItemNotFound)
}

func TestBundleImportNeedsProjectWriter(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	b := env.exportBundle(`{"items":[{"type":"rule","id":"rule-style"}]}`)
	body := importBody(t, b, domain.BundleImportTarget{ProjectID: "proj-b"}, nil, nil)
	for _, login := range []string{"viewer", "outsider"} {
		for _, path := range []string{"/api/bundles/import/preview", "/api/bundles/import"} {
			w := env.post(login, path, body)
			if w.Code != http.StatusForbidden || decodeBundleError(t, w).Code != domain.BundleErrForbidden {
				t.Fatalf("%s %s: %d %s", login, path, w.Code, w.Body.String())
			}
		}
	}
	if _, ok := env.s.Rule("rule-style"); !ok {
		t.Fatal("fixture")
	}
	// Personal MCP scope: only MCP servers, no project needed.
	mcp := env.exportBundle(`{"items":[{"type":"mcp","id":"mcp-custom-tracker-project-proj-confidential"}]}`)
	w := env.post("outsider", "/api/bundles/import", importBody(t, mcp, domain.BundleImportTarget{MCPScope: "personal"}, nil, map[string]string{}))
	if w.Code != http.StatusOK {
		t.Fatalf("personal mcp import: %d %s", w.Code, w.Body.String())
	}
	outsider, _ := env.s.UserByLoginName("outsider")
	server, ok := env.s.MCPServer(domain.MCPInstallID("custom-tracker", "personal", bundleUserKey(outsider.ID)))
	if !ok || server.OwnerUserID != outsider.ID || server.Scope != "personal" || len(server.Headers) != 0 {
		t.Fatalf("personal server = %+v", server)
	}
}

func TestBundleImportPreviewWritesNothingAndCommitNeedsDecisions(t *testing.T) {
	env := newBundleTestEnv(t)
	b := env.exportBundle(`{"items":[{"type":"workflow","id":"wf-main"}]}`)
	target := domain.BundleImportTarget{ProjectID: "proj-confidential", SandboxProfileID: repo.GenericDockerSandboxID}
	body := importBody(t, b, target, nil, nil)
	before := catalogRowCounts(t, env.s)
	w := env.post("owner", "/api/bundles/import/preview", body)
	if w.Code != http.StatusOK {
		t.Fatalf("preview: %d %s", w.Code, w.Body.String())
	}
	plan := decodePlan(t, w)
	if plan.OK {
		t.Fatal("re-importing into the source project must conflict")
	}
	statuses := map[string]string{}
	for _, item := range plan.Items {
		statuses[item.Type+"/"+item.ID] = item.Status
	}
	for _, key := range []string{"workflow/wf-main", "workflow/wf-child", "agent/agent-dev", "rule/rule-style", "skill/skill-tool", "mcp/tracker"} {
		if statuses[key] != domain.BundleImportConflict {
			t.Errorf("%s = %s, want conflict", key, statuses[key])
		}
	}
	if len(plan.Secrets) != 2 || plan.Secrets[0].Provided {
		t.Fatalf("secrets = %+v", plan.Secrets)
	}
	w = env.post("owner", "/api/bundles/import", body)
	if w.Code != http.StatusConflict {
		t.Fatalf("commit with conflicts: %d %s", w.Code, w.Body.String())
	}
	var blocked bundleImportBlocked
	if err := json.Unmarshal(w.Body.Bytes(), &blocked); err != nil || blocked.Code != domain.BundleErrImportBlocked || len(blocked.Plan.Items) != 6 {
		t.Fatalf("blocked = %+v %v", blocked, err)
	}
	after := catalogRowCounts(t, env.s)
	for table, n := range before {
		if after[table] != n {
			t.Errorf("%s rows %d -> %d after preview and blocked commit", table, n, after[table])
		}
	}
}

func TestBundleImportOverwriteCreatesRevisions(t *testing.T) {
	env := newBundleTestEnv(t)
	b := env.exportBundle(`{"items":[{"type":"workflow","id":"wf-child"}]}`)
	for i := range b.Assets.Agents {
		b.Assets.Agents[i].Prompt = "Imported prompt."
	}
	for i := range b.Assets.Workflows {
		b.Assets.Workflows[i].Description = "imported"
	}
	b = resealBundle(t, b)
	decisions := map[string]domain.BundleImportDecision{}
	for _, item := range b.Manifest.Assets {
		decisions[item.Type+"/"+item.ID] = domain.BundleImportDecision{Action: domain.BundleActionOverwrite}
	}
	revCount := func(path string) int {
		r := httptest.NewRequest("GET", "http://localhost"+path, nil)
		r.AddCookie(env.cookies["owner"])
		w := httptest.NewRecorder()
		env.h.ServeHTTP(w, r)
		var revs []domain.DefinitionRevision
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &revs) != nil {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		return len(revs)
	}
	agentRevs, wfRevs := revCount("/api/agents/agent-dev/revisions"), revCount("/api/workflows/wf-child/revisions")
	target := domain.BundleImportTarget{ProjectID: "proj-confidential", SandboxProfileID: repo.TestNativeSandboxID}
	w := env.post("owner", "/api/bundles/import", importBody(t, b, target, decisions, map[string]string{"tracker.headers.Authorization": "Bearer replaced"}))
	if w.Code != http.StatusOK {
		t.Fatalf("commit: %d %s", w.Code, w.Body.String())
	}
	var result domain.BundleImportResult
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || len(result.Overwritten) != 5 || len(result.Created) != 0 {
		t.Fatalf("result = %+v %v", result, err)
	}
	if got := revCount("/api/agents/agent-dev/revisions"); got != agentRevs+1 {
		t.Fatalf("agent revisions %d -> %d", agentRevs, got)
	}
	if got := revCount("/api/workflows/wf-child/revisions"); got != wfRevs+1 {
		t.Fatalf("workflow revisions %d -> %d", wfRevs, got)
	}
	server, _ := env.s.MCPServer("mcp-custom-tracker-project-proj-confidential")
	if server.Headers["Authorization"] != "Bearer replaced" {
		t.Fatalf("headers = %v", server.Headers)
	}
	if _, ok := server.Environment["API_KEY"]; ok {
		t.Fatal("a secret that was not provided must be dropped")
	}
	foundReq := false
	for _, req := range result.Requirements {
		foundReq = foundReq || (req.Kind == domain.BundleRequirementSecret && strings.Contains(req.Detail, "environment.API_KEY"))
	}
	if !foundReq {
		t.Fatalf("requirements = %+v", result.Requirements)
	}
	for _, kind := range []string{"rule", "skill", "mcp"} {
		var n int64
		env.s.DB.Table("definition_revisions").Where("kind = ?", kind).Count(&n)
		if n != 1 {
			t.Errorf("%s revisions = %d", kind, n)
		}
	}
	var raw int64
	env.s.DB.Table("mcp_servers").Where("payload LIKE ?", "%bundle-secret:%").Count(&raw)
	if raw != 0 {
		t.Fatal("a bundle-secret placeholder was stored")
	}
}

func TestBundleImportForbiddenOverwriteAndSkip(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	b := env.exportBundle(`{"items":[{"type":"workflow","id":"wf-child"}]}`)
	// owner writes proj-b, but the agent lives in proj-confidential.
	decisions := map[string]domain.BundleImportDecision{"agent/agent-dev": {Action: domain.BundleActionOverwrite}}
	target := domain.BundleImportTarget{ProjectID: "proj-b", AutoSelectSandbox: true}
	plan := decodePlan(t, env.post("owner", "/api/bundles/import/preview", importBody(t, b, target, decisions, nil)))
	for _, item := range plan.Items {
		if item.ID == "agent-dev" && item.Status != domain.BundleImportForbidden {
			t.Fatalf("agent = %+v", item)
		}
	}
	// Skip everything that already exists, rename the LOOP. The existing
	// assets are private to proj-confidential, so proj-b cannot reuse them.
	decisions = map[string]domain.BundleImportDecision{
		"agent/agent-dev":   {Action: domain.BundleActionSkip},
		"workflow/wf-child": {Action: domain.BundleActionRename, NewID: "wf-child-b"},
		"rule/rule-style":   {Action: domain.BundleActionSkip},
		"skill/skill-tool":  {Action: domain.BundleActionSkip},
	}
	w := env.post("admin", "/api/bundles/import", importBody(t, b, target, decisions, nil))
	if w.Code != http.StatusConflict {
		t.Fatalf("skip of private assets: %d %s", w.Code, w.Body.String())
	}
	for _, item := range decodeBlockedPlan(t, w).Items {
		if item.Status == domain.BundleImportSkip {
			t.Fatalf("a private asset of another project was skipped onto: %+v", item)
		}
	}
	if _, ok := env.s.Workflow("wf-child-b"); ok {
		t.Fatal("a blocked import wrote the LOOP")
	}
	// Once shared, the existing assets resolve in proj-b: the new LOOP points
	// at the existing role.
	if err := env.s.ShareAgent("agent-dev"); err != nil {
		t.Fatal(err)
	}
	w = env.post("admin", "/api/bundles/import", importBody(t, b, target, decisions, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("commit: %d %s", w.Code, w.Body.String())
	}
	var result domain.BundleImportResult
	_ = json.Unmarshal(w.Body.Bytes(), &result)
	if len(result.Skipped) != 3 || len(result.Created) != 2 {
		t.Fatalf("result = %+v", result)
	}
	wf, ok := env.s.Workflow("wf-child-b")
	if !ok || wf.ProjectID != "proj-b" || !wf.AutoSelectSandbox || wf.Nodes[0].AgentID != "agent-dev" {
		t.Fatalf("workflow = %+v", wf)
	}
}

func resealBundle(t *testing.T, b domain.Bundle) domain.Bundle {
	t.Helper()
	index := map[string]any{}
	for _, v := range b.Assets.Agents {
		index["agent/"+v.ID] = v
	}
	for _, v := range b.Assets.Workflows {
		index["workflow/"+v.ID] = v
	}
	for _, v := range b.Assets.Rules {
		index["rule/"+v.ID] = v
	}
	for _, v := range b.Assets.Skills {
		index["skill/"+v.ID] = v
	}
	for _, v := range b.Assets.MCPServers {
		index["mcp/"+v.ID] = v
	}
	for i, ref := range b.Manifest.Assets {
		sum, err := domain.BundleAssetSHA256(index[ref.Type+"/"+ref.ID])
		if err != nil {
			t.Fatal(err)
		}
		b.Manifest.Assets[i].SHA256 = sum
	}
	sum, err := domain.BundleChecksum(b)
	if err != nil {
		t.Fatal(err)
	}
	b.Checksum = sum
	return b
}

func TestRespondBundleImportErrorHidesStorageErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &bundleHandlers{}
	for err, want := range map[error]int{
		&domain.BundleError{Code: domain.BundleErrImportInvalid}: http.StatusUnprocessableEntity,
		&domain.BundleError{Code: domain.BundleErrConflict}:      http.StatusConflict,
		json.Unmarshal([]byte("{"), &struct{}{}):                 http.StatusInternalServerError,
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "/api/bundles/import", nil)
		h.respondBundleImportError(c, err)
		if w.Code != want {
			t.Errorf("%v: %d, want %d", err, w.Code, want)
		}
		if want == http.StatusInternalServerError && decodeBundleError(t, w).Code != domain.BundleErrImportFailed {
			t.Errorf("code = %s", w.Body.String())
		}
	}
}

func TestBundleImportPreviewReportsUnusableSandbox(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	b := env.exportBundle(`{"items":[{"type":"workflow","id":"wf-child"}]}`)
	for _, tc := range []struct {
		target domain.BundleImportTarget
		reason string
	}{
		{domain.BundleImportTarget{ProjectID: "proj-b"}, "autoSelectSandbox"},
		{domain.BundleImportTarget{ProjectID: "proj-b", SandboxProfileID: "no-such-sandbox"}, "no-such-sandbox"},
	} {
		rename := map[string]domain.BundleImportDecision{"workflow/wf-child": {Action: domain.BundleActionRename, NewID: "wf-child-b"}}
		w := env.post("owner", "/api/bundles/import/preview", importBody(t, b, tc.target, rename, nil))
		plan := decodePlan(t, w)
		var wf domain.BundleImportItem
		for _, item := range plan.Items {
			if item.Type == domain.BundleAssetWorkflow {
				wf = item
			}
		}
		if plan.OK || wf.Status != domain.BundleImportMissing || !strings.Contains(strings.Join(wf.Reasons, ";"), tc.reason) {
			t.Fatalf("%+v: plan ok=%v workflow=%+v", tc.target, plan.OK, wf)
		}
	}
}

func decodeBlockedPlan(t *testing.T, w *httptest.ResponseRecorder) domain.BundleImportPlan {
	t.Helper()
	var body struct {
		Plan domain.BundleImportPlan `json:"plan"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode blocked plan: %v %s", err, w.Body.String())
	}
	return body.Plan
}

func TestBundleImportOverwriteKeepsUnshareGuards(t *testing.T) {
	env := newBundleTestEnv(t)
	rule, _ := env.s.Rule("rule-style")
	rule.Shared = true
	if err := env.s.PutRule(rule); err != nil {
		t.Fatal(err)
	}
	agent, _ := env.s.Agent("agent-dev")
	agent.Shared = true
	if err := env.s.PutAgentWithSharing(agent); err != nil {
		t.Fatal(err)
	}
	b := env.exportBundle(`{"items":[{"type":"rule","id":"rule-style"}]}`)
	decisions := map[string]domain.BundleImportDecision{"rule/rule-style": {Action: domain.BundleActionOverwrite}}
	target := domain.BundleImportTarget{ProjectID: "proj-confidential"}
	before := catalogRowCounts(t, env.s)
	w := env.post("owner", "/api/bundles/import", importBody(t, b, target, decisions, nil))
	if w.Code != http.StatusConflict {
		t.Fatalf("unsharing a rule used by a shared role: %d %s", w.Code, w.Body.String())
	}
	plan := decodeBlockedPlan(t, w)
	if len(plan.Items) != 1 || plan.Items[0].Status != domain.BundleImportForbidden || !strings.Contains(strings.Join(plan.Items[0].Reasons, " "), "shared role") {
		t.Fatalf("plan = %+v", plan.Items)
	}
	if after := catalogRowCounts(t, env.s); after["definition_revisions"] != before["definition_revisions"] {
		t.Fatalf("rows changed: %v -> %v", before, after)
	}
	if stored, _ := env.s.Rule("rule-style"); !stored.Shared {
		t.Fatal("the rule must stay shared")
	}
	// Importing as shared keeps it shared and is allowed.
	target.Shared = true
	if w := env.post("owner", "/api/bundles/import", importBody(t, b, target, decisions, nil)); w.Code != http.StatusOK {
		t.Fatalf("shared overwrite: %d %s", w.Code, w.Body.String())
	}
}

func TestBundleImportValidatesRolesLikeASave(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	b := env.exportBundle(`{"items":[{"type":"agent","id":"agent-dev"}]}`)
	b.Assets.Agents[0].ExecutorID, b.Assets.Agents[0].Model, b.Assets.Agents[0].Effort = "codex", "gpt-5", "not-a-level"
	b = resealBundle(t, b)
	target := domain.BundleImportTarget{ProjectID: "proj-b"}
	// The IDs are taken by private assets of another project: import copies.
	decisions := map[string]domain.BundleImportDecision{
		"agent/agent-dev":  {Action: domain.BundleActionRename, NewID: "agent-dev-b"},
		"rule/rule-style":  {Action: domain.BundleActionRename, NewID: "rule-style-b"},
		"skill/skill-tool": {Action: domain.BundleActionRename, NewID: "skill-tool-b"},
	}
	before := catalogRowCounts(t, env.s)
	w := env.post("owner", "/api/bundles/import", importBody(t, b, target, decisions, nil))
	if w.Code != http.StatusConflict {
		t.Fatalf("invalid role: %d %s", w.Code, w.Body.String())
	}
	for _, item := range decodeBlockedPlan(t, w).Items {
		if item.Type == domain.BundleAssetAgent && item.Status != domain.BundleImportInvalid {
			t.Fatalf("agent = %+v", item)
		}
	}
	if after := catalogRowCounts(t, env.s); after["agents"] != before["agents"] || after["rules"] != before["rules"] {
		t.Fatalf("rows changed: %v -> %v", before, after)
	}

	b.Assets.Agents[0].ExecutorID, b.Assets.Agents[0].Model, b.Assets.Agents[0].Effort = "mock", "", ""
	b.Assets.Agents[0].Verification = []domain.VerificationGate{{ID: "g1", Name: "Tests", Mode: "command", Commands: []string{"go test"}}}
	b = resealBundle(t, b)
	w = env.post("owner", "/api/bundles/import", importBody(t, b, target, decisions, nil))
	if w.Code != http.StatusConflict {
		t.Fatalf("invalid verification gate: %d %s", w.Code, w.Body.String())
	}
	if _, ok := env.s.Agent("agent-dev-b"); ok {
		t.Fatal("an invalid role must not be written")
	}
	// A valid role imports.
	b.Assets.Agents[0].Verification[0].ExecutionScope = domain.ExecutionScopeRun
	b = resealBundle(t, b)
	if w := env.post("owner", "/api/bundles/import", importBody(t, b, target, decisions, nil)); w.Code != http.StatusOK {
		t.Fatalf("valid role: %d %s", w.Code, w.Body.String())
	}
	if stored, ok := env.s.Agent("agent-dev-b"); !ok || stored.ProjectID != "proj-b" || stored.ExecutionRunnerID != "" {
		t.Fatalf("stored = %+v", stored)
	}
}

func bundlePlanItem(t *testing.T, plan domain.BundleImportPlan, typ, id string) domain.BundleImportItem {
	t.Helper()
	for _, item := range plan.Items {
		if item.Type == typ && item.ID == id {
			return item
		}
	}
	t.Fatalf("no plan item %s/%s in %+v", typ, id, plan.Items)
	return domain.BundleImportItem{}
}

// The preview runs the checks of a LOOP save and a rule save, so a commit
// never fails on them after an ok preview: routing, sandbox sharing and the
// LOOP bindings of global rules.
func TestBundleImportPreviewRunsSaveChecks(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	rename := map[string]domain.BundleImportDecision{"workflow/wf-child": {Action: domain.BundleActionRename, NewID: "wf-child-b"}}
	target := domain.BundleImportTarget{ProjectID: "proj-b", AutoSelectSandbox: true}

	// Routing: an invalid join rule fails the LOOP save routing validator.
	b := env.exportBundle(`{"items":[{"type":"workflow","id":"wf-child"}]}`)
	b.Assets.Workflows[0].Nodes[0].JoinRule = "bogus"
	b = resealBundle(t, b)
	before := catalogRowCounts(t, env.s)
	plan := decodePlan(t, env.post("owner", "/api/bundles/import/preview", importBody(t, b, target, rename, nil)))
	if wf := bundlePlanItem(t, plan, domain.BundleAssetWorkflow, "wf-child"); plan.OK || wf.Status != domain.BundleImportInvalid || !strings.Contains(strings.Join(wf.Reasons, ";"), "joinRule") {
		t.Fatalf("routing: ok=%v %+v", plan.OK, wf)
	}
	w := env.post("owner", "/api/bundles/import", importBody(t, b, target, rename, nil))
	if w.Code != http.StatusConflict {
		t.Fatalf("routing commit: %d %s", w.Code, w.Body.String())
	}
	if after := catalogRowCounts(t, env.s); !mapsEqual(before, after) {
		t.Fatalf("rows changed: %v -> %v", before, after)
	}

	// Sharing: a shared LOOP cannot use a private sandbox.
	if err := env.s.PutSandbox(domain.SandboxProfile{ID: "sb-b-private", Name: "B private", ProjectID: "proj-b", Driver: "native"}); err != nil {
		t.Fatal(err)
	}
	b = env.exportBundle(`{"items":[{"type":"workflow","id":"wf-child"}]}`)
	shared := domain.BundleImportTarget{ProjectID: "proj-b", Shared: true, SandboxProfileID: "sb-b-private"}
	all := map[string]domain.BundleImportDecision{
		"workflow/wf-child": {Action: domain.BundleActionRename, NewID: "wf-child-b"},
		"agent/agent-dev":   {Action: domain.BundleActionRename, NewID: "agent-dev-b"},
		"rule/rule-style":   {Action: domain.BundleActionRename, NewID: "rule-style-b"},
		"skill/skill-tool":  {Action: domain.BundleActionRename, NewID: "skill-tool-b"},
	}
	plan = decodePlan(t, env.post("owner", "/api/bundles/import/preview", importBody(t, b, shared, all, nil)))
	if wf := bundlePlanItem(t, plan, domain.BundleAssetWorkflow, "wf-child"); plan.OK || wf.Status != domain.BundleImportInvalid || !strings.Contains(strings.Join(wf.Reasons, ";"), "shared sandboxes") {
		t.Fatalf("sharing: ok=%v %+v", plan.OK, wf)
	}
	shared.SandboxProfileID, shared.AutoSelectSandbox = "", true
	if plan = decodePlan(t, env.post("owner", "/api/bundles/import/preview", importBody(t, b, shared, all, nil))); !plan.OK {
		t.Fatalf("shared LOOP with an automatic sandbox: %+v", plan.Items)
	}

	// Global rule: a binding to another project's private LOOP (only in a
	// hand-edited bundle; export keeps bindings inside the bundle) is refused.
	b = env.exportBundle(`{"items":[{"type":"rule","id":"rule-style"}]}`)
	b.Assets.Rules[0].Global = true
	b.Assets.Rules[0].WorkflowIDs = []string{"wf-main"}
	b = resealBundle(t, b)
	ruleRename := map[string]domain.BundleImportDecision{"rule/rule-style": {Action: domain.BundleActionRename, NewID: "rule-style-b"}}
	plan = decodePlan(t, env.post("owner", "/api/bundles/import/preview", importBody(t, b, target, ruleRename, nil)))
	if rule := bundlePlanItem(t, plan, domain.BundleAssetRule, "rule-style"); plan.OK || (rule.Status != domain.BundleImportInvalid && rule.Status != domain.BundleImportMissing) || !strings.Contains(strings.Join(rule.Reasons, ";"), "wf-main") {
		t.Fatalf("global rule: ok=%v %+v", plan.OK, rule)
	}
	// A non-global rule drops the bindings instead.
	b.Assets.Rules[0].Global = false
	b = resealBundle(t, b)
	if w := env.post("owner", "/api/bundles/import", importBody(t, b, target, ruleRename, nil)); w.Code != http.StatusOK {
		t.Fatalf("non-global rule: %d %s", w.Code, w.Body.String())
	}
	if rule, _ := env.s.Rule("rule-style-b"); len(rule.WorkflowIDs) != 0 {
		t.Fatalf("rule bindings = %v", rule.WorkflowIDs)
	}
}

func mapsEqual(a, b map[string]int64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// An MCP definition that fails the MCP save validation is an invalid item in
// the preview and a 4xx on commit, never a server error (AC5).
func TestBundleImportRejectsInvalidMCPDefinition(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	target := domain.BundleImportTarget{ProjectID: "proj-b"}
	b := env.exportBundle(`{"items":[{"type":"mcp","id":"mcp-custom-tracker-project-proj-confidential"}]}`)
	b.Assets.MCPServers[0].URL = "ftp://tracker.example/mcp"
	b = resealBundle(t, b)
	before := catalogRowCounts(t, env.s)
	plan := decodePlan(t, env.post("owner", "/api/bundles/import/preview", importBody(t, b, target, nil, nil)))
	if mcp := bundlePlanItem(t, plan, domain.BundleAssetMCP, "tracker"); plan.OK || mcp.Status != domain.BundleImportInvalid || !strings.Contains(strings.Join(mcp.Reasons, ";"), "valid url") {
		t.Fatalf("preview: ok=%v %+v", plan.OK, mcp)
	}
	w := env.post("owner", "/api/bundles/import", importBody(t, b, target, nil, nil))
	if w.Code != http.StatusConflict {
		t.Fatalf("commit: %d %s", w.Code, w.Body.String())
	}
	if blocked := decodeBlockedPlan(t, w); blocked.OK {
		t.Fatalf("blocked plan = %+v", blocked.Items)
	}
	if after := catalogRowCounts(t, env.s); !mapsEqual(before, after) {
		t.Fatalf("rows changed: %v -> %v", before, after)
	}
}
