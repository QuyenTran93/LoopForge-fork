package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"

	"github.com/gin-gonic/gin"
)

// Review 893f45a1 F3: an import runs the runner-binding check of a LOOP save.
// Two skipped roles bound to different machines make the LOOP invalid, so it
// is not published unable to start.
func TestBundleImportChecksLoopRunnerBindings(t *testing.T) {
	env := newBundleTestEnv(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, role := range []domain.AgentDefinition{
		{ID: "role-m1", Name: "M1", ProjectID: "open", ExecutorID: "mock", Prompt: "one", ExecutionRunnerID: "runner-1"},
		{ID: "role-m2", Name: "M2", ProjectID: "open", ExecutorID: "mock", Prompt: "two", ExecutionRunnerID: "runner-2"},
	} {
		must(env.s.PutAgent(role))
	}
	must(env.s.PutWorkflow(domain.WorkflowDefinition{ID: "wf-bind", Name: "Bind", ProjectID: "open", Status: "published", SandboxProfileID: repo.GenericDockerSandboxID,
		Nodes: []domain.WorkflowNode{
			{ID: "one", Name: "One", Type: "agent", AgentID: "role-m1", MaxAttempts: 1},
			{ID: "two", Name: "Two", Type: "agent", AgentID: "role-m2", MaxAttempts: 1},
		}, Edges: []domain.WorkflowEdge{{ID: "e1", Source: "one", Target: "two", When: "success"}}}))
	b := env.exportBundle(`{"items":[{"type":"workflow","id":"wf-bind"}]}`)
	must(env.s.DeleteWorkflow("wf-bind"))
	target := domain.BundleImportTarget{ProjectID: "open", AutoSelectSandbox: true}
	decisions := map[string]domain.BundleImportDecision{
		"agent/role-m1": {Action: domain.BundleActionSkip}, "agent/role-m2": {Action: domain.BundleActionSkip},
	}
	w := env.post("admin", "/api/bundles/import/preview", importBody(t, b, target, decisions, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("preview: %d %s", w.Code, w.Body.String())
	}
	plan := decodePlan(t, w)
	item := bundlePlanItem(t, plan, domain.BundleAssetWorkflow, "wf-bind")
	if plan.OK || item.Status != domain.BundleImportInvalid || !strings.Contains(strings.Join(item.Reasons, " "), "执行机器") {
		t.Fatalf("plan ok=%v item=%+v", plan.OK, item)
	}
	if w := env.post("admin", "/api/bundles/import", importBody(t, b, target, decisions, nil)); w.Code != http.StatusConflict {
		t.Fatalf("commit: %d %s", w.Code, w.Body.String())
	}
	if _, ok := env.s.Workflow("wf-bind"); ok {
		t.Fatal("a LOOP that cannot start was imported")
	}
}

// Review 893f45a1 F2: the bundle tools are hidden from the assistant, so they
// are neither drafts nor callable through the assistant's platform hop.
func TestAssistantRefusesBundleImportTools(t *testing.T) {
	for _, tool := range []string{"bundles_import", "bundles_import_preview", "bundles_export"} {
		if _, ok := assistantWriteOperations[tool]; ok {
			t.Errorf("%s is offered as a draft", tool)
		}
		if strings.Contains(assistantWriteToolNames(), tool) {
			t.Errorf("%s listed as a draft tool", tool)
		}
	}
	draft := assistantDraft{Tool: "bundles_import", Body: json.RawMessage(`{"bundle":{},"target":{"projectId":"other","shared":true}}`)}
	if err := validateAssistantDraft(&draft, "platform"); err == nil {
		t.Fatal("bundles_import draft accepted")
	}
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	user, _ := st.UserByLoginName("demo-owner")
	h := &assistantHandlers{deps: &deps{repo: st}, api: New(st, engine.New(st, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces"))), tracker.NewService(), "", "")}
	ctx := withAssistantExecMode(context.Background(), assistantExecMode{AutoWrite: true})
	for _, tool := range []string{"bundles_import", "bundles_import_preview"} {
		if _, err := h.callAssistantPlatform(ctx, user, "platform", assistantMCPCall{Tool: tool}); err == nil {
			t.Errorf("%s callable through the assistant", tool)
		}
	}
	tools, err := h.callAssistantPlatform(ctx, user, "platform", assistantMCPCall{Tool: "tools/list"})
	if err != nil || strings.Contains(tools, "bundles_import") {
		t.Fatalf("tools/list: %s %v", tools, err)
	}
}

// Review 893f45a1 F7: English callers keep a bundle error that quotes a
// Chinese asset name; other Chinese errors are still translated.
func TestEnglishErrorWriterKeepsBundleErrors(t *testing.T) {
	r := gin.New()
	r.Use(requestLanguage())
	r.GET("/api/bundle", func(c *gin.Context) {
		bundleError(c, http.StatusRequestEntityTooLarge, &domain.BundleError{Code: domain.BundleErrTooLarge, Message: `the name of rule "规则" exceeds 255 characters`})
	})
	r.GET("/api/other", func(c *gin.Context) { c.JSON(http.StatusBadRequest, gin.H{"error": "未知错误内容"}) })
	get := func(path string) map[string]string {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Accept-Language", "en")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var body map[string]string
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		return body
	}
	if body := get("/api/bundle"); body["error"] != `the name of rule "规则" exceeds 255 characters` || body["code"] != domain.BundleErrTooLarge {
		t.Fatalf("bundle error = %+v", body)
	}
	if body := get("/api/other"); strings.Contains(body["error"], "未知") {
		t.Fatalf("other error not translated: %+v", body)
	}
}
