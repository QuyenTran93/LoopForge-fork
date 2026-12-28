package httpapi

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

type bundleTestEnv struct {
	t       *testing.T
	s       *repo.Store
	e       *engine.Engine
	h       http.Handler
	cookies map[string]*http.Cookie
}

func newBundleTestEnv(t *testing.T) *bundleTestEnv {
	t.Helper()
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SCHEDULER_ENABLED", "false")
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	e := engine.New(s, runtime.NewManager(t.TempDir()))
	env := &bundleTestEnv{t: t, s: s, e: e, h: New(s, e, nil, "", ""), cookies: map[string]*http.Cookie{}}
	for _, login := range []string{"admin", "owner", "viewer", "outsider"} {
		r := httptest.NewRequest("POST", "http://localhost/api/auth/register", bytes.NewBufferString(`{"login":"`+login+`","password":"secret1"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://localhost")
		r.RemoteAddr = "192.0.2.10:1234"
		w := httptest.NewRecorder()
		env.h.ServeHTTP(w, r)
		if w.Code != 200 || len(w.Result().Cookies()) != 1 {
			t.Fatalf("register %s: %d %s", login, w.Code, w.Body.String())
		}
		env.cookies[login] = w.Result().Cookies()[0]
	}
	owner, _ := s.UserByLoginName("owner")
	viewer, _ := s.UserByLoginName("viewer")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.PutProject(domain.Project{ID: "proj-confidential", Name: "Confidential", OwnerID: owner.ID, Members: []domain.ProjectMember{{UserID: viewer.ID, Role: "viewer"}}}))
	must(s.PutProject(domain.Project{ID: "open", Name: "Open"}))
	must(s.PutRule(domain.RuleDefinition{ID: "rule-style", Name: "Style", ProjectID: "proj-confidential", Content: "Keep functions small."}))
	must(s.PutSkill(domain.SkillDefinition{ID: "skill-tool", Name: "Tool", ProjectID: "proj-confidential", Content: "Use the tool."}))
	must(s.PutSkillFiles("skill-tool", []repo.SkillFileInput{{Path: "bin/tool", Content: []byte{0, 1, 2, 250, 251}, Mode: 0o755}}))
	must(s.PutMCPServer(domain.MCPServerDefinition{
		ID: "mcp-custom-tracker-project-proj-confidential", Key: "tracker", Name: "Tracker", Scope: "project", ProjectID: "proj-confidential",
		Transport: "http", URL: "https://tracker.example/mcp",
		Headers:     map[string]string{"Authorization": "Bearer " + "abc123LITERALHEADERSECRET"},
		Environment: map[string]string{"API_KEY": "sk-" + "LITERALENVSECRET0000000000"},
	}))
	must(s.PutAgent(domain.AgentDefinition{ID: "agent-dev", Name: "Dev", ProjectID: "proj-confidential", Prompt: "Implement the change.", ExecutorID: "mock", ExecutionRunnerID: "runner-private-1",
		Rules: []string{"rule-style"}, Skills: []string{"skill-tool"}, MCPServers: []string{"tracker"}}))
	must(s.PutWorkflow(domain.WorkflowDefinition{ID: "wf-child", Name: "Child LOOP", ProjectID: "proj-confidential", Version: 1, Nodes: []domain.WorkflowNode{
		{ID: "dev", Name: "Dev", Type: "agent", AgentID: "agent-dev", MaxAttempts: 1},
	}}))
	must(s.PutWorkflow(domain.WorkflowDefinition{ID: "wf-main", Name: "Main LOOP", ProjectID: "proj-confidential", Version: 1,
		SandboxProfileID: repo.GenericDockerSandboxID, ProjectCredentialIDs: []string{"cred-xyz-123"},
		Nodes: []domain.WorkflowNode{
			{ID: "dev", Name: "Dev", Type: "agent", AgentID: "agent-dev", MaxAttempts: 1, ExecutionRunnerID: "runner-private-1"},
			{ID: "sub", Name: "Sub", Type: "sop", SOPWorkflowID: "wf-child", MaxAttempts: 1},
			{ID: "ok", Name: "Approve", Type: "approval", TaskPrompt: "Check it", MaxAttempts: 1, Approvers: &domain.NodeApprovers{UserIDs: []int64{owner.ID}}},
		},
		Edges: []domain.WorkflowEdge{{ID: "e1", Source: "dev", Target: "sub", When: "success"}, {ID: "e2", Source: "sub", Target: "ok", When: "success"}},
	}))
	// Notification bots are validated on save; bind one straight in the payload.
	main, _ := s.Workflow("wf-main")
	main.Notifications = []domain.NotificationBinding{{BotID: "bot-private", Events: []string{"failed"}}}
	payload, _ := json.Marshal(main)
	must(s.DB.Table("workflows").Where("id = ?", "wf-main").Update("payload", payload).Error)
	// A LOOP in an open project whose role lives in the confidential project.
	must(s.PutWorkflow(domain.WorkflowDefinition{ID: "wf-open", Name: "Open LOOP", ProjectID: "open", Version: 1, Nodes: []domain.WorkflowNode{
		{ID: "dev", Name: "Dev", Type: "agent", AgentID: "agent-dev", MaxAttempts: 1},
	}}))
	return env
}

func (e *bundleTestEnv) export(login, body string, query ...string) *httptest.ResponseRecorder {
	path := "/api/bundles/export"
	if len(query) > 0 {
		path += "?" + query[0]
	}
	r := httptest.NewRequest("POST", "http://localhost"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://localhost")
	if c := e.cookies[login]; c != nil {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

func decodeBundleError(t *testing.T, w *httptest.ResponseRecorder) domain.BundleError {
	t.Helper()
	var be domain.BundleError
	if err := json.Unmarshal(w.Body.Bytes(), &be); err != nil {
		t.Fatalf("decode error body: %v %s", err, w.Body.String())
	}
	return be
}

// A viewer (read-only member) exports a LOOP with its dependencies; the
// asset write middleware must not block the POST, and the bundle must not
// carry secrets or project/user identifiers.
func TestBundleExportViewerGetsSanitizedClosure(t *testing.T) {
	env := newBundleTestEnv(t)
	w := env.export("viewer", `{"items":[{"type":"workflow","id":"wf-main"}]}`, "download=1")
	if w.Code != http.StatusOK {
		t.Fatalf("export: %d %s", w.Code, w.Body.String())
	}
	if cd := w.Header().Get("Content-Disposition"); !strings.Contains(cd, "Main-LOOP.loopforge-bundle.json") {
		t.Fatalf("content-disposition = %q", cd)
	}
	raw := w.Body.String()
	for _, leaked := range []string{
		"abc123LITERALHEADERSECRET", "sk-LITERALENVSECRET", "proj-confidential", "cred-xyz-123", "runner-private-1", "bot-private",
		`"userIds":`, `"ownerUserId":`, `"projectId":`, `"projectCredentialIds":`, `"executionRunnerId":`, `"notifications":`, `"knowledgeRefs":`, `"shared":`,
	} {
		if strings.Contains(raw, leaked) {
			t.Errorf("bundle contains %q", leaked)
		}
	}
	var b domain.Bundle
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	if err := domain.VerifyBundle(b); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if b.FormatVersion != 1 || b.Kind != "loopforge.bundle" {
		t.Fatalf("envelope = %d %s", b.FormatVersion, b.Kind)
	}
	assets := map[string]domain.BundleAssetRef{}
	for _, a := range b.Manifest.Assets {
		assets[a.Type+"/"+a.ID] = a
	}
	for _, want := range []string{"workflow/wf-main", "workflow/wf-child", "agent/agent-dev", "rule/rule-style", "skill/skill-tool", "mcp/tracker"} {
		if _, ok := assets[want]; !ok {
			t.Errorf("missing asset %s in %v", want, assets)
		}
	}
	if !assets["workflow/wf-main"].Root || assets["workflow/wf-child"].Root {
		t.Fatal("root flags wrong")
	}
	if got, _ := base64.StdEncoding.DecodeString(b.Files["skill/skill-tool/bin/tool"]); !bytes.Equal(got, []byte{0, 1, 2, 250, 251}) {
		t.Fatalf("skill file = %v", got)
	}
	if len(b.Manifest.Secrets) != 2 || b.Assets.MCPServers[0].Headers["Authorization"] != "${bundle-secret:tracker.headers.Authorization}" {
		t.Fatalf("secrets = %+v mcp = %+v", b.Manifest.Secrets, b.Assets.MCPServers)
	}
	kinds := map[string]bool{}
	for _, r := range b.Manifest.Requirements {
		kinds[r.Kind] = true
	}
	for _, k := range []string{"sandbox", "executor", "projectCredential", "approvers", "notifications"} {
		if !kinds[k] {
			t.Errorf("missing requirement %s: %+v", k, b.Manifest.Requirements)
		}
	}
}

func TestBundleExportWithoutDependenciesMarksExternalRefs(t *testing.T) {
	env := newBundleTestEnv(t)
	w := env.export("owner", `{"items":[{"type":"workflow","id":"wf-main"}],"includeDependencies":false}`)
	if w.Code != http.StatusOK {
		t.Fatalf("export: %d %s", w.Code, w.Body.String())
	}
	var b domain.Bundle
	_ = json.Unmarshal(w.Body.Bytes(), &b)
	if len(b.Manifest.Assets) != 1 || len(b.Assets.Agents) != 0 || len(b.Assets.Workflows) != 1 {
		t.Fatalf("assets = %+v", b.Manifest.Assets)
	}
	deps := b.Manifest.Assets[0].DependsOn
	if len(deps) != 2 || !deps[0].External || !deps[1].External {
		t.Fatalf("deps = %+v", deps)
	}
}

func TestBundleExportErrors(t *testing.T) {
	env := newBundleTestEnv(t)
	w := env.export("outsider", `{"items":[{"type":"workflow","id":"wf-main"}]}`)
	if w.Code != http.StatusForbidden || decodeBundleError(t, w).Code != domain.BundleErrForbidden {
		t.Fatalf("outsider: %d %s", w.Code, w.Body.String())
	}
	// The open LOOP is readable but its role is not: the dependency is named.
	w = env.export("outsider", `{"items":[{"type":"workflow","id":"wf-open"}]}`)
	be := decodeBundleError(t, w)
	if w.Code != http.StatusForbidden || len(be.Items) == 0 || be.Items[0] != (domain.BundleItemRef{Type: "agent", ID: "agent-dev"}) {
		t.Fatalf("dependency forbidden: %d %s", w.Code, w.Body.String())
	}
	// Without dependencies the same LOOP exports.
	if w = env.export("outsider", `{"items":[{"type":"workflow","id":"wf-open"}],"includeDependencies":false}`); w.Code != http.StatusOK {
		t.Fatalf("open without deps: %d %s", w.Code, w.Body.String())
	}
	w = env.export("owner", `{"items":[{"type":"agent","id":"does-not-exist"}]}`)
	if w.Code != http.StatusNotFound || decodeBundleError(t, w).Code != domain.BundleErrItemNotFound {
		t.Fatalf("missing: %d %s", w.Code, w.Body.String())
	}
	for _, body := range []string{`{"items":[]}`, `{"items":[{"type":"schedule","id":"x"}]}`, `{"items":[{"type":"agent","id":" "}]}`} {
		if w = env.export("owner", body); w.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
	if w = env.export("", `{"items":[{"type":"workflow","id":"wf-main"}]}`); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d", w.Code)
	}
	// Every error path carries a BundleError code.
	w = env.export("owner", `{"items":`)
	if w.Code != http.StatusBadRequest || decodeBundleError(t, w).Code != domain.BundleErrInvalidRequest {
		t.Fatalf("malformed body: %d %s", w.Code, w.Body.String())
	}
	w = env.export("outsider", `{"items":[{"type":"workflow","id":"wf-open"}],"projectId":"proj-confidential"}`)
	if w.Code != http.StatusNotFound || decodeBundleError(t, w).Code != domain.BundleErrItemNotFound {
		t.Fatalf("unreadable project: %d %s", w.Code, w.Body.String())
	}
}

// The size limit applies before any file content is read and comes from the
// stored file rows: a skill whose payload fileRefs under-report the size
// (fileRefs are client-writable) is still refused with 413.
func TestBundleExportRefusesOversizedFilesBeforeLoading(t *testing.T) {
	env := newBundleTestEnv(t)
	skill, _ := env.s.Skill("skill-tool")
	skill.FileRefs = []domain.SkillFileRef{{Path: "bin/tool", Size: 1, Mode: 0o755}}
	payload, _ := json.Marshal(skill)
	if err := env.s.DB.Table("skills").Where("id = ?", "skill-tool").Update("payload", payload).Error; err != nil {
		t.Fatal(err)
	}
	// Stand in for a large stored file without allocating 64 MiB: the size
	// column is what the server computed when the file was written.
	if err := env.s.DB.Table("skill_files").Where("skill_id = ?", "skill-tool").Update("size", int64(domain.BundleMaxBytes)).Error; err != nil {
		t.Fatal(err)
	}
	w := env.export("owner", `{"items":[{"type":"skill","id":"skill-tool"}]}`)
	if w.Code != http.StatusRequestEntityTooLarge || decodeBundleError(t, w).Code != domain.BundleErrTooLarge {
		t.Fatalf("oversized: %d %s", w.Code, w.Body.String())
	}
	// Clearing fileRefs does not hide the stored files either.
	skill.FileRefs = nil
	payload, _ = json.Marshal(skill)
	if err := env.s.DB.Table("skills").Where("id = ?", "skill-tool").Update("payload", payload).Error; err != nil {
		t.Fatal(err)
	}
	if w := env.export("owner", `{"items":[{"type":"skill","id":"skill-tool"}]}`); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized without fileRefs: %d %s", w.Code, w.Body.String())
	}
}

// Two MCP servers that share one logical key cannot both travel as mcp/<key>.
func TestBundleExportRejectsConflictingDefinitions(t *testing.T) {
	env := newBundleTestEnv(t)
	if err := env.s.PutMCPServer(domain.MCPServerDefinition{ID: "mcp-custom-tracker-project-open", Key: "tracker", Name: "Tracker open", Scope: "project", ProjectID: "open", Transport: "http", URL: "https://open.example/mcp"}); err != nil {
		t.Fatal(err)
	}
	if err := env.s.PutAgent(domain.AgentDefinition{ID: "agent-open", Name: "Open", ProjectID: "open", Prompt: "Work.", MCPServers: []string{"tracker"}}); err != nil {
		t.Fatal(err)
	}
	w := env.export("owner", `{"items":[{"type":"agent","id":"agent-dev"},{"type":"agent","id":"agent-open"}]}`)
	be := decodeBundleError(t, w)
	if w.Code != http.StatusConflict || be.Code != domain.BundleErrConflict || len(be.Items) != 1 || be.Items[0] != (domain.BundleItemRef{Type: "mcp", ID: "tracker"}) {
		t.Fatalf("conflict: %d %s", w.Code, w.Body.String())
	}
}

func TestBundleExportRejectsSecretInPrompt(t *testing.T) {
	env := newBundleTestEnv(t)
	agent, _ := env.s.Agent("agent-dev")
	agent.Prompt = "Push with ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789"
	if err := env.s.PutAgent(agent); err != nil {
		t.Fatal(err)
	}
	w := env.export("owner", `{"items":[{"type":"workflow","id":"wf-main"}]}`)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("export: %d %s", w.Code, w.Body.String())
	}
	be := decodeBundleError(t, w)
	if be.Code != domain.BundleErrSecretDetected || len(be.Findings) != 1 || be.Findings[0] != (domain.BundleSecretFinding{AssetType: "agent", AssetID: "agent-dev", Field: "prompt", Kind: "github-token"}) {
		t.Fatalf("findings = %+v", be)
	}
	if strings.Contains(w.Body.String(), "ghp_") {
		t.Fatal("error body echoes the secret")
	}
}

func TestBundleExportGenericTemplateAndMCPRoot(t *testing.T) {
	env := newBundleTestEnv(t)
	if err := repo.SeedTestGenericTemplates(env.s); err != nil {
		t.Fatal(err)
	}
	w := env.export("outsider", `{"items":[{"type":"workflow","id":"`+repo.GenericProductDeliveryWorkflowID+`"}]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("generic: %d %s", w.Code, w.Body.String())
	}
	var b domain.Bundle
	_ = json.Unmarshal(w.Body.Bytes(), &b)
	if len(b.Assets.Workflows) != 1 || b.Assets.Workflows[0].Generic || len(b.Assets.Agents) != 1 {
		t.Fatalf("generic bundle = %+v", b.Manifest.Assets)
	}
	w = env.export("viewer", `{"items":[{"type":"mcp","id":"mcp-custom-tracker-project-proj-confidential"}]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("mcp: %d %s", w.Code, w.Body.String())
	}
	if w = env.export("outsider", `{"items":[{"type":"mcp","id":"mcp-custom-tracker-project-proj-confidential"}]}`); w.Code != http.StatusForbidden {
		t.Fatalf("mcp outsider: %d %s", w.Code, w.Body.String())
	}
}

// bundles_export stays a public operation (MCP clients, OpenAPI) but is kept
// out of the assistant's always-allowed read tools: one call can return up
// to 64 MiB into the model context.
// The import tools carry the same 64 MiB bundle and follow the same rule.
func TestBundleExportIsNotAnAssistantReadTool(t *testing.T) {
	for _, tool := range []string{"bundles_export", "bundles_import_preview", "bundles_import"} {
		if slices.Contains(agentflowAssistantReadToolNames(), tool) {
			t.Fatalf("%s is offered as an assistant read tool", tool)
		}
		for _, exec := range []assistantExecMode{{}, {AutoWrite: true}} {
			if assistantPlatformToolAllowed(exec, tool) {
				t.Fatalf("assistant may call %s with %+v", tool, exec)
			}
			if slices.Contains(agentflowAssistantWriteToolNames(exec), tool) {
				t.Fatalf("%s in write tools with %+v", tool, exec)
			}
		}
	}
}

// MCP program files are only served to callers who can edit the server, so
// a read-only member cannot pull them through a bundle; a writer can.
func TestBundleExportMCPProgramFilesNeedEditAccess(t *testing.T) {
	env := newBundleTestEnv(t)
	program := []byte("#!/usr/bin/env node\nconsole.log('tracker')\n")
	if err := env.s.PutMCPFiles("mcp-custom-tracker-project-proj-confidential", []repo.SkillFileInput{{Path: "server.js", Content: program, Mode: 0o755}}); err != nil {
		t.Fatal(err)
	}
	tracker := domain.BundleItemRef{Type: "mcp", ID: "tracker"}
	for _, tc := range []struct {
		body     string
		selected bool
	}{
		{`{"items":[{"type":"workflow","id":"wf-main"}]}`, false},
		{`{"items":[{"type":"mcp","id":"mcp-custom-tracker-project-proj-confidential"}]}`, true},
		{`{"items":[{"type":"mcp","id":"mcp-custom-tracker-project-proj-confidential"}],"includeDependencies":false}`, true},
	} {
		body := tc.body
		w := env.export("viewer", body)
		be := decodeBundleError(t, w)
		if w.Code != http.StatusForbidden || be.Code != domain.BundleErrMCPFilesForbidden || len(be.Items) != 1 || be.Items[0] != tracker {
			t.Fatalf("viewer %s: %d %s", body, w.Code, w.Body.String())
		}
		// Advising "export without dependencies" only makes sense when the
		// denied MCP is a dependency, not the selected item itself.
		if gotSelected := len(be.SelectedItems) == 1 && be.SelectedItems[0] == tracker; gotSelected != tc.selected {
			t.Fatalf("viewer %s: selectedItems = %v, want selected=%v", body, be.SelectedItems, tc.selected)
		}
		if advises := strings.Contains(be.Message, "export without dependencies"); advises == tc.selected {
			t.Fatalf("viewer %s: message %q (selected=%v)", body, be.Message, tc.selected)
		}
		if strings.Contains(w.Body.String(), base64.StdEncoding.EncodeToString(program)) {
			t.Fatal("error body leaks the program file")
		}
	}
	// Without dependencies the MCP server is only referenced.
	if w := env.export("viewer", `{"items":[{"type":"workflow","id":"wf-main"}],"includeDependencies":false}`); w.Code != http.StatusOK {
		t.Fatalf("viewer without deps: %d %s", w.Code, w.Body.String())
	}
	for _, login := range []string{"owner", "admin"} {
		w := env.export(login, `{"items":[{"type":"workflow","id":"wf-main"}]}`)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", login, w.Code, w.Body.String())
		}
		var b domain.Bundle
		if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil {
			t.Fatal(err)
		}
		if got, _ := base64.StdEncoding.DecodeString(b.Files["mcp/tracker/server.js"]); !bytes.Equal(got, program) {
			t.Fatalf("%s: mcp file = %q", login, got)
		}
	}
}

// When the MCP program file lookup fails, the export fails closed instead of
// treating the server as having no files.
func TestBundleExportFailsClosedOnFileLookupError(t *testing.T) {
	env := newBundleTestEnv(t)
	if err := env.s.PutMCPFiles("mcp-custom-tracker-project-proj-confidential", []repo.SkillFileInput{{Path: "server.js", Content: []byte("program"), Mode: 0o755}}); err != nil {
		t.Fatal(err)
	}
	if err := env.s.DB.Migrator().RenameTable("mcp_files", "mcp_files_gone"); err != nil {
		t.Fatal(err)
	}
	for _, login := range []string{"viewer", "owner"} {
		w := env.export(login, `{"items":[{"type":"workflow","id":"wf-main"}]}`)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("%s: %d %s", login, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), `"formatVersion"`) {
			t.Fatalf("%s: got a bundle on a failing lookup", login)
		}
		assertBundleExportFailedBody(t, w)
	}
}

// A failed skill file read aborts the export with 500 instead of a bundle
// that silently lacks the files.
func TestBundleExportAbortsOnSkillFileReadError(t *testing.T) {
	env := newBundleTestEnv(t)
	if err := env.s.DB.Migrator().RenameTable("skill_files", "skill_files_gone"); err != nil {
		t.Fatal(err)
	}
	w := env.export("owner", `{"items":[{"type":"skill","id":"skill-tool"}]}`)
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), `"formatVersion"`) {
		t.Fatalf("skill read error: %d %s", w.Code, w.Body.String())
	}
	assertBundleExportFailedBody(t, w)
}

// A server-side failure returns a stable code and a generic message; the raw
// storage error (SQL, table names) stays in the server log.
func assertBundleExportFailedBody(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	var body domain.BundleError
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("500 body: %v %s", err, w.Body.String())
	}
	if body.Code != domain.BundleErrExportFailed || (!strings.Contains(body.Message, "server error") && !strings.Contains(body.Message, "服务器错误")) {
		t.Fatalf("500 body: %s", w.Body.String())
	}
	for _, leak := range []string{"_files", "SQL", "table", "no such"} {
		if strings.Contains(w.Body.String(), leak) {
			t.Fatalf("500 body leaks %q: %s", leak, w.Body.String())
		}
	}
}
