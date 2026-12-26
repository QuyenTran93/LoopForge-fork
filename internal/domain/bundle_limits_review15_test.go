package domain

import (
	"strings"
	"testing"
)

// Review 893f45a1 F23: the raw role and LOOP IDs of a LOOP node are capped
// before trimming, including a built-in preview role ID that is not a
// reference. F22: artifact names and paths are capped too.
func TestBundleFieldSizeErrorCapsRawNodeIDsAndArtifacts(t *testing.T) {
	pad := strings.Repeat(" ", BundleImportMaxIDBytes)
	loop := func(node WorkflowNode) Bundle {
		return Bundle{Assets: BundleAssets{Workflows: []WorkflowDefinition{{ID: "wf", Name: "W", Nodes: []WorkflowNode{node}}}}}
	}
	cases := map[string]Bundle{
		"node role ID":  loop(WorkflowNode{ID: "n", Type: "agent", AgentID: PreviewBuildAgentID + pad}),
		"node LOOP ID":  loop(WorkflowNode{ID: "n", Type: "sop", SOPWorkflowID: "child" + pad}),
		"artifact name": loop(WorkflowNode{ID: "n", Type: "agent", AgentID: "a", ArtifactOutputs: []ArtifactContract{{Name: strings.Repeat("n", BundleImportMaxNameBytes+1)}}}),
		"artifact path": {Assets: BundleAssets{Agents: []AgentDefinition{{ID: "a", Name: "A", ArtifactOutputs: []ArtifactContract{{Name: "x", Path: strings.Repeat("p", BundleImportMaxPathBytes+1)}}}}}},
	}
	for want, b := range cases {
		msg := BundleFieldSizeError(b)
		if !strings.Contains(msg, want) {
			t.Fatalf("%s: got %q", want, msg)
		}
		if len(msg) > 512 {
			t.Fatalf("%s: message quotes the value (%d bytes)", want, len(msg))
		}
	}
	ok := loop(WorkflowNode{ID: "n", Type: "agent", AgentID: " a ", ArtifactOutputs: []ArtifactContract{{Name: "out", Path: "out.json"}}})
	if msg := BundleFieldSizeError(ok); msg != "" {
		t.Fatalf("within bounds: %q", msg)
	}
}

// Review 893f45a1 F22: a stored import reason is cut to the plan's reason
// length.
func TestBundleImportReasonIsBounded(t *testing.T) {
	if got := BundleImportReason(strings.Repeat("中", BundleImportMaxMessageBytes)); len(got) > BundleImportMaxMessageBytes+len("…") {
		t.Fatalf("reason is %d bytes", len(got))
	}
	if got := BundleImportReason("short"); got != "short" {
		t.Fatalf("got %q", got)
	}
}
