package engine

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func artifactEdge(id, source, target, artifact string) domain.WorkflowEdge {
	return domain.WorkflowEdge{
		ID: id, Source: source, Target: target,
		Condition: &domain.WorkflowCondition{Type: "artifact", Artifact: artifact, Equals: json.RawMessage(`true`)},
	}
}

// Review 893f45a1 F21: the routing check resolves and indexes a role's
// artifact contracts once per role, not once per conditional edge or per
// step, and still names the declared artifacts when an edge references an
// unknown one.
func TestValidateRoutingResolvesArtifactsOncePerSource(t *testing.T) {
	wf := domain.WorkflowDefinition{
		ID:    "wf",
		Nodes: []domain.WorkflowNode{{ID: "a", Type: "agent", AgentID: "r"}},
	}
	const edges = 50
	for i := 0; i < edges; i++ {
		target := fmt.Sprintf("t%d", i)
		wf.Nodes = append(wf.Nodes, domain.WorkflowNode{ID: target, Type: "agent", AgentID: "r"})
		wf.Edges = append(wf.Edges, artifactEdge("e"+target, "a", target, fmt.Sprintf("out%d", i%3)))
	}
	calls := 0
	idx := &routingArtifactIndex{resolve: func(_ domain.WorkflowDefinition, node domain.WorkflowNode) (string, func() ([]domain.ArtifactContract, bool)) {
		return node.AgentID, func() ([]domain.ArtifactContract, bool) {
			calls++
			return []domain.ArtifactContract{{Name: "out0"}, {Name: "out1"}, {Name: "out2"}, {Name: "out1"}}, true
		}
	}}
	if err := validateRoutingWithArtifacts(wf, idx); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if len(idx.roles) != 1 || calls != 1 {
		t.Fatalf("role indexes = %d, loads = %d, want 1 and 1", len(idx.roles), calls)
	}

	wf.Edges[edges-1].Condition.Artifact = "missing"
	err := validateRoutingWithArtifacts(wf, &routingArtifactIndex{resolve: idx.resolve})
	if err == nil || !strings.Contains(err.Error(), `undeclared artifact "missing" (node a declares: out0, out1, out2)`) {
		t.Fatalf("unknown artifact error = %v (calls %d)", err, calls)
	}
}

// Review 893f45a1 F21 (re-review): many steps and many LOOPs using one role
// with many artifacts share one index of that role, so memory does not grow
// with steps times artifacts.
func TestRoutingArtifactCheckSharesRoleIndexAcrossStepsAndLOOPs(t *testing.T) {
	const artifacts = 5000
	role := domain.AgentDefinition{ID: "big"}
	for i := 0; i < artifacts; i++ {
		role.ArtifactOutputs = append(role.ArtifactOutputs, domain.ArtifactContract{Name: fmt.Sprintf("a%d", i)})
	}
	check := NewRoutingArtifactCheck(nil, map[string]domain.AgentDefinition{"big": role})
	for l := 0; l < 5; l++ {
		wf := domain.WorkflowDefinition{ID: fmt.Sprintf("wf%d", l)}
		for i := 0; i < 200; i++ {
			src, dst := fmt.Sprintf("s%d", i), fmt.Sprintf("d%d", i)
			wf.Nodes = append(wf.Nodes,
				domain.WorkflowNode{ID: src, Type: "agent", AgentID: "big"},
				domain.WorkflowNode{ID: dst, Type: "agent", AgentID: "big"})
			wf.Edges = append(wf.Edges, artifactEdge("e"+src, src, dst, fmt.Sprintf("a%d", i*7%artifacts)))
		}
		if err := check.Validate(wf); err != nil {
			t.Fatalf("validate %s: %v", wf.ID, err)
		}
	}
	if len(check.idx.roles) != 1 {
		t.Fatalf("role indexes = %d, want 1 for 5 LOOPs x 200 steps of one role", len(check.idx.roles))
	}
}

// The index keeps the precedence of mergeArtifactContracts: a step contract
// with the same name refines the role's, and a step adds its own contracts.
func TestRoutingArtifactIndexMatchesMerge(t *testing.T) {
	role := []domain.ArtifactContract{{Name: "plan", Path: "p.json"}, {Name: " spec ", Path: "s.json"}, {Path: "only-path.json"}}
	node := []domain.ArtifactContract{{Name: "spec", Path: "s2.json"}, {Name: "extra"}}
	r, n := newArtifactIndex(role), newArtifactIndex(node)
	merged := mergeArtifactContracts(role, node)
	for _, name := range []string{"plan", " spec ", "spec", "extra", "", "missing"} {
		want := false
		for _, c := range merged {
			if c.Name == name {
				want = true
			}
		}
		if got := artifactDeclared(r, n, name); got != want {
			t.Fatalf("declared(%q) = %v, want %v", name, got, want)
		}
	}
	if got := strings.Join(artifactAvailable(r, n), ","); got != "extra,plan,spec" {
		t.Fatalf("available = %q", got)
	}
}
