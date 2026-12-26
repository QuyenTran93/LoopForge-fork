package engine

import (
	"strings"
	"testing"

	"agentflow/internal/domain"
)

// Review 893f45a1 F15: the runner-check cache keys hold IDs only, so a long
// role model or LOOP tag list does not change hits, and a hit still returns
// the role's own model and effort. F16: the baseline LOOP caches every role
// lookup except its resolve role.
func TestRunnerCheckCacheKeysAndBaselineRoles(t *testing.T) {
	calls := map[string]int{}
	view := cachedGraph(graphView{
		roles: func(wf domain.WorkflowDefinition, id string) (domain.AgentDefinition, bool) {
			calls["role "+id]++
			return domain.AgentDefinition{ID: id}, true
		},
		sopRoleIDs: func(wf domain.WorkflowDefinition) map[string]bool { calls["sop"]++; return nil },
		executor: func(node domain.WorkflowNode, role domain.AgentDefinition) (domain.ExecutorDefinition, error) {
			calls["executor"]++
			ex := domain.ExecutorDefinition{Kind: "codex", Name: "Codex", Model: "legacy"}
			if role.Model != "" {
				ex.Model = role.Model
			}
			if role.Effort != "" {
				ex.Effort = role.Effort
			}
			return ex, nil
		},
	})
	long := strings.Repeat("m", 1<<16)
	for i, model := range []string{long + "1", long + "2", "short"} {
		ex, err := view.executor(domain.WorkflowNode{}, domain.AgentDefinition{ID: "a", ExecutorID: "codex", Model: model, Effort: string(rune('a' + i))})
		if err != nil || ex.Model != model || ex.Effort != string(rune('a'+i)) {
			t.Fatalf("executor %d = %+v, %v", i, ex, err)
		}
	}
	if ex, _ := view.executor(domain.WorkflowNode{}, domain.AgentDefinition{ID: "a", ExecutorID: "codex"}); ex.Model != "legacy" || ex.Effort != "" {
		t.Fatalf("unset model = %+v", ex)
	}
	if calls["executor"] != 2 {
		t.Fatalf("executor resolved %d times, want 2 (model set, unset)", calls["executor"])
	}
	tags := []string{strings.Repeat("t", 1<<16), "generic-source:tpl"}
	for i := 0; i < 3; i++ {
		view.sopRoleIDs(domain.WorkflowDefinition{ID: "w", ProjectID: "p", Tags: append([]string{strings.Repeat("x", i)}, tags...)})
	}
	if calls["sop"] != 1 {
		t.Fatalf("template roles looked up %d times, want 1", calls["sop"])
	}
	baseline := domain.WorkflowDefinition{ID: BaselineAlignWorkflowID}
	for i := 0; i < 5; i++ {
		view.roles(baseline, "stored")
		view.roles(baseline, BaselineAlignAgentID)
	}
	if calls["role stored"] != 1 || calls["role "+BaselineAlignAgentID] != 5 {
		t.Fatalf("baseline role lookups %v", calls)
	}
}
