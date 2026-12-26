package engine

import (
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/locale"
	"agentflow/internal/repo"
)

// A Vietnamese reader is a display language only: runs started from a vi
// request store English as their content language, so prompts match the
// English ones and never fall back to Chinese.
func TestVietnameseRequestStartsEnglishRun(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	wf := domain.WorkflowDefinition{
		ID: "vi-content-workflow", Name: "Content language", ProjectID: "platform", SandboxProfileID: repo.TestNativeSandboxID,
		Status: "published", Version: 1,
		Nodes: []domain.WorkflowNode{{ID: "approve", Name: "Approve", Type: "approval", MaxAttempts: 1}},
	}
	if err := store.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	e := New(store, nil)
	e.ConfigureExecution("", "", 0, false)
	for name, start := range map[string]func() (domain.Run, error){
		"vi request context": func() (domain.Run, error) {
			return e.StartWithRepositories(locale.WithContext(t.Context(), locale.Vietnamese), wf.ID, "Ship it", nil, domain.TelemetryContext{ProjectID: "platform"})
		},
		"vi execution context": func() (domain.Run, error) {
			return e.StartWithRepositories(t.Context(), wf.ID, "Ship it", nil, domain.TelemetryContext{ProjectID: "platform", Language: string(locale.Vietnamese)})
		},
	} {
		run, err := start()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		stored, ok := store.Run(run.ID)
		if !ok || stored.ExecutionContext.Language != string(locale.English) {
			t.Fatalf("%s: stored language = %q, want en", name, stored.ExecutionContext.Language)
		}
	}

	role := &domain.AgentDefinition{ID: "vi-role", Name: "Reviewer", Prompt: "Review the change."}
	node := domain.WorkflowNode{ID: "review", Name: "Review", Type: "agent", AgentID: role.ID}
	english := domain.Run{Input: "Ship it", ExecutionContext: domain.TelemetryContext{Language: string(locale.English)}}
	stored := domain.Run{Input: "Ship it", ExecutionContext: domain.TelemetryContext{Language: string(locale.Vietnamese.Content())}}
	want := applyPromptPlaceholders(store, wf, node, role, english)
	if got := applyPromptPlaceholders(store, wf, node, role, stored); got != want || locale.ContainsHan(got) {
		t.Fatalf("prompt for a vi reader differs from English or contains Chinese:\n%s\n---\n%s", got, want)
	}
}
