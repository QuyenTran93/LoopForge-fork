package engine

import (
	"agentflow/internal/apperr"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"fmt"
	"strings"
	"testing"
	"time"
)

// rewindFixture mirrors the original incident: spec → implement → vote-route
// (routed) → ci-gate (waiting approval), with a newer LOOP published.
type rewindFixture struct {
	e   *Engine
	s   *repo.Store
	run domain.Run
}

func rewindWorkflow(version int) domain.WorkflowDefinition {
	return domain.WorkflowDefinition{ID: "rewind-wf", Name: "rewind", Version: version, Revision: 1, Nodes: []domain.WorkflowNode{
		{ID: "spec", Name: "Spec"},
		{ID: "implement", Name: "Implement"},
		{ID: "vote-route", Name: "Vote route"},
		{ID: "ci-gate", Name: "CI gate"},
		{ID: "fix", Name: "Fix"},
	}, Edges: []domain.WorkflowEdge{
		{ID: "e1", Source: "spec", Target: "implement"},
		{ID: "e2", Source: "implement", Target: "vote-route"},
		{ID: "e3", Source: "vote-route", Target: "ci-gate", Condition: &domain.WorkflowCondition{Type: "route", Values: []string{"skip"}}},
		{ID: "e4", Source: "vote-route", Target: "fix", Condition: &domain.WorkflowCondition{Type: "route", Values: []string{"fix"}}},
	}}
}

func newRewindFixture(t *testing.T, mutate func(old, latest *domain.WorkflowDefinition, run *domain.Run)) rewindFixture {
	t.Helper()
	e, s := newRecoveryEngine(t)
	e.ConfigureExecution("rewind-test", "", 30*time.Second, false)
	old := rewindWorkflow(1)
	latest := rewindWorkflow(2)
	latest.Nodes = append(latest.Nodes, domain.WorkflowNode{ID: "ci-extra", Name: "Extra CI"})
	latest.Edges = append(latest.Edges, domain.WorkflowEdge{ID: "e5", Source: "ci-gate", Target: "ci-extra"})
	finished := time.Now().Add(-time.Minute).UTC()
	run := domain.Run{ID: "run-rewind", WorkflowID: old.ID, WorkflowSnapshot: old, Status: "waiting", Nodes: map[string]*domain.NodeRun{
		"spec":       {NodeID: "spec", Status: "succeeded", Output: "spec output", Attempt: 1, FinishedAt: finished},
		"implement":  {NodeID: "implement", Status: "succeeded", Output: "impl output", Attempt: 1, FinishedAt: finished},
		"vote-route": {NodeID: "vote-route", Status: "succeeded", Output: "skip", Attempt: 1, FinishedAt: finished, RouteDecision: &domain.RouteDecision{Values: domain.RouteValues{"skip"}, SelectedEdges: map[string]bool{"id:e3": true}, EdgeKeyVersion: 1}},
		"ci-gate":    {NodeID: "ci-gate", Status: "waiting_approval", Attempt: 1, Activity: "Waiting for CI"},
		"fix":        {NodeID: "fix", Status: "skipped"},
	}, Artifacts: []domain.Artifact{{ID: "a-spec", NodeID: "spec", Attempt: 1, Name: "spec.md"}}}
	if mutate != nil {
		mutate(&old, &latest, &run)
		run.WorkflowSnapshot = old
	}
	if err := s.PutWorkflow(latest); err != nil {
		t.Fatal(err)
	}
	if err := s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	stored, _ := s.Run(run.ID)
	return rewindFixture{e: e, s: s, run: stored}
}

func (f rewindFixture) assertUnchanged(t *testing.T) {
	t.Helper()
	got, _ := f.s.Run(f.run.ID)
	if got.Revision != f.run.Revision || got.Status != f.run.Status || got.WorkflowSnapshot.Version != f.run.WorkflowSnapshot.Version {
		t.Fatalf("run changed: revision %d→%d status %s→%s version %d→%d", f.run.Revision, got.Revision, f.run.Status, got.Status, f.run.WorkflowSnapshot.Version, got.WorkflowSnapshot.Version)
	}
	for id, nr := range f.run.Nodes {
		if got.Nodes[id] == nil || got.Nodes[id].Status != nr.Status || got.Nodes[id].ReworkCount != nr.ReworkCount || (nr.RouteDecision != nil) != (got.Nodes[id].RouteDecision != nil) {
			t.Fatalf("node %s changed: %+v → %+v", id, nr, got.Nodes[id])
		}
	}
}

func candidateIDs(c []RewindCandidate) []string {
	out := make([]string, 0, len(c))
	for _, item := range c {
		out = append(out, item.NodeID)
	}
	return out
}

func requireRewindRejected(t *testing.T, err error, want string) {
	t.Helper()
	ae, ok := apperr.As(err)
	if !ok || ae.Kind != apperr.Invalid || ae.Fields["code"] != RefreshCodeRewindRejected || !strings.Contains(ae.Message, want) {
		t.Fatalf("error = %v, want rewind rejection containing %q", err, want)
	}
}

func TestRefreshSOPPreviewOfferRewindCandidatesWithoutChangingRun(t *testing.T) {
	f := newRewindFixture(t, nil)
	p, err := f.e.RefreshSOPPreview(f.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if p.UpToDate || !p.Blocked || p.Code != RefreshCodeRoutingDecision || !strings.Contains(p.Message, "routing decision") {
		t.Fatalf("preview = %+v", p)
	}
	if p.DefaultRewindTo != "vote-route" || strings.Join(p.RoutedNodes, ",") != "vote-route" {
		t.Fatalf("preview default/routed = %+v", p)
	}
	if got := strings.Join(candidateIDs(p.RewindCandidates), ","); got != "spec,implement,vote-route" {
		t.Fatalf("candidates = %s", got)
	}
	vote := p.RewindCandidates[2]
	if vote.Name != "Vote route" || strings.Join(vote.Resets, ",") != "vote-route,ci-gate,fix" {
		t.Fatalf("vote-route candidate = %+v", vote)
	}
	f.assertUnchanged(t)
}

func TestRefreshSOPPreviewStates(t *testing.T) {
	t.Run("up to date", func(t *testing.T) {
		f := newRewindFixture(t, func(old, latest *domain.WorkflowDefinition, run *domain.Run) { *old = *latest })
		p, err := f.e.RefreshSOPPreview(f.run.ID)
		if err != nil || !p.UpToDate || p.Blocked {
			t.Fatalf("preview = %+v err=%v", p, err)
		}
	})
	t.Run("not stopped", func(t *testing.T) {
		f := newRewindFixture(t, func(_, _ *domain.WorkflowDefinition, run *domain.Run) { run.Status = "running" })
		p, _ := f.e.RefreshSOPPreview(f.run.ID)
		if !p.Blocked || p.Code != RefreshCodeNotStopped || len(p.RewindCandidates) != 0 {
			t.Fatalf("preview = %+v", p)
		}
	})
	t.Run("workspace reclaimed", func(t *testing.T) {
		f := newRewindFixture(t, func(_, _ *domain.WorkflowDefinition, run *domain.Run) { run.WorkspaceCleanedAt = time.Now() })
		p, _ := f.e.RefreshSOPPreview(f.run.ID)
		if !p.Blocked || p.Code != RefreshCodeWorkspaceReclaimed || len(p.RewindCandidates) != 0 {
			t.Fatalf("preview = %+v", p)
		}
	})
	t.Run("refreshable", func(t *testing.T) {
		f := newRewindFixture(t, func(_, _ *domain.WorkflowDefinition, run *domain.Run) {
			run.Nodes["implement"].Status = "waiting_approval"
			for _, id := range []string{"vote-route", "ci-gate", "fix"} {
				run.Nodes[id] = &domain.NodeRun{NodeID: id, Status: "pending"}
			}
		})
		p, _ := f.e.RefreshSOPPreview(f.run.ID)
		if p.Blocked || p.UpToDate {
			t.Fatalf("preview = %+v", p)
		}
	})
	t.Run("missing run", func(t *testing.T) {
		f := newRewindFixture(t, nil)
		if _, err := f.e.RefreshSOPPreview("missing"); err == nil {
			t.Fatal("missing run accepted")
		}
	})
}

func TestRefreshRunSOPRewindToRoutingNode(t *testing.T) {
	f := newRewindFixture(t, nil)
	if err := f.e.RefreshRunSOPWith(f.run.ID, RefreshSOPOptions{RewindTo: "vote-route", Reason: "new CI step"}); err != nil {
		t.Fatal(err)
	}
	got, _ := f.s.Run(f.run.ID)
	if got.Status != "running" || got.WorkflowSnapshot.Version != 2 {
		t.Fatalf("run status=%s version=%d", got.Status, got.WorkflowSnapshot.Version)
	}
	for _, id := range []string{"vote-route", "ci-gate", "fix", "ci-extra"} {
		if nr := got.Nodes[id]; nr == nil || nr.Status != "pending" || nr.RouteDecision != nil || nr.Output != "" {
			t.Fatalf("node %s = %+v, want pending", id, nr)
		}
	}
	if got.Nodes["vote-route"].ReworkCount != 1 || !strings.Contains(got.Nodes["vote-route"].Feedback, "new CI step") {
		t.Fatalf("vote-route = %+v", got.Nodes["vote-route"])
	}
	for id, out := range map[string]string{"spec": "spec output", "implement": "impl output"} {
		if nr := got.Nodes[id]; nr.Status != "succeeded" || nr.Output != out || nr.ReworkCount != 0 {
			t.Fatalf("upstream %s = %+v", id, nr)
		}
	}
	if len(got.Artifacts) == 0 || got.Artifacts[0].ID != "a-spec" {
		t.Fatalf("artifacts = %+v", got.Artifacts)
	}
	var refreshed, rewound bool
	for _, ev := range got.Events {
		if ev.Type == "run.workflow_refreshed" && ev.NodeID == "vote-route" && strings.Contains(ev.Message, "vote-route") {
			refreshed = true
		}
		if ev.Type == "run.rewound_for_refresh" && ev.NodeID == "vote-route" {
			rewound = true
		}
	}
	if !refreshed || !rewound {
		t.Fatalf("events = %+v", got.Events)
	}
}

func TestRefreshRunSOPRewindToUpstreamNode(t *testing.T) {
	f := newRewindFixture(t, nil)
	if err := f.e.RefreshRunSOPWith(f.run.ID, RefreshSOPOptions{RewindTo: "implement"}); err != nil {
		t.Fatal(err)
	}
	got, _ := f.s.Run(f.run.ID)
	if got.Status != "running" || got.Nodes["spec"].Status != "succeeded" || got.Nodes["implement"].Status != "pending" || got.Nodes["implement"].ReworkCount != 1 || got.Nodes["vote-route"].RouteDecision != nil || got.Nodes["vote-route"].ReworkCount != 0 {
		t.Fatalf("run = %+v", got.Nodes)
	}
}

func TestRefreshRunSOPRewindRejections(t *testing.T) {
	for _, tc := range []struct {
		name, target, want string
		mutate             func(old, latest *domain.WorkflowDefinition, run *domain.Run)
	}{
		{name: "downstream gate does not cover routing node", target: "ci-gate", want: "vote-route"},
		{name: "unknown node", target: "nope", want: "not in the run's current LOOP"},
		{name: "two routing nodes, rewind covers only one", target: "vote-route", want: "spec", mutate: func(old, latest *domain.WorkflowDefinition, run *domain.Run) {
			for _, wf := range []*domain.WorkflowDefinition{old, latest} {
				wf.Nodes = append(wf.Nodes, domain.WorkflowNode{ID: "doc"})
				wf.Edges = append(wf.Edges, domain.WorkflowEdge{ID: "side", Source: "spec", Target: "doc", Condition: &domain.WorkflowCondition{Type: "route", Values: []string{"doc"}}})
			}
			run.Nodes["spec"].RouteDecision = &domain.RouteDecision{Values: domain.RouteValues{"doc"}, SelectedEdges: map[string]bool{"id:side": true}, EdgeKeyVersion: 1}
			run.Nodes["doc"] = &domain.NodeRun{NodeID: "doc", Status: "succeeded"}
		}},
		{name: "upstream unfinished", target: "vote-route", want: "unfinished upstream", mutate: func(_, _ *domain.WorkflowDefinition, run *domain.Run) {
			run.Nodes["implement"].Status = "failed"
		}},
		{name: "upstream unfinished in latest LOOP", target: "vote-route", want: "latest LOOP", mutate: func(_, latest *domain.WorkflowDefinition, _ *domain.Run) {
			latest.Nodes = append(latest.Nodes, domain.WorkflowNode{ID: "lint"})
			latest.Edges = append(latest.Edges, domain.WorkflowEdge{ID: "lint", Source: "lint", Target: "vote-route"})
		}},
		{name: "waiting gate rework limit", target: "vote-route", want: "Rework limit of ci-gate", mutate: func(old, _ *domain.WorkflowDefinition, run *domain.Run) {
			old.Nodes[3].MaxReworks = 1
			run.Nodes["vote-route"].ReworkCount = 1
		}},
		{name: "target rework limit", target: "vote-route", want: "Rework limit of vote-route", mutate: func(old, _ *domain.WorkflowDefinition, run *domain.Run) {
			old.Nodes[2].MaxReworks = 2
			run.Nodes["vote-route"].ReworkCount = 2
		}},
		{name: "target missing from latest LOOP", target: "vote-route", want: "does not exist in the latest LOOP", mutate: func(_, latest *domain.WorkflowDefinition, _ *domain.Run) {
			latest.Nodes = []domain.WorkflowNode{{ID: "spec"}, {ID: "implement"}, {ID: "vote"}, {ID: "ci-gate"}, {ID: "fix"}}
			latest.Edges = []domain.WorkflowEdge{{ID: "e1", Source: "spec", Target: "implement"}, {ID: "e2", Source: "implement", Target: "vote"}, {ID: "e3", Source: "vote", Target: "ci-gate"}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRewindFixture(t, tc.mutate)
			err := f.e.RefreshRunSOPWith(f.run.ID, RefreshSOPOptions{RewindTo: tc.target})
			requireRewindRejected(t, err, tc.want)
			f.assertUnchanged(t)
			p, _ := f.e.RefreshSOPPreview(f.run.ID)
			for _, id := range candidateIDs(p.RewindCandidates) {
				if id == tc.target {
					t.Fatalf("rejected target %s offered as candidate: %+v", tc.target, p)
				}
			}
		})
	}
}

func TestRefreshRunSOPRewindRequiresStoppedRunAndWorkspace(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		mutate     func(old, latest *domain.WorkflowDefinition, run *domain.Run)
	}{
		{"running", RefreshCodeNotStopped, func(_, _ *domain.WorkflowDefinition, run *domain.Run) { run.Status = "running" }},
		{"active node", RefreshCodeNotStopped, func(_, _ *domain.WorkflowDefinition, run *domain.Run) { run.Nodes["fix"].Status = "running" }},
		{"workspace reclaimed", RefreshCodeWorkspaceReclaimed, func(_, _ *domain.WorkflowDefinition, run *domain.Run) { run.WorkspaceCleanedAt = time.Now() }},
		{"up to date", RefreshCodeUpToDate, func(old, latest *domain.WorkflowDefinition, _ *domain.Run) { *old = *latest }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRewindFixture(t, tc.mutate)
			err := f.e.RefreshRunSOPWith(f.run.ID, RefreshSOPOptions{RewindTo: "vote-route"})
			ae, ok := apperr.As(err)
			if !ok || ae.Fields["code"] != tc.code {
				t.Fatalf("error = %v, want code %s", err, tc.code)
			}
			f.assertUnchanged(t)
		})
	}
}

func TestRefreshRunSOPWithoutRewindKeepsRoutingConflict(t *testing.T) {
	f := newRewindFixture(t, nil)
	err := f.e.RefreshRunSOP(f.run.ID)
	ae, ok := apperr.As(err)
	if !ok || ae.Kind != apperr.Conflict || !strings.Contains(err.Error(), "routing decision") {
		t.Fatalf("error = %v", err)
	}
	if ae.Fields["code"] != RefreshCodeRoutingDecision || ae.Fields["defaultRewindTo"] != "vote-route" {
		t.Fatalf("fields = %+v", ae.Fields)
	}
	if got := candidateIDs(ae.Fields["rewindCandidates"].([]RewindCandidate)); strings.Join(got, ",") != "spec,implement,vote-route" {
		t.Fatalf("candidates = %v", got)
	}
	f.assertUnchanged(t)
}

func TestRejectStillResetsThroughSharedHelper(t *testing.T) {
	f := newRewindFixture(t, func(old, latest *domain.WorkflowDefinition, _ *domain.Run) { *latest = *old })
	if err := f.e.Reject(f.run.ID, domain.RejectRequest{NodeID: "ci-gate", TargetID: "implement", Reason: "redo"}); err != nil {
		t.Fatal(err)
	}
	got, _ := f.s.Run(f.run.ID)
	if got.Status != "running" || got.Nodes["implement"].ReworkCount != 1 || got.Nodes["implement"].Feedback != "redo" || got.Nodes["vote-route"].RouteDecision != nil || got.Nodes["ci-gate"].Status != "pending" || got.Nodes["spec"].Status != "succeeded" {
		t.Fatalf("rejected run = %+v", got.Nodes)
	}
}

// A rewind can restart a terminal run, so its linked issue and task leave the
// failed state the same way Retry moves them, and only once the run persisted.
func TestRefreshRunSOPRewindOfFailedRunReopensIssueAndTask(t *testing.T) {
	issue := domain.Issue{ID: "rewind-issue", ProjectID: "platform", Title: "Rewind", Status: "failed"}
	task := domain.Task{ID: "rewind-task", IssueID: issue.ID, RunID: "run-rewind", Status: "failed"}
	f := newRewindFixture(t, func(_, _ *domain.WorkflowDefinition, run *domain.Run) {
		run.Status = "failed"
		run.Nodes["ci-gate"].Status = "failed"
		run.ExecutionContext.IssueID, run.ExecutionContext.TaskID = issue.ID, task.ID
	})
	if err := f.s.PutIssue(issue); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutTask(task); err != nil {
		t.Fatal(err)
	}
	// A rejected rewind leaves the relations alone.
	requireRewindRejected(t, f.e.RefreshRunSOPWith(f.run.ID, RefreshSOPOptions{RewindTo: "ci-gate"}), "")
	if got, _ := f.s.Task(task.ID); got.Status != "failed" {
		t.Fatalf("rejected rewind changed task: %+v", got)
	}
	if err := f.e.RefreshRunSOPWith(f.run.ID, RefreshSOPOptions{RewindTo: "vote-route"}); err != nil {
		t.Fatal(err)
	}
	gotIssue, _ := f.s.Issue(issue.ID)
	gotTask, _ := f.s.Task(task.ID)
	if gotIssue.Status != "in_progress" || gotTask.Status != "running" {
		t.Fatalf("issue=%s task=%s, want in_progress/running", gotIssue.Status, gotTask.Status)
	}
	if got, _ := f.s.Run(f.run.ID); got.Status != "running" {
		t.Fatalf("run status = %s", got.Status)
	}
}

// A reset Agent gate's child run is flagged for cancellation before the parent
// is persisted as running, and settles to cancelled afterwards.
func TestRefreshRunSOPRewindCancelsChildRunBeforeResume(t *testing.T) {
	child := domain.Run{ID: "run-rewind-child", WorkflowID: "child-wf", Status: "waiting", Nodes: map[string]*domain.NodeRun{
		"review": {NodeID: "review", Status: "waiting_approval"},
	}}
	f := newRewindFixture(t, func(_, _ *domain.WorkflowDefinition, run *domain.Run) {
		run.Nodes["vote-route"].ChildRunID = child.ID
	})
	if err := f.s.PutRun(child); err != nil {
		t.Fatal(err)
	}
	if err := f.e.RefreshRunSOPWith(f.run.ID, RefreshSOPOptions{RewindTo: "vote-route"}); err != nil {
		t.Fatal(err)
	}
	// Synchronously flagged (or already settled) when the call returns.
	if got, _ := f.s.RunState(child.ID); !got.CancelRequested && got.Status != "cancelled" {
		t.Fatalf("child run not stopped before resume: status=%s cancelRequested=%v", got.Status, got.CancelRequested)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		got, _ := f.s.RunState(child.ID)
		if got.Status == "cancelled" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("child run status = %s, want cancelled", got.Status)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got, _ := f.s.Run(f.run.ID); got.Nodes["vote-route"].ChildRunID != "" {
		t.Fatalf("parent still references child: %+v", got.Nodes["vote-route"])
	}
}

// A rejected rewind leaves child runs alone.
func TestRefreshRunSOPRejectedRewindKeepsChildRun(t *testing.T) {
	child := domain.Run{ID: "run-rewind-child", WorkflowID: "child-wf", Status: "waiting", Nodes: map[string]*domain.NodeRun{
		"review": {NodeID: "review", Status: "waiting_approval"},
	}}
	f := newRewindFixture(t, func(_, _ *domain.WorkflowDefinition, run *domain.Run) {
		run.Nodes["ci-gate"].ChildRunID = child.ID
	})
	if err := f.s.PutRun(child); err != nil {
		t.Fatal(err)
	}
	requireRewindRejected(t, f.e.RefreshRunSOPWith(f.run.ID, RefreshSOPOptions{RewindTo: "ci-gate"}), "vote-route")
	if got, _ := f.s.RunState(child.ID); got.CancelRequested || got.Status != "waiting" {
		t.Fatalf("child changed by rejected rewind: status=%s cancelRequested=%v", got.Status, got.CancelRequested)
	}
	f.assertUnchanged(t)
}

// The preview runs the same environment checks as the apply step, so it does
// not offer a refresh or rewind the POST would then reject.
func TestRefreshSOPPreviewMatchesApplyBindingChecks(t *testing.T) {
	unusableRunner := func(_, _ *domain.WorkflowDefinition, run *domain.Run) {
		run.ExecutionContext.ProjectID = "platform"
		run.ExecutionContext.IssueRunnerID = "ghost-runner"
		run.ExecutionContext.ExecutionRunnerID = "ghost-runner"
	}
	t.Run("blocked by routing", func(t *testing.T) {
		f := newRewindFixture(t, unusableRunner)
		p, err := f.e.RefreshSOPPreview(f.run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !p.Blocked || p.Code != RefreshCodeLOOPIncompatible || len(p.RewindCandidates) != 0 || p.DefaultRewindTo != "" {
			t.Fatalf("preview = %+v", p)
		}
		applyErr := f.e.RefreshRunSOPWith(f.run.ID, RefreshSOPOptions{RewindTo: "vote-route"})
		if applyErr == nil {
			t.Fatal("apply accepted a LOOP the preview reported incompatible")
		}
		if ae, _ := apperr.As(applyErr); ae == nil || ae.Fields["code"] != RefreshCodeLOOPIncompatible {
			t.Fatalf("rewind apply code differs from preview: %v", applyErr)
		}
		ae, _ := apperr.As(f.e.RefreshRunSOP(f.run.ID))
		if ae == nil || ae.Fields["code"] != RefreshCodeLOOPIncompatible || len(ae.Fields["rewindCandidates"].([]RewindCandidate)) != 0 {
			t.Fatalf("plain refresh code/candidates differ from preview: %+v", ae)
		}
		f.assertUnchanged(t)
	})
	t.Run("otherwise refreshable", func(t *testing.T) {
		f := newRewindFixture(t, func(old, latest *domain.WorkflowDefinition, run *domain.Run) {
			unusableRunner(old, latest, run)
			run.Nodes["implement"].Status = "waiting_approval"
			for _, id := range []string{"vote-route", "ci-gate", "fix"} {
				run.Nodes[id] = &domain.NodeRun{NodeID: id, Status: "pending"}
			}
		})
		p, _ := f.e.RefreshSOPPreview(f.run.ID)
		if !p.Blocked || p.Code != RefreshCodeLOOPIncompatible {
			t.Fatalf("preview = %+v", p)
		}
		err := f.e.RefreshRunSOP(f.run.ID)
		if err == nil {
			t.Fatal("apply accepted a LOOP the preview reported incompatible")
		}
		if ae, _ := apperr.As(err); ae == nil || ae.Fields["code"] != RefreshCodeLOOPIncompatible {
			t.Fatalf("plain refresh code differs from preview: %v", err)
		}
	})
}

// The indexed candidate listing must agree with the per-target validation the
// apply step uses, node by node.
func TestRewindCandidatesMatchCheckRewindTarget(t *testing.T) {
	mutations := map[string]func(old, latest *domain.WorkflowDefinition, run *domain.Run){
		"incident": nil,
		"failed run": func(_, _ *domain.WorkflowDefinition, run *domain.Run) {
			run.Status = "failed"
			run.Nodes["ci-gate"].Status = "failed"
		},
		"two routing nodes": func(old, latest *domain.WorkflowDefinition, run *domain.Run) {
			for _, wf := range []*domain.WorkflowDefinition{old, latest} {
				wf.Nodes = append(wf.Nodes, domain.WorkflowNode{ID: "doc"})
				wf.Edges = append(wf.Edges, domain.WorkflowEdge{ID: "side", Source: "spec", Target: "doc", Condition: &domain.WorkflowCondition{Type: "route", Values: []string{"doc"}}})
			}
			run.Nodes["spec"].RouteDecision = &domain.RouteDecision{Values: domain.RouteValues{"doc"}, SelectedEdges: map[string]bool{"id:side": true}, EdgeKeyVersion: 1}
			run.Nodes["doc"] = &domain.NodeRun{NodeID: "doc", Status: "succeeded"}
		},
		"latest adds upstream": func(_, latest *domain.WorkflowDefinition, _ *domain.Run) {
			latest.Nodes = append(latest.Nodes, domain.WorkflowNode{ID: "lint"})
			latest.Edges = append(latest.Edges, domain.WorkflowEdge{ID: "lint", Source: "lint", Target: "vote-route"})
		},
		"latest reorders downstream above target": func(_, latest *domain.WorkflowDefinition, _ *domain.Run) {
			latest.Edges = append(latest.Edges, domain.WorkflowEdge{ID: "back", Source: "fix", Target: "implement"})
		},
		"rework limits": func(old, _ *domain.WorkflowDefinition, run *domain.Run) {
			old.Nodes[3].MaxReworks = 2
			old.Nodes[1].MaxReworks = 1
			run.Nodes["implement"].ReworkCount = 1
			run.Nodes["vote-route"].ReworkCount = 2
		},
		"pending route on waiting gate": func(old, latest *domain.WorkflowDefinition, run *domain.Run) {
			run.Nodes["vote-route"].RouteDecision = nil
			run.Nodes["vote-route"].Status = "waiting_approval"
			run.Nodes["vote-route"].GateResult = &domain.GateResult{Route: domain.RouteValues{"fix"}}
			run.Nodes["ci-gate"].Status = "pending"
			run.Nodes["fix"].Status = "pending"
		},
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			f := newRewindFixture(t, mutate)
			r, _ := f.s.RunState(f.run.ID)
			latest, _ := latestWorkflowDefinition(f.s, r.WorkflowID)
			got, _ := f.e.rewindCandidates(r, latest)
			var want []string
			for _, node := range r.WorkflowSnapshot.Nodes {
				if _, _, err := f.e.checkRewindTarget(r, latest, node.ID); err == nil {
					want = append(want, node.ID)
				}
			}
			if strings.Join(candidateIDs(got), ",") != strings.Join(want, ",") {
				t.Fatalf("candidates = %v, checkRewindTarget accepts %v", candidateIDs(got), want)
			}
		})
	}
}

// Candidate listing runs under the engine lock; a long chain must stay fast.
func TestRewindCandidatesScaleOnLongChains(t *testing.T) {
	const n = 1500
	wf := domain.WorkflowDefinition{ID: "chain", Version: 1, Revision: 1}
	run := domain.Run{ID: "chain-run", WorkflowID: "chain", Status: "waiting", Nodes: map[string]*domain.NodeRun{}}
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("n%04d", i)
		wf.Nodes = append(wf.Nodes, domain.WorkflowNode{ID: id})
		run.Nodes[id] = &domain.NodeRun{NodeID: id, Status: "succeeded"}
		if i > 0 {
			wf.Edges = append(wf.Edges, domain.WorkflowEdge{ID: "e" + id, Source: fmt.Sprintf("n%04d", i-1), Target: id})
		}
	}
	routed := fmt.Sprintf("n%04d", n-2)
	run.Nodes[routed].RouteDecision = &domain.RouteDecision{Values: domain.RouteValues{"go"}, SelectedEdges: map[string]bool{"id:e" + fmt.Sprintf("n%04d", n-1): true}, EdgeKeyVersion: 1}
	wf.Edges[n-2].Condition = &domain.WorkflowCondition{Type: "route", Values: []string{"go"}}
	run.Nodes[fmt.Sprintf("n%04d", n-1)].Status = "waiting_approval"
	run.WorkflowSnapshot = wf
	latest := wf
	latest.Version = 2
	e, _ := newRecoveryEngine(t)
	start := time.Now()
	candidates, def := e.rewindCandidates(run, latest)
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("rewindCandidates took %s for %d nodes", elapsed, n)
	}
	if len(candidates) != n-1 || def != routed {
		t.Fatalf("candidates=%d default=%s", len(candidates), def)
	}
}

// Withdrawing a rewind's child cancel request restores only what the request
// changed: the displaced pause request comes back and edit locks stay put.
func TestRewindWithdrawChildCancelRestoresOnlyCancelRequest(t *testing.T) {
	f := newRewindFixture(t, nil)
	child := domain.Run{ID: "run-rewind-child", WorkflowID: "child-wf", Status: "waiting", PauseRequested: true, WorkspaceEditorID: 10, Nodes: map[string]*domain.NodeRun{
		"review": {NodeID: "review", Status: "waiting_approval"},
	}}
	if err := f.s.PutRun(child); err != nil {
		t.Fatal(err)
	}
	flagged, err := f.e.requestStaleChildCancel([]string{child.ID})
	if err != nil || len(flagged) != 1 {
		t.Fatalf("flagged=%v err=%v", flagged, err)
	}
	if got, _ := f.s.RunState(child.ID); !got.CancelRequested {
		t.Fatal("child not flagged for cancel")
	}
	f.e.withdrawChildCancel(flagged)
	got, _ := f.s.RunState(child.ID)
	if got.CancelRequested || !got.PauseRequested || got.WorkspaceEditorID != 10 || got.Status != "waiting" {
		t.Fatalf("child after withdraw: cancel=%v pause=%v editor=%d status=%s", got.CancelRequested, got.PauseRequested, got.WorkspaceEditorID, got.Status)
	}
}
