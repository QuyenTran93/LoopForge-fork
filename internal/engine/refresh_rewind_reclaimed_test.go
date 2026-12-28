package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"agentflow/internal/apperr"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

// reclaimedRewindRun stores the incident run with a reclaimed workspace. With
// saved, the workspace (holding retained.txt) is archived as a checkpoint
// first. The returned token is the still-open workspace use when keepLease is
// set, otherwise the use is already finished.
func reclaimedRewindRun(t *testing.T, e *Engine, s *repo.Store, run domain.Run, saved, keepLease bool) string {
	t.Helper()
	if err := s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	token := ""
	if saved {
		var err error
		token, err = e.BeginConversationWorkspaceUse(run.ID)
		if err != nil {
			t.Fatal(err)
		}
		root := e.RunWorkspace(run.ID)
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "retained.txt"), []byte("saved work"), 0o600); err != nil {
			t.Fatal(err)
		}
		archive, err := runtime.CreateWorkspaceCheckpoint(root)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SaveWorkspaceCheckpoint(run.ID, token, time.Now().UTC(), archive); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(root); err != nil {
			t.Fatal(err)
		}
		if !keepLease {
			if err := s.FinishWorkspaceUse(run.ID, token, time.Now().UTC(), nil, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	current, _ := s.RunState(run.ID)
	current.WorkspaceCleanedAt = time.Now().UTC()
	if err := s.PutRun(current); err != nil {
		t.Fatal(err)
	}
	return token
}

// A reclaimed run with a saved checkpoint offers the rewind in the preview and
// in the plain-refresh 409, and the rewind restores the workspace before it
// resets the nodes and swaps the graph.
func TestRefreshSOPRewindRestoresReclaimedWorkspaceFromCheckpoint(t *testing.T) {
	t.Parallel()
	wf := incidentWorkflow("rewind-reclaimed-saved")
	latest := incidentLatest(wf)
	e, s := newRewindFixture(t, wf, incidentRun("run-rewind-reclaimed-saved", wf), latest)
	id := "run-rewind-reclaimed-saved"
	reclaimedRewindRun(t, e, s, incidentRun(id, wf), true, false)

	p, err := e.RefreshSOPPreview(id)
	if err != nil || p.Code != "routing_decision" || p.RewindUnavailable != "" || p.DefaultRewindTo != "vote-route" || len(p.RewindCandidates) == 0 {
		t.Fatalf("reclaimed preview with checkpoint = %+v, %v", p, err)
	}
	plain := e.RefreshRunSOP(id)
	ae, ok := apperr.As(plain)
	if !ok || ae.Fields["code"] != "routing_decision" || ae.Fields["defaultRewindTo"] != "vote-route" || ae.Fields["rewindUnavailable"] != nil {
		t.Fatalf("reclaimed plain refresh error = %#v", plain)
	}

	if err := e.RefreshRunSOPWithContext(context.Background(), id, RefreshSOPOptions{RewindTo: "vote-route", Reason: "pick the new CI"}); err != nil {
		t.Fatalf("rewind on reclaimed run: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(e.RunWorkspace(id), "retained.txt"))
	if err != nil || string(body) != "saved work" {
		t.Fatalf("workspace not restored: %q %v", body, err)
	}
	after, _ := s.Run(id)
	if !after.WorkspaceCleanedAt.IsZero() {
		t.Fatal("rewind left the cleanup marker set")
	}
	if after.Status != "running" || after.WorkflowSnapshot.Version != 2 || after.Nodes["vote-route"].Status != "pending" || after.Nodes["vote-route"].RouteDecision != nil || after.Nodes["spec"].Status != "succeeded" {
		t.Fatalf("rewound run = status %s version %d nodes %+v", after.Status, after.WorkflowSnapshot.Version, after.Nodes)
	}
}

// Without a saved checkpoint nothing can bring the workspace back, so the
// rewind stays unavailable, exactly like a retry of a reclaimed run.
func TestRefreshSOPRewindReclaimedWithoutCheckpointStaysUnavailable(t *testing.T) {
	t.Parallel()
	wf := incidentWorkflow("rewind-reclaimed-none")
	e, s := newRewindFixture(t, wf, incidentRun("run-rewind-reclaimed-none", wf), incidentLatest(wf))
	id := "run-rewind-reclaimed-none"
	reclaimedRewindRun(t, e, s, incidentRun(id, wf), false, false)

	if p, err := e.RefreshSOPPreview(id); err != nil || len(p.RewindCandidates) != 0 || p.RewindUnavailable == "" {
		t.Fatalf("preview without checkpoint = %+v, %v", p, err)
	}
	assertRewindRejected(t, e, s, id, "vote-route", "no saved checkpoint")
	if err := e.RefreshRunSOPWith(id, RefreshSOPOptions{RewindTo: "vote-route"}); err == nil {
		t.Fatal("rewind without checkpoint succeeded")
	} else if ae, ok := apperr.As(err); !ok || ae.Kind != apperr.Conflict || ae.Fields["code"] != "workspace_reclaimed" {
		t.Fatalf("rewind without checkpoint error = %#v", err)
	}
	if after, _ := s.Run(id); after.WorkspaceCleanedAt.IsZero() {
		t.Fatal("refused rewind cleared the cleanup marker")
	}
}

// A restore that fails happens before any node is reset, so the run, its
// graph and its cleanup marker stay exactly as they were.
func TestRefreshSOPRewindRestoreFailureLeavesRunUnchanged(t *testing.T) {
	t.Parallel()
	wf := incidentWorkflow("rewind-reclaimed-busy")
	e, s := newRewindFixture(t, wf, incidentRun("run-rewind-reclaimed-busy", wf), incidentLatest(wf))
	id := "run-rewind-reclaimed-busy"
	// Another user still holds the workspace lease, and the caller gives up.
	token := reclaimedRewindRun(t, e, s, incidentRun(id, wf), true, true)
	t.Cleanup(func() { _ = s.FinishWorkspaceUse(id, token, time.Now().UTC(), nil, "") })
	before, _ := s.Run(id)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := e.RefreshRunSOPWithContext(ctx, id, RefreshSOPOptions{RewindTo: "vote-route"})
	if err == nil {
		t.Fatal("rewind succeeded although the workspace could not be restored")
	}
	// A busy workspace is transient: the client is told to retry, and no
	// restore failure is recorded on the run (retries must not pile them up).
	if ae, ok := apperr.As(err); !ok || ae.Kind != apperr.Conflict || ae.Fields["code"] != domain.WorkspaceErrorBusy || ae.Fields["retryAfterMs"] == nil {
		t.Fatalf("busy restore error = %#v", err)
	}
	after, _ := s.Run(id)
	if after.Revision != before.Revision || after.Status != before.Status || after.WorkflowSnapshot.Version != 1 || after.WorkspaceCleanedAt.IsZero() {
		t.Fatalf("failed restore changed run: %+v", after)
	}
	if hasRunEvent(after, "run.refresh_restore_failed") || hasRunEvent(after, "run.rewound_for_refresh") || hasRunEvent(after, "run.workflow_refreshed") {
		t.Fatalf("failed restore events = %+v", after.Events)
	}
	for nodeID, nr := range before.Nodes {
		got := after.Nodes[nodeID]
		if got == nil || got.Status != nr.Status || got.ReworkCount != nr.ReworkCount || (nr.RouteDecision != nil) != (got.RouteDecision != nil) {
			t.Fatalf("failed restore changed node %s: %+v", nodeID, got)
		}
	}
	if _, err := os.Stat(filepath.Join(e.RunWorkspace(id), "retained.txt")); !os.IsNotExist(err) {
		t.Fatalf("failed restore left files behind: %v", err)
	}
}

// A reclaimed run that would only queue must still be restored synchronously:
// deferring the restore to admission would let it fail after the rewind had
// already reset nodes and swapped the LOOP.
func TestRefreshSOPRewindRestoresReclaimedWorkspaceEvenWhenQueued(t *testing.T) {
	t.Parallel()
	wf := incidentWorkflow("rewind-reclaimed-queued")
	ec := domain.TelemetryContext{ProjectID: "rewind-queued", ExecutionMode: domain.ExecutionModeCloud}
	run := incidentRun("run-rewind-reclaimed-queued", wf)
	run.ExecutionContext = ec
	e, s := newRewindFixture(t, wf, run, incidentLatest(wf))
	id := run.ID
	reclaimedRewindRun(t, e, s, run, true, false)
	if released, err := s.ReleaseCleanedRunAdmission(id, ""); err != nil || !released {
		t.Fatalf("release admission: %v, %v", released, err)
	}
	putSOPSlotHolders(t, s, ec, repo.ProjectRunLimit)
	if current, _ := s.RunState(id); !e.ShouldDeferRestoreUntilAdmitted(current) {
		t.Fatal("fixture run would not queue; the test needs a full bucket")
	}

	if err := e.RefreshRunSOPWithContext(context.Background(), id, RefreshSOPOptions{RewindTo: "vote-route"}); err != nil {
		t.Fatalf("rewind on queued reclaimed run: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(e.RunWorkspace(id), "retained.txt"))
	if err != nil || string(body) != "saved work" {
		t.Fatalf("workspace not restored before the rewind was saved: %q %v", body, err)
	}
	after, _ := s.RunState(id)
	if !after.WorkspaceCleanedAt.IsZero() || after.WorkflowSnapshot.Version != 2 || after.Nodes["vote-route"].Status != "pending" {
		t.Fatalf("queued rewind = status %s cleaned %v version %d", after.Status, after.WorkspaceCleanedAt, after.WorkflowSnapshot.Version)
	}
}

// gatedRefreshRestore makes the rewind's checkpoint restore wait until the
// test releases it, then performs the real restore. started is closed when
// the restore begins; the context the restore saw is reported on seen.
func gatedRefreshRestore(e *Engine) (started <-chan struct{}, release func(), seen <-chan error) {
	startedCh, releaseCh, seenCh := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	var once sync.Once
	e.refreshRestoreHook = func(ctx context.Context, run domain.Run) error {
		close(startedCh)
		<-releaseCh
		seenCh <- ctx.Err()
		return e.restoreCheckpointBeforeExecution(ctx, run)
	}
	return startedCh, func() { once.Do(func() { close(releaseCh) }) }, seenCh
}

// The incident: the MCP client gives up after 60s and cancels the request
// while a multi-repository restore is still running. The restore must not
// follow the caller's cancellation; the rewind completes on the latest LOOP.
func TestRefreshSOPRewindRestoreSurvivesCallerCancellation(t *testing.T) {
	t.Parallel()
	wf := incidentWorkflow("rewind-reclaimed-cancel")
	e, s := newRewindFixture(t, wf, incidentRun("run-rewind-reclaimed-cancel", wf), incidentLatest(wf))
	id := "run-rewind-reclaimed-cancel"
	reclaimedRewindRun(t, e, s, incidentRun(id, wf), true, false)
	started, release, seen := gatedRefreshRestore(e)
	t.Cleanup(release)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.RefreshRunSOPWithContext(ctx, id, RefreshSOPOptions{RewindTo: "vote-route"}) }()
	<-started
	cancel() // the client disconnects mid-restore
	release()

	if err := <-done; err != nil {
		t.Fatalf("rewind after caller cancellation: %v", err)
	}
	if err := <-seen; err != nil {
		t.Fatalf("restore saw the caller's cancellation: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(e.RunWorkspace(id), "retained.txt"))
	if err != nil || string(body) != "saved work" {
		t.Fatalf("workspace not restored: %q %v", body, err)
	}
	after, _ := s.Run(id)
	if !after.WorkspaceCleanedAt.IsZero() || after.Status != "running" || after.WorkflowSnapshot.Version != 2 || after.Nodes["vote-route"].Status != "pending" {
		t.Fatalf("rewound run = status %s cleaned %v version %d", after.Status, after.WorkspaceCleanedAt, after.WorkflowSnapshot.Version)
	}
	if !hasRunEvent(after, "run.rewound_for_refresh") || !hasRunEvent(after, "run.workflow_refreshed") {
		t.Fatalf("rewind events missing: %+v", after.Events)
	}
}

// A long restore runs without stateMu, so control operations on other runs
// (which take stateMu) proceed while it is in progress.
func TestRefreshSOPRewindRestoreDoesNotHoldStateLock(t *testing.T) {
	t.Parallel()
	wf := incidentWorkflow("rewind-reclaimed-unlocked")
	e, s := newRewindFixture(t, wf, incidentRun("run-rewind-reclaimed-unlocked", wf), incidentLatest(wf))
	id, other := "run-rewind-reclaimed-unlocked", "run-rewind-reclaimed-other"
	reclaimedRewindRun(t, e, s, incidentRun(id, wf), true, false)
	if err := s.PutRun(incidentRun(other, wf)); err != nil {
		t.Fatal(err)
	}
	started, release, _ := gatedRefreshRestore(e)
	t.Cleanup(release)

	done := make(chan error, 1)
	go func() { done <- e.RefreshRunSOPWith(id, RefreshSOPOptions{RewindTo: "vote-route"}) }()
	<-started

	otherDone := make(chan error, 1)
	go func() { otherDone <- e.RefreshRunSOP(other) }()
	select {
	case err := <-otherDone:
		if ae, ok := apperr.As(err); !ok || ae.Fields["code"] != "routing_decision" {
			t.Fatalf("other run refresh = %#v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an operation on another run was blocked by the restore")
	}
	if !e.stateMu.TryLock() {
		t.Fatal("stateMu is held during the restore")
	}
	e.stateMu.Unlock()

	release()
	if err := <-done; err != nil {
		t.Fatalf("rewind: %v", err)
	}
	if after, _ := s.Run(id); after.WorkflowSnapshot.Version != 2 {
		t.Fatalf("rewind did not update the LOOP: version %d", after.WorkflowSnapshot.Version)
	}
}

// The run is re-read and re-checked after the unlocked restore: when it
// started running meanwhile, the rewind is refused and nothing is reset.
func TestRefreshSOPRewindRechecksRunAfterRestore(t *testing.T) {
	t.Parallel()
	wf := incidentWorkflow("rewind-reclaimed-recheck")
	e, s := newRewindFixture(t, wf, incidentRun("run-rewind-reclaimed-recheck", wf), incidentLatest(wf))
	id := "run-rewind-reclaimed-recheck"
	reclaimedRewindRun(t, e, s, incidentRun(id, wf), true, false)
	started, release, _ := gatedRefreshRestore(e)
	t.Cleanup(release)

	done := make(chan error, 1)
	go func() { done <- e.RefreshRunSOPWith(id, RefreshSOPOptions{RewindTo: "vote-route"}) }()
	<-started
	current, _ := s.RunState(id)
	current.Status = "running"
	if err := s.PutRun(current); err != nil {
		t.Fatal(err)
	}
	release()

	if err := <-done; err == nil {
		t.Fatal("rewind succeeded although the run started running during the restore")
	}
	after, _ := s.Run(id)
	if after.WorkflowSnapshot.Version != 1 || after.Nodes["vote-route"].Status != "succeeded" || after.Nodes["vote-route"].RouteDecision == nil || hasRunEvent(after, "run.rewound_for_refresh") {
		t.Fatalf("refused rewind changed the run: version %d node %+v", after.WorkflowSnapshot.Version, after.Nodes["vote-route"])
	}
}

// A restore error is reported with its own code and recorded on the run; the
// nodes and LOOP stay as they were.
func TestRefreshSOPRewindRestoreErrorIsReported(t *testing.T) {
	t.Parallel()
	wf := incidentWorkflow("rewind-reclaimed-error")
	e, s := newRewindFixture(t, wf, incidentRun("run-rewind-reclaimed-error", wf), incidentLatest(wf))
	id := "run-rewind-reclaimed-error"
	reclaimedRewindRun(t, e, s, incidentRun(id, wf), true, false)
	e.refreshRestoreHook = func(context.Context, domain.Run) error { return errors.New("runner dev-chicken unreachable") }

	err := e.RefreshRunSOPWith(id, RefreshSOPOptions{RewindTo: "vote-route"})
	if ae, ok := apperr.As(err); !ok || ae.Kind != apperr.Conflict || ae.Fields["code"] != "workspace_restore_failed" {
		t.Fatalf("restore error = %#v", err)
	}
	after, _ := s.Run(id)
	if after.Status != "waiting" || after.WorkflowSnapshot.Version != 1 || after.WorkspaceCleanedAt.IsZero() || after.Nodes["vote-route"].RouteDecision == nil {
		t.Fatalf("failed restore changed the run: %+v", after)
	}
	if !hasRunEvent(after, "run.refresh_restore_failed") {
		t.Fatalf("restore failure not recorded: %+v", after.Events)
	}
}

// The workspace is reclaimed again while the restore runs: no restore failed,
// so the refusal has its own code, and nothing is reset.
func TestRefreshSOPRewindReclaimedAgainDuringRestore(t *testing.T) {
	t.Parallel()
	wf := incidentWorkflow("rewind-reclaimed-again")
	e, s := newRewindFixture(t, wf, incidentRun("run-rewind-reclaimed-again", wf), incidentLatest(wf))
	id := "run-rewind-reclaimed-again"
	reclaimedRewindRun(t, e, s, incidentRun(id, wf), true, false)
	e.refreshRestoreHook = func(ctx context.Context, run domain.Run) error {
		if err := e.restoreCheckpointBeforeExecution(ctx, run); err != nil {
			return err
		}
		current, _ := s.RunState(id)
		current.WorkspaceCleanedAt = run.WorkspaceCleanedAt.Add(time.Minute)
		return s.PutRun(current)
	}

	err := e.RefreshRunSOPWith(id, RefreshSOPOptions{RewindTo: "vote-route"})
	if ae, ok := apperr.As(err); !ok || ae.Kind != apperr.Conflict || ae.Fields["code"] != "workspace_reclaimed_during_refresh" {
		t.Fatalf("reclaim race error = %#v", err)
	}
	after, _ := s.Run(id)
	if after.WorkflowSnapshot.Version != 1 || after.WorkspaceCleanedAt.IsZero() || after.Nodes["vote-route"].RouteDecision == nil || hasRunEvent(after, "run.refresh_restore_failed") {
		t.Fatalf("reclaim race changed the run: %+v", after)
	}
}

type closeCountingSandbox struct {
	stubWorkspaceSandbox
	closed chan struct{}
	once   *sync.Once
}

func (s closeCountingSandbox) Close(context.Context) error {
	s.once.Do(func() { close(s.closed) })
	return nil
}

// When the cleanup marker is cleared by someone else during the unlocked
// restore, the stale sandbox handle is still dropped, as it was when the
// restore ran under one stateMu hold.
func TestRefreshSOPRewindDropsStaleSandboxWhenMarkerClearedDuringRestore(t *testing.T) {
	t.Parallel()
	wf := incidentWorkflow("rewind-reclaimed-stale")
	e, s := newRewindFixture(t, wf, incidentRun("run-rewind-reclaimed-stale", wf), incidentLatest(wf))
	id := "run-rewind-reclaimed-stale"
	reclaimedRewindRun(t, e, s, incidentRun(id, wf), true, false)
	stale := closeCountingSandbox{stubWorkspaceSandbox: stubWorkspaceSandbox{workspace: e.RunWorkspace(id)}, closed: make(chan struct{}), once: &sync.Once{}}
	e.runEnvMu.Lock()
	e.runEnvs[id] = &runEnvironment{sandbox: stale}
	e.runEnvMu.Unlock()
	e.refreshRestoreHook = func(ctx context.Context, run domain.Run) error {
		if err := e.restoreCheckpointBeforeExecution(ctx, run); err != nil {
			return err
		}
		if err := s.ResetRunWorkspaceCleanup(id); err != nil {
			return err
		}
		// Execution is switched on only now so the preflight stays simple;
		// the locked phase then drops the sandbox like on a live instance.
		e.mu.Lock()
		e.executeRuns = true
		e.mu.Unlock()
		return nil
	}

	if err := e.RefreshRunSOPWith(id, RefreshSOPOptions{RewindTo: "vote-route"}); err != nil {
		t.Fatalf("rewind: %v", err)
	}
	select {
	case <-stale.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("stale sandbox survived the rewind restore")
	}
	if after, _ := s.Run(id); after.WorkflowSnapshot.Version != 2 {
		t.Fatalf("rewind did not update the LOOP: version %d", after.WorkflowSnapshot.Version)
	}
}

// A restore that borrows the caller's workspace lease must not outlive it, so
// it keeps following the caller's cancellation; a restore taking its own lease
// ignores it.
func TestDetachedWorkspaceRestoreContextFollowsBorrowedLease(t *testing.T) {
	t.Parallel()
	wf := incidentWorkflow("rewind-reclaimed-lease")
	e, s := newRewindFixture(t, wf, incidentRun("run-rewind-reclaimed-lease", wf), incidentLatest(wf))
	id := "run-rewind-reclaimed-lease"
	token := reclaimedRewindRun(t, e, s, incidentRun(id, wf), true, true)
	t.Cleanup(func() { _ = s.FinishWorkspaceUse(id, token, time.Now().UTC(), nil, "") })

	caller, cancel := context.WithCancel(context.Background())
	owned, cancelOwned := e.DetachedWorkspaceRestoreContext(caller, id, time.Minute)
	defer cancelOwned()
	borrowed, cancelBorrowed := e.DetachedWorkspaceRestoreContext(WithConversationWorkspaceToken(caller, token, id), id, time.Minute)
	defer cancelBorrowed()
	other, cancelOther := e.DetachedWorkspaceRestoreContext(WithConversationWorkspaceToken(caller, token, "another-run"), id, time.Minute)
	defer cancelOther()
	cancel()

	if !errors.Is(borrowed.Err(), context.Canceled) {
		t.Fatalf("restore on a borrowed lease ignored the caller's cancellation: %v", borrowed.Err())
	}
	if ConversationWorkspaceToken(borrowed, id) != token {
		t.Fatal("borrowed lease lost from the restore context")
	}
	if owned.Err() != nil || other.Err() != nil {
		t.Fatalf("restore taking its own lease followed the caller: %v / %v", owned.Err(), other.Err())
	}
	if _, ok := owned.Deadline(); !ok {
		t.Fatal("detached restore has no bound of its own")
	}
}
