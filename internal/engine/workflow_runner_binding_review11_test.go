package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/locale"
	"agentflow/internal/repo"
)

// Review 893f45a1 F10: the runner checks of one import share cached lookups,
// a step budget and the request context, so a bundle of nested LOOPs cannot
// make them walk and query without bound.
func TestRunnerBindingCheckCachesLookupsAndIsBounded(t *testing.T) {
	calls := map[string]int{}
	child := domain.WorkflowDefinition{ID: "child", ProjectID: "p", Nodes: []domain.WorkflowNode{{ID: "c", Type: "agent", AgentID: "stored"}}}
	view := cachedGraph(graphView{
		roles: func(wf domain.WorkflowDefinition, id string) (domain.AgentDefinition, bool) {
			calls["role "+id]++
			return domain.AgentDefinition{ID: id, ProjectID: "p"}, true
		},
		workflows: func(id string) (domain.WorkflowDefinition, bool) {
			calls["loop "+id]++
			return child, id == "child"
		},
		sopRoleIDs: func(wf domain.WorkflowDefinition) map[string]bool { calls["sop "+wf.ID]++; return nil },
		executor: func(node domain.WorkflowNode, role domain.AgentDefinition) (domain.ExecutorDefinition, error) {
			calls["executor "+role.ID]++
			return domain.ExecutorDefinition{}, nil
		},
		runner: func(id string) (domain.Runner, bool) { calls["runner "+id]++; return domain.Runner{}, false },
	})
	e := &Engine{}
	for i := 0; i < 50; i++ {
		parent := domain.WorkflowDefinition{ID: fmt.Sprintf("parent-%d", i), ProjectID: "p"}
		for j := 0; j < 20; j++ {
			parent.Nodes = append(parent.Nodes, domain.WorkflowNode{ID: fmt.Sprintf("n%d", j), Type: "sop", SOPWorkflowID: "child"})
		}
		if _, err := e.workflowRunnerBindingIn(parent, "p", view); err != nil {
			t.Fatal(err)
		}
		_, _ = view.runner("r1")
		_ = view.sopRoleIDs(child)
		_, _ = view.executor(domain.WorkflowNode{}, domain.AgentDefinition{ID: "stored"})
	}
	for key, n := range calls {
		if n != 1 {
			t.Fatalf("%s looked up %d times, want 1 (calls %v)", key, n, calls)
		}
	}

	// The budget and the context stop the walk.
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	real := New(store, nil)
	big := domain.WorkflowDefinition{ID: "big", ProjectID: "p"}
	for j := 0; j <= RunnerCheckMaxSteps; j++ {
		big.Nodes = append(big.Nodes, domain.WorkflowNode{ID: fmt.Sprintf("n%d", j), Type: "script"})
	}
	check := real.NewRunnerBindingCheck(context.Background(), locale.English, nil, nil)
	if err := check.Validate(big); !errors.Is(err, ErrRunnerCheckBudget) {
		t.Fatalf("over budget: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	small := domain.WorkflowDefinition{ID: "small", ProjectID: "p", Nodes: []domain.WorkflowNode{{ID: "a", Type: "script"}}}
	if err := real.NewRunnerBindingCheck(ctx, locale.English, nil, nil).Validate(small); !errors.Is(err, context.Canceled) {
		t.Fatalf("ended request: %v", err)
	}
}

// Review 893f45a1 F12: the runner-check reasons follow the request language;
// the save and run paths keep their Chinese copy.
func TestRunnerBindingErrorsFollowLanguage(t *testing.T) {
	en := graphView{lang: locale.English}
	runner := domain.Runner{ID: "m1", Name: "M1"}
	for _, err := range []error{
		runnerConflictError(en, "A / one", "A / two"),
		runnerWithoutCLIErrorIn(en, "step", runner),
		runnerExecutorMismatchIn(en, runner, domain.ExecutorDefinition{Kind: "codex", Name: "Codex"}, "step"),
	} {
		if locale.ContainsHan(err.Error()) {
			t.Fatalf("English error has Chinese text: %v", err)
		}
	}
	if err := runnerConflictError(graphView{}, "a", "b"); !strings.Contains(err.Error(), "执行机器") {
		t.Fatalf("default copy changed: %v", err)
	}
	if err := RunnerExecutorMismatch(runner, domain.ExecutorDefinition{Kind: "codex"}, "s"); err == nil || !strings.Contains(err.Error(), "未启用该 CLI") {
		t.Fatalf("default copy changed: %v", err)
	}
}
