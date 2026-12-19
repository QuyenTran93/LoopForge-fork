package engine

import (
	"context"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

// preemptionEngine: one platform slot, a two-step LOOP whose first step is
// still running when an urgent requirement arrives, and a one-step LOOP.
func preemptionEngine(t *testing.T, firstStep string) (*Engine, *repo.Store) {
	t.Helper()
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.SetPlatformRunnerRunLimit(1, 1); err != nil {
		t.Fatal(err)
	}
	for _, wf := range []domain.WorkflowDefinition{
		{ID: "two-steps", Name: "Two steps", SandboxProfileID: "test-native",
			Nodes: []domain.WorkflowNode{
				{ID: "a", Name: "A", Type: "command", Command: firstStep, MaxAttempts: 1},
				{ID: "b", Name: "B", Type: "command", Command: "true", MaxAttempts: 1},
			},
			Edges: []domain.WorkflowEdge{{Source: "a", Target: "b"}}},
		{ID: "gated", Name: "Gated", SandboxProfileID: "test-native",
			Nodes: []domain.WorkflowNode{
				{ID: "a", Name: "A", Type: "command", Command: "true", MaxAttempts: 1},
				{ID: "gate", Name: "Gate", Type: "approval", MaxAttempts: 1},
				{ID: "b", Name: "B", Type: "command", Command: "true", MaxAttempts: 1},
			},
			Edges: []domain.WorkflowEdge{{Source: "a", Target: "gate"}, {Source: "gate", Target: "b"}}},
		{ID: "one-step", Name: "One step", SandboxProfileID: "test-native",
			Nodes: []domain.WorkflowNode{{ID: "u", Name: "U", Type: "command", Command: "true", MaxAttempts: 1}}},
	} {
		if err := s.PutWorkflow(wf); err != nil {
			t.Fatal(err)
		}
	}
	for id, priority := range map[string]string{"issue-urgent": "urgent", "issue-normal": "medium"} {
		if err := s.PutIssue(domain.Issue{ID: id, ProjectID: "p", Title: id, Status: "todo", Priority: priority}); err != nil {
			t.Fatal(err)
		}
	}
	e := New(s, runtime.NewManager(t.TempDir()))
	e.ConfigureExecution("preempt-worker", "preempt-host", time.Minute, true)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = e.Drain(ctx)
	})
	return e, s
}

func startIssueRun(t *testing.T, e *Engine, workflowID, issueID string) domain.Run {
	t.Helper()
	r, err := e.StartWithRepositoriesContext(workflowID, "", nil, domain.TelemetryContext{ProjectID: "p", IssueID: issueID})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func runEventTypes(run domain.Run) []string {
	out := make([]string, 0, len(run.Events))
	for _, ev := range run.Events {
		out = append(out, ev.Type)
	}
	return out
}

// tick runs the worker's claim pass until cond holds.
func tickUntil(t *testing.T, e *Engine, s *repo.Store, id string, cond func(domain.Run) bool) domain.Run {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		e.ResumeInterruptedRuns()
		if run, ok := s.RunState(id); ok && cond(run) {
			return run
		}
		if time.Now().After(deadline) {
			run, _ := s.RunState(id)
			t.Fatalf("run %s: status=%s admission=%s yieldBy=%q events=%v", id, run.Status, run.AdmissionState, run.YieldRequestedBy, runEventTypes(run))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestRunningRunYieldsAtNodeBoundaryForUrgentRun(t *testing.T) {
	t.Parallel()
	e, s := preemptionEngine(t, "sleep 1")
	victim := startIssueRun(t, e, "two-steps", "issue-normal")
	if victim.Status != "running" || victim.PriorityRank != domain.PriorityRankMedium {
		t.Fatalf("victim status=%s rank=%d", victim.Status, victim.PriorityRank)
	}
	waitRun(t, s, victim.ID, 5*time.Second, func(r domain.Run) bool { return r.Nodes["a"].Status == "running" })
	urgent := startIssueRun(t, e, "one-step", "issue-urgent")
	if urgent.Status != "queued" || urgent.PriorityRank != domain.PriorityRankUrgent {
		t.Fatalf("urgent status=%s rank=%d", urgent.Status, urgent.PriorityRank)
	}
	e.ResumeInterruptedRuns()
	requested, _ := s.RunState(victim.ID)
	if requested.YieldRequestedBy != urgent.ID || requested.Nodes["a"].Status != "running" {
		t.Fatalf("request: by=%q a=%s", requested.YieldRequestedBy, requested.Nodes["a"].Status)
	}
	// The active step is not cut short: it finishes, B does not start.
	yielded := waitRun(t, s, victim.ID, 10*time.Second, func(r domain.Run) bool { return r.Status == "queued" })
	if yielded.Nodes["a"].Status != "succeeded" || yielded.Nodes["b"].Status != "pending" || yielded.YieldCount != 1 {
		t.Fatalf("yielded run: a=%s b=%s yields=%d", yielded.Nodes["a"].Status, yielded.Nodes["b"].Status, yielded.YieldCount)
	}
	tickUntil(t, e, s, urgent.ID, func(r domain.Run) bool { return r.Status == "succeeded" })
	final := tickUntil(t, e, s, victim.ID, func(r domain.Run) bool { return domain.TerminalRunStatus(r.Status) })
	if final.Status != "succeeded" || final.Nodes["a"].Attempt != 1 || final.Nodes["b"].Status != "succeeded" {
		t.Fatalf("victim after yield: status=%s a.attempt=%d b=%s", final.Status, final.Nodes["a"].Attempt, final.Nodes["b"].Status)
	}
	events := runEventTypes(final)
	for _, want := range []string{domain.RunEventYieldRequested, domain.RunEventYielded, domain.RunEventResumedAfterYield} {
		if !slices.Contains(events, want) {
			t.Fatalf("missing %s in %v", want, events)
		}
	}
}

func TestGateParkedRunReleasesSlotForUrgentRun(t *testing.T) {
	t.Parallel()
	e, s := preemptionEngine(t, "true")
	victim := startIssueRun(t, e, "gated", "issue-normal")
	waitRun(t, s, victim.ID, 5*time.Second, func(r domain.Run) bool { return r.Status == "waiting" })
	urgent := startIssueRun(t, e, "one-step", "issue-urgent")
	if urgent.Status != "queued" {
		t.Fatalf("urgent status=%s", urgent.Status)
	}
	tickUntil(t, e, s, urgent.ID, func(r domain.Run) bool { return r.Status == "succeeded" })
	parked, _ := s.RunState(victim.ID)
	if parked.Status != "waiting" || parked.AdmissionState != "released" || !slices.Contains(runEventTypes(parked), domain.RunEventSlotReleased) {
		t.Fatalf("parked: status=%s admission=%s events=%v", parked.Status, parked.AdmissionState, runEventTypes(parked))
	}
	if err := e.Approve(victim.ID, "gate", ""); err != nil {
		t.Fatal(err)
	}
	final := tickUntil(t, e, s, victim.ID, func(r domain.Run) bool { return domain.TerminalRunStatus(r.Status) })
	if final.Status != "succeeded" || final.Nodes["a"].Attempt != 1 {
		t.Fatalf("victim: status=%s a.attempt=%d", final.Status, final.Nodes["a"].Attempt)
	}
}

func TestCancelledUrgentRunWithdrawsYieldRequest(t *testing.T) {
	t.Parallel()
	e, s := preemptionEngine(t, "sleep 1")
	victim := startIssueRun(t, e, "two-steps", "issue-normal")
	waitRun(t, s, victim.ID, 5*time.Second, func(r domain.Run) bool { return r.Nodes["a"].Status == "running" })
	urgent := startIssueRun(t, e, "one-step", "issue-urgent")
	e.ResumeInterruptedRuns()
	if got, _ := s.RunState(victim.ID); got.YieldRequestedBy != urgent.ID {
		t.Fatalf("no request: %q", got.YieldRequestedBy)
	}
	if err := e.Cancel(urgent.ID); err != nil {
		t.Fatal(err)
	}
	final := tickUntil(t, e, s, victim.ID, func(r domain.Run) bool { return domain.TerminalRunStatus(r.Status) })
	if final.Status != "succeeded" || final.YieldCount != 0 || slices.Contains(runEventTypes(final), domain.RunEventYielded) {
		t.Fatalf("victim yielded for a cancelled run: status=%s yields=%d events=%v", final.Status, final.YieldCount, runEventTypes(final))
	}
}

func TestReprioritizedIssueTriggersYield(t *testing.T) {
	t.Parallel()
	e, s := preemptionEngine(t, "sleep 1")
	victim := startIssueRun(t, e, "two-steps", "issue-normal")
	waitRun(t, s, victim.ID, 5*time.Second, func(r domain.Run) bool { return r.Nodes["a"].Status == "running" })
	if err := s.PutIssue(domain.Issue{ID: "issue-late", ProjectID: "p", Title: "late", Status: "todo", Priority: "low"}); err != nil {
		t.Fatal(err)
	}
	late := startIssueRun(t, e, "one-step", "issue-late")
	e.ResumeInterruptedRuns()
	if got, _ := s.RunState(victim.ID); got.YieldRequestedBy != "" {
		t.Fatal("a low-priority run asked for a yield")
	}
	issue, _ := s.Issue("issue-late")
	issue.Priority = "urgent"
	if err := s.PutIssue(issue); err != nil {
		t.Fatal(err)
	}
	if ids, err := e.ReprioritizeIssue(issue); err != nil || !slices.Equal(ids, []string{late.ID}) {
		t.Fatalf("reprioritized %v, %v", ids, err)
	}
	// ReprioritizeIssue wakes the claim loop; run its pass here.
	e.ResumeInterruptedRuns()
	if got, _ := s.RunState(victim.ID); got.YieldRequestedBy != late.ID {
		t.Fatalf("no yield request after reprioritizing: %q", got.YieldRequestedBy)
	}
	waitRun(t, s, victim.ID, 10*time.Second, func(r domain.Run) bool { return r.Status == "queued" })
	tickUntil(t, e, s, late.ID, func(r domain.Run) bool { return r.Status == "succeeded" })
	tickUntil(t, e, s, victim.ID, func(r domain.Run) bool { return r.Status == "succeeded" })
}

// A runner run that yielded keeps its runner workspace and binding, and the
// next step runs on the same machine over the same files.
func TestYieldedRunnerRunContinuesOnTheSameWorkspace(t *testing.T) {
	t.Parallel()
	e, s := newRecoveryEngine(t)
	runner := domain.Runner{ID: "runner", OwnerUserID: 1, Status: domain.RunnerStatusOnline,
		Runtimes: []domain.RunnerRuntime{{Provider: "terminal", Status: domain.RuntimeStatusOnline}}}
	if err := s.PutRunner(runner); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRunnerRunLimit(runner.ID, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.PutIssue(domain.Issue{ID: "issue-urgent", ProjectID: "p", Title: "urgent", Status: "todo", Priority: "urgent"}); err != nil {
		t.Fatal(err)
	}
	ec := domain.TelemetryContext{ExecutionMode: domain.ExecutionModeRunner, ExecutionRunnerID: runner.ID, RunnerWorkspaceLayout: domain.RunnerWorkspaceLayoutShared}
	run := stoppedSOPForReclaim(t, s, ec, "running", false)
	run.Nodes["work"].Status, run.Nodes["work"].Output = "succeeded", sopIdleFile
	if err := s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	if err := s.TryAcquireRunLease(run.ID, "old-worker", 1, time.Minute); err != nil {
		t.Fatal(err)
	}
	urgentEC := ec
	urgentEC.IssueID = "issue-urgent"
	if err := s.PutRun(domain.Run{ID: "urgent", Status: "running", ExecutionContext: urgentEC}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.RunState("urgent"); got.Status != "queued" {
		t.Fatalf("urgent status = %s", got.Status)
	}
	if ok, err := s.RequestRunYield(run.ID, "urgent"); !ok || err != nil {
		t.Fatalf("request: %v, %v", ok, err)
	}
	if ok, err := s.YieldRunAdmission(run.ID, "old-worker", 1); !ok || err != nil {
		t.Fatalf("yield: %v, %v", ok, err)
	}
	root := filepath.Join(t.TempDir(), "runner-workspace")
	writeSOPIdleFile(t, root)
	queued, _ := s.RunState(run.ID)
	if !slices.Contains(e.liveSandboxRunIDs(), run.ID) {
		t.Fatal("yielded run's workspace is not protected from sweeps")
	}
	e.cleanupWorkspace(queued, time.Now().UTC().Add(24*time.Hour))
	if _, exists := s.RunnerTask("rt-cleanup-" + run.ID); exists {
		t.Fatal("cleanup queued for a yielded run")
	}
	// The urgent run is served elsewhere; the yielded run gets the slot back.
	if cancelled, err := s.CancelQueuedRun("urgent"); !cancelled || err != nil {
		t.Fatalf("cancel urgent: %v, %v", cancelled, err)
	}
	dispatched := 0
	e.SetRunnerDispatchNotify(func(provider string) {
		for _, task := range s.RunnerTasks() {
			if task.RunID != run.ID || task.Status != domain.RunnerTaskQueued || task.NodeID == "" {
				continue
			}
			claimed, ok, err := s.ClaimRunnerTask(runner.ID, []string{provider}, time.Now().UTC(), time.Minute)
			if err != nil || !ok {
				t.Errorf("claim: %v, %v", ok, err)
				return
			}
			dispatched++
			cmd := exec.Command("sh", "-c", claimed.Command)
			cmd.Dir = root
			output, err := cmd.CombinedOutput()
			status, message := domain.RunnerTaskSuccess, ""
			if err != nil {
				status, message = domain.RunnerTaskFailed, err.Error()
			}
			if err := s.CompleteRunnerTask(claimed.ID, runner.ID, status, nil, string(output), message, nil, nil, time.Now().UTC()); err != nil {
				t.Error(err)
			}
		}
	})
	if resumed := e.ResumeInterruptedRuns(); !slices.Contains(resumed, run.ID) {
		t.Fatalf("yielded runner run not resumed: %v", resumed)
	}
	final := assertSOPRestoredAndSucceeded(t, s, run.ID)
	if dispatched != 1 || final.ExecutionContext.ExecutionRunnerID != runner.ID || final.Nodes["work"].Attempt != 1 {
		t.Fatalf("dispatched=%d runner=%s work.attempt=%d", dispatched, final.ExecutionContext.ExecutionRunnerID, final.Nodes["work"].Attempt)
	}
}

// putHeldRun stores a running run of the normal issue holding the platform
// slot, with the given workflow snapshot and node states.
func putHeldRun(t *testing.T, s *repo.Store, id, workflowID string, ec domain.TelemetryContext, repo0 domain.RepositoryContext, nodes map[string]string) domain.Run {
	t.Helper()
	wf, ok := s.Workflow(workflowID)
	if !ok {
		t.Fatalf("workflow %s", workflowID)
	}
	run := domain.Run{ID: id, WorkflowID: wf.ID, WorkflowSnapshot: wf, Status: "running", ExecutionContext: ec, Repository: repo0, Nodes: map[string]*domain.NodeRun{}}
	for node, status := range nodes {
		run.Nodes[node] = &domain.NodeRun{NodeID: node, Status: status}
	}
	if err := s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	got, _ := s.RunState(id)
	if got.Status != "running" || got.AdmissionState != "held" {
		t.Fatalf("%s: status=%s admission=%s", id, got.Status, got.AdmissionState)
	}
	return got
}

// A scheduled LOOP yields like any other while its graph runs; only once the
// graph succeeded and the merge into the integration branch is underway is it
// left alone.
func TestScheduledRunYieldsUntilItIntegrates(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		nodes map[string]string
		want  bool
	}{
		{"mid graph", map[string]string{"a": "succeeded", "b": "pending"}, true},
		{"integrating", map[string]string{"a": "succeeded", "b": "succeeded"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, s := preemptionEngine(t, "true")
			ec := domain.TelemetryContext{ProjectID: "p", IssueID: "issue-normal", ScheduleJobID: "job"}
			repoCtx := domain.RepositoryContext{RepositoryID: "repo", IntegrateBranch: "agentflow/integration", WorkBranch: "feature/x"}
			victim := putHeldRun(t, s, "scheduled", "two-steps", ec, repoCtx, tc.nodes)
			urgent := startIssueRun(t, e, "one-step", "issue-urgent")
			if urgent.Status != "queued" {
				t.Fatalf("urgent status = %s", urgent.Status)
			}
			ok, err := e.offerSlot(repo.YieldCandidate{ID: victim.ID, Status: "running", Rank: victim.PriorityRank}, urgent.ID)
			if err != nil || ok != tc.want {
				t.Fatalf("offerSlot = %v, %v; want %v", ok, err, tc.want)
			}
			if got, _ := s.RunState(victim.ID); (got.YieldRequestedBy == urgent.ID) != tc.want {
				t.Fatalf("yield request = %q", got.YieldRequestedBy)
			}
		})
	}
}
