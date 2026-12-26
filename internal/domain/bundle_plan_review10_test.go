package domain

import (
	"strings"
	"testing"
)

// Review 893f45a1 F1: the streaming scan counts LOOP nodes and edges, so a
// small body of empty nodes is refused before it is decoded; export applies
// the same cap.
func TestBundleShapeCapsWorkflowNodesAndEdges(t *testing.T) {
	nodes := strings.Repeat("{},", BundleImportMaxWorkflowParts) + "{}"
	raw := []byte(`{"assets":{"workflows":[{"id":"wf","Nodes":[` + nodes + `]}]}}`)
	shape, err := ScanBundleShape(raw)
	if err != nil {
		t.Fatal(err)
	}
	if shape.WorkflowParts != BundleImportMaxWorkflowParts+1 || !strings.Contains(shape.LimitError(), "nodes and edges") {
		t.Fatalf("parts = %d, limit = %q", shape.WorkflowParts, shape.LimitError())
	}
	ok, err := ScanBundleShape([]byte(`{"assets":{"workflows":[{"nodes":[{},{}],"edges":[{"id":"e"}]}]}}`))
	if err != nil || ok.WorkflowParts != 3 || ok.LimitError() != "" {
		t.Fatalf("small bundle: parts=%d limit=%q err=%v", ok.WorkflowParts, ok.LimitError(), err)
	}
	var b Bundle
	b.Assets.Workflows = []WorkflowDefinition{{ID: "wf", Nodes: make([]WorkflowNode, BundleImportMaxWorkflowParts), Edges: []WorkflowEdge{{ID: "e"}}}}
	if msg := BundleLimitError(b); !strings.Contains(msg, "nodes and edges") {
		t.Fatalf("BundleLimitError = %q", msg)
	}
}

// Review 893f45a1 F5, F6, F8: an overwrite keeps the LOOP maintainer, counts
// the role version on from the target's, and says when it stops sharing an
// asset.
func TestPlanBundleImportOverwriteKeepsOwnerVersionAndNotesUnshare(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.Agents[0].Version = 2
	state := planTestState()
	wfRef := BundleItemRef{BundleAssetWorkflow, "wf"}
	agentRef := BundleItemRef{BundleAssetAgent, "a1"}
	state.Existing[wfRef] = BundleTargetAsset{ID: "wf", ProjectID: "pB", Writable: true, Shared: true,
		Definition: WorkflowDefinition{ID: "wf", ProjectID: "pB", Shared: true, Owner: "alice"}}
	state.Existing[agentRef] = BundleTargetAsset{ID: "a1", ProjectID: "pB", Writable: true, Shared: true,
		Definition: AgentDefinition{ID: "a1", ProjectID: "pB", Shared: true, Version: 9}}
	decisions := map[string]BundleImportDecision{
		BundleDecisionKey(wfRef): {Action: BundleActionOverwrite}, BundleDecisionKey(agentRef): {Action: BundleActionOverwrite},
	}
	plan := PlanBundleImport(b, state, decisions, nil)
	var owner string
	for _, w := range plan.Writes.Workflows {
		if w.Def.ID == "wf" {
			owner = w.Def.Owner
		}
	}
	if owner != "alice" {
		t.Fatalf("owner = %q", owner)
	}
	var version int
	for _, w := range plan.Writes.Agents {
		if w.Def.ID == "a1" {
			version = w.Def.Version
		}
	}
	if version != 10 {
		t.Fatalf("role version = %d, want 10", version)
	}
	for _, ref := range []BundleItemRef{wfRef, agentRef} {
		item := planItem(t, plan, ref.Type, ref.ID)
		if !strings.Contains(strings.Join(item.Reasons, " "), "stops sharing") {
			t.Fatalf("%s: no unshare notice: %+v", ref, item.Reasons)
		}
	}
	// Imported as shared: no notice. A created role starts at version 1.
	state.Shared = true
	delete(state.Existing, agentRef)
	plan = PlanBundleImport(b, state, map[string]BundleImportDecision{BundleDecisionKey(wfRef): {Action: BundleActionOverwrite}}, nil)
	if item := planItem(t, plan, BundleAssetWorkflow, "wf"); strings.Contains(strings.Join(item.Reasons, " "), "stops sharing") {
		t.Fatalf("shared import noted unshare: %+v", item.Reasons)
	}
	for _, w := range plan.Writes.Agents {
		if w.Def.ID == "a1" && w.Def.Version != 1 {
			t.Fatalf("created role version = %d", w.Def.Version)
		}
	}
}
