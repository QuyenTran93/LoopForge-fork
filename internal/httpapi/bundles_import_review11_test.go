package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/locale"
	"agentflow/internal/repo"
)

// Review 893f45a1 F12: the runner-check reason of an import preview follows
// the request language.
func TestBundleImportRunnerReasonFollowsLanguage(t *testing.T) {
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
	r := httptest.NewRequest("POST", "http://localhost/api/bundles/import/preview", strings.NewReader(string(importBody(t, b, target, decisions, nil))))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://localhost")
	r.Header.Set("Accept-Language", "en")
	r.AddCookie(env.cookies["admin"])
	w := httptest.NewRecorder()
	env.h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("preview: %d %s", w.Code, w.Body.String())
	}
	item := bundlePlanItem(t, decodePlan(t, w), domain.BundleAssetWorkflow, "wf-bind")
	reasons := strings.Join(item.Reasons, " ")
	if item.Status != domain.BundleImportInvalid || !strings.Contains(reasons, "different machines") || locale.ContainsHan(reasons) {
		t.Fatalf("item = %+v", item)
	}
}
