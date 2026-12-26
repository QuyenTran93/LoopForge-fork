package engine

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

// Review 893f45a1 F21: the routing check resolves a source step's artifact
// contracts once, not once per conditional edge, and still names the declared
// artifacts when an edge references an unknown one.
func TestValidateRoutingResolvesArtifactsOncePerSource(t *testing.T) {
	wf := domain.WorkflowDefinition{
		ID:    "wf",
		Nodes: []domain.WorkflowNode{{ID: "a", Type: "agent", AgentID: "r"}},
	}
	const edges = 50
	for i := 0; i < edges; i++ {
		target := fmt.Sprintf("t%d", i)
		wf.Nodes = append(wf.Nodes, domain.WorkflowNode{ID: target, Type: "agent", AgentID: "r"})
		wf.Edges = append(wf.Edges, domain.WorkflowEdge{
			ID: "e" + target, Source: "a", Target: target,
			Condition: &domain.WorkflowCondition{Type: "artifact", Artifact: fmt.Sprintf("out%d", i%3), Equals: json.RawMessage(`true`)},
		})
	}
	calls := 0
	resolve := func(_ domain.WorkflowDefinition, node domain.WorkflowNode) []domain.ArtifactContract {
		calls++
		return []domain.ArtifactContract{{Name: "out0"}, {Name: "out1"}, {Name: "out2"}, {Name: "out1"}}
	}
	if err := validateRoutingWithArtifacts(wf, resolve); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if calls != 1 {
		t.Fatalf("resolver called %d times for one source step, want 1", calls)
	}

	wf.Edges[edges-1].Condition.Artifact = "missing"
	calls = 0
	err := validateRoutingWithArtifacts(wf, resolve)
	if err == nil || !strings.Contains(err.Error(), `undeclared artifact "missing" (node a declares: out0, out1, out2)`) {
		t.Fatalf("unknown artifact error = %v", err)
	}
	if calls != 1 {
		t.Fatalf("resolver called %d times, want 1", calls)
	}
}
