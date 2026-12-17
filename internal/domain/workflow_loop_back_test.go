package domain

import "testing"

func TestLoopBackStep(t *testing.T) {
	t.Parallel()
	// The implement LOOP shape: guards loop back to fix-verify and end their
	// branch; verify-merged is the real end.
	wf := WorkflowDefinition{
		Nodes: []WorkflowNode{
			{ID: "fix-verify", RejectTo: "implement"},
			{ID: "ci-gate", RejectTo: "implement"},
			{ID: "fix-ci", RejectTo: "fix-verify"},
			{ID: "fix-ci-guard", RejectTo: "fix-verify"},
			{ID: "merge", RejectTo: "implement"},
			{ID: "verify-merged"},
		},
		Edges: []WorkflowEdge{
			{Source: "fix-verify", Target: "ci-gate", When: "success"},
			{Source: "ci-gate", Target: "fix-ci", When: "success", Condition: &WorkflowCondition{Type: "route", Values: []string{"red"}}},
			{Source: "ci-gate", Target: "merge", When: "success", Condition: &WorkflowCondition{Type: "route", Values: []string{"green"}}},
			{Source: "fix-ci", Target: "fix-ci-guard", When: "success"},
			{Source: "merge", Target: "verify-merged"},
		},
	}
	for id, want := range map[string]bool{
		"fix-ci-guard":  true,  // loops back and ends its branch
		"fix-ci":        false, // continues on success
		"merge":         false, // continues on success (edge without when)
		"verify-merged": false, // the real end
		"missing":       false,
	} {
		if got := wf.LoopBackStep(id); got != want {
			t.Fatalf("%s: got %v want %v", id, got, want)
		}
	}
	// A final review that sends work back is the end of its LOOP: approving it
	// completes the run.
	last := WorkflowDefinition{
		Nodes: []WorkflowNode{{ID: "repair"}, {ID: "review", RejectTo: "repair"}},
		Edges: []WorkflowEdge{{Source: "repair", Target: "review", When: "success"}},
	}
	if last.LoopBackStep("review") {
		t.Fatal("the final node is not a loop-back step")
	}
	// A gate ending one of two parallel branches is approved as usual: the
	// other branch still runs to the end.
	parallel := WorkflowDefinition{
		Nodes: []WorkflowNode{{ID: "start"}, {ID: "gate", RejectTo: "start"}, {ID: "slow"}},
		Edges: []WorkflowEdge{{Source: "start", Target: "gate"}, {Source: "start", Target: "slow"}},
	}
	if parallel.LoopBackStep("gate") {
		t.Fatal("a parallel branch end is not a loop-back step")
	}
}
