package engine

import (
	"context"
	"os"
	"path/filepath"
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

	if err := e.RefreshRunSOPWithContext(ctx, id, RefreshSOPOptions{RewindTo: "vote-route"}); err == nil {
		t.Fatal("rewind succeeded although the workspace could not be restored")
	}
	after, _ := s.Run(id)
	if after.Revision != before.Revision || after.Status != before.Status || after.WorkflowSnapshot.Version != 1 || after.WorkspaceCleanedAt.IsZero() {
		t.Fatalf("failed restore changed run: %+v", after)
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
