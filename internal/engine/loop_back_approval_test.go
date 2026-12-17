package engine

import (
	"strings"
	"testing"

	"agentflow/internal/domain"
)

// A guard that only loops back (rejectTo, no success edge, reached through a
// routed edge, the LOOP ends elsewhere) cannot be approved or passed: that
// would end the run as done and skip the real end of the LOOP.
func TestLoopBackStepCannotBeApprovedOrPassed(t *testing.T) {
	e, _ := cvEEngine(t)
	e.executeRuns = false
	wf := domain.WorkflowDefinition{
		ID: "loop-back-wf", SandboxProfileID: "test-native",
		Nodes: []domain.WorkflowNode{
			{ID: "fix", Type: "agent", AgentID: "developer"},
			{ID: "router", Type: "script"},
			{ID: "guard", Type: "script", RejectTo: "fix", MaxReworks: 3, OnFailure: "reject"},
			{ID: "done", Type: "script"},
		},
		Edges: []domain.WorkflowEdge{
			{Source: "fix", Target: "router", When: "success"},
			{Source: "router", Target: "guard", When: "success", Condition: &domain.WorkflowCondition{Type: "route", Values: []string{"red"}}},
			{Source: "router", Target: "done", When: "success", Condition: &domain.WorkflowCondition{Type: "route", Values: []string{"green"}}},
		},
	}
	waiting := domain.Run{ID: "loop-back-waiting", Status: "waiting", WorkflowID: wf.ID, WorkflowSnapshot: wf, Nodes: map[string]*domain.NodeRun{
		"fix":    {NodeID: "fix", Status: "succeeded", Attempt: 1},
		"router": {NodeID: "router", Status: "succeeded", Attempt: 1},
		"guard":  {NodeID: "guard", Status: "waiting_approval", Attempt: 1, Activity: hardFailureActivity, Error: "Run: exit status 1"},
		"done":   {NodeID: "done", Status: "pending"},
	}}
	cvEPutRun(t, e, waiting)
	if err := e.Approve(waiting.ID, "guard", ""); err == nil || !strings.Contains(err.Error(), "退回上游") {
		t.Fatalf("approve loop-back step = %v", err)
	}
	if err := e.Reject(waiting.ID, domain.RejectRequest{NodeID: "guard", Reason: "fix it"}); err != nil {
		t.Fatalf("sending the work back must still work: %v", err)
	}

	failed := waiting
	failed.ID, failed.Status = "loop-back-failed", "failed"
	failed.Nodes = map[string]*domain.NodeRun{
		"fix":    {NodeID: "fix", Status: "succeeded", Attempt: 1},
		"router": {NodeID: "router", Status: "succeeded", Attempt: 1},
		"guard":  {NodeID: "guard", Status: "failed", Attempt: 1, Error: "Run: exit status 1"},
		"done":   {NodeID: "done", Status: "pending"},
	}
	cvEPutRun(t, e, failed)
	if err := e.Pass(failed.ID, "guard", ""); err == nil || !strings.Contains(err.Error(), "退回上游") {
		t.Fatalf("pass loop-back step = %v", err)
	}
}
