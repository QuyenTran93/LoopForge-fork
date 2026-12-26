package engine

import (
	"fmt"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

// Review 893f45a1 F22: the undeclared-artifact error lists at most
// undeclaredArtifactMaxNames names, each cut short, so its size does not
// grow with the role's contracts.
func TestUndeclaredArtifactErrorIsBounded(t *testing.T) {
	role := domain.AgentDefinition{ID: "big"}
	long := strings.Repeat("x", 10000)
	for i := 0; i < 5000; i++ {
		role.ArtifactOutputs = append(role.ArtifactOutputs, domain.ArtifactContract{Name: fmt.Sprintf("a%04d%s", i, long)})
	}
	wf := domain.WorkflowDefinition{ID: "wf", Nodes: []domain.WorkflowNode{
		{ID: "s", Type: "agent", AgentID: "big"}, {ID: "d", Type: "agent", AgentID: "big"}}}
	wf.Edges = []domain.WorkflowEdge{artifactEdge("e"+long, "s", "d", "missing"+long)}
	err := NewRoutingArtifactCheck(nil, map[string]domain.AgentDefinition{"big": role}).Validate(wf)
	if err == nil {
		t.Fatal("want an undeclared-artifact error")
	}
	msg := err.Error()
	if len(msg) > 4096 {
		t.Fatalf("error is %d bytes, want it bounded", len(msg))
	}
	if !strings.Contains(msg, "a0000x") || !strings.Contains(msg, fmt.Sprintf(", and %d more)", 5000-undeclaredArtifactMaxNames)) {
		t.Fatalf("error = %q", msg)
	}
	if strings.Contains(msg, "a0020") {
		t.Fatalf("error lists more than %d names: %q", undeclaredArtifactMaxNames, msg)
	}
}

// Review 893f45a1 F23: the role of a routing source step is resolved once
// per step, not once per conditional edge.
func TestValidateRoutingResolvesRoleOncePerStep(t *testing.T) {
	wf := domain.WorkflowDefinition{ID: "wf", Nodes: []domain.WorkflowNode{{ID: "a", Type: "agent", AgentID: "r"}}}
	for i := 0; i < 300; i++ {
		target := fmt.Sprintf("t%d", i)
		wf.Nodes = append(wf.Nodes, domain.WorkflowNode{ID: target, Type: "script"})
		wf.Edges = append(wf.Edges, artifactEdge("e"+target, "a", target, "out"))
	}
	resolves := 0
	idx := &routingArtifactIndex{resolve: func(_ domain.WorkflowDefinition, node domain.WorkflowNode) (string, func() ([]domain.ArtifactContract, bool)) {
		resolves++
		return node.AgentID, func() ([]domain.ArtifactContract, bool) {
			return []domain.ArtifactContract{{Name: "out"}}, true
		}
	}}
	if err := validateRoutingWithArtifacts(wf, idx); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if resolves != 1 {
		t.Fatalf("role resolved %d times for one source step, want 1", resolves)
	}
}

func TestTruncateRunes(t *testing.T) {
	if got := truncateRunes("héllo", 3); got != "hél…" {
		t.Fatalf("got %q", got)
	}
	if got := truncateRunes("abc", 3); got != "abc" {
		t.Fatalf("got %q", got)
	}
}
