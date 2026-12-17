package engine

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func runnerRestoreFixture(t *testing.T, timings workspaceRestoreTimings) (*Engine, string) {
	t.Helper()
	worker, controller, id := remoteWorkspaceRestoreFixture(t, "sqlite")
	run, _ := worker.repo.RunState(id)
	run.ExecutionContext.ExecutionMode, run.ExecutionContext.ExecutionRunnerID = domain.ExecutionModeRunner, "slow-runner"
	if err := worker.repo.PutRun(run); err != nil {
		t.Fatal(err)
	}
	controller.restoreTimings = &timings
	return controller, id
}

// A transfer that keeps moving must outlive both the idle bound and the
// workspace-use lease it started with.
func TestBackgroundWorkspaceRestoreOutlivesIdleBoundWhileMakingProgress(t *testing.T) {
	t.Parallel()
	controller, id := runnerRestoreFixture(t, workspaceRestoreTimings{idle: 150 * time.Millisecond, max: 10 * time.Second, renew: 40 * time.Millisecond})
	var firstLease, lastLease time.Time
	controller.WorkspaceCheckpointTransport = func(ctx context.Context, _ domain.Run, req domain.RunnerWorkspaceRequest) (domain.RunnerWorkspaceResponse, error) {
		switch req.Operation {
		case domain.RunnerWorkspaceOperationCheckpointStatus:
			return domain.RunnerWorkspaceResponse{Status: 404, Code: domain.WorkspaceErrorMissing, Error: "missing"}, nil
		case domain.RunnerWorkspaceOperationRestore:
			meta, _ := controller.repo.WorkspaceCheckpoint(id)
			firstLease = *meta.LeaseUntil
			for i := 0; i < 8; i++ {
				select {
				case <-ctx.Done():
					return domain.RunnerWorkspaceResponse{}, ctx.Err()
				case <-time.After(50 * time.Millisecond):
				}
				reportWorkspaceTransferProgress(ctx)
			}
			meta, _ = controller.repo.WorkspaceCheckpoint(id)
			lastLease = *meta.LeaseUntil
			return domain.RunnerWorkspaceResponse{Status: 200}, nil
		}
		return domain.RunnerWorkspaceResponse{}, errors.New("unexpected request: " + req.Operation)
	}
	if _, err := controller.StartWorkspaceRestore(id); err != nil {
		t.Fatal(err)
	}
	if state := awaitWorkspaceRestore(t, controller, id); state.Status != "ready" {
		t.Fatalf("progressing restore was cut short: %+v", state)
	}
	if !lastLease.After(firstLease) {
		t.Fatalf("restore lease was not renewed during the transfer: first=%v last=%v", firstLease, lastLease)
	}
}

func TestBackgroundWorkspaceRestoreStopsWhenTransferStalls(t *testing.T) {
	t.Parallel()
	controller, id := runnerRestoreFixture(t, workspaceRestoreTimings{idle: 120 * time.Millisecond, max: 10 * time.Second, renew: 40 * time.Millisecond})
	controller.WorkspaceCheckpointTransport = func(ctx context.Context, _ domain.Run, req domain.RunnerWorkspaceRequest) (domain.RunnerWorkspaceResponse, error) {
		if req.Operation == domain.RunnerWorkspaceOperationCheckpointStatus {
			return domain.RunnerWorkspaceResponse{Status: 404, Code: domain.WorkspaceErrorMissing, Error: "missing"}, nil
		}
		<-ctx.Done()
		return domain.RunnerWorkspaceResponse{}, ctx.Err()
	}
	if _, err := controller.StartWorkspaceRestore(id); err != nil {
		t.Fatal(err)
	}
	state := awaitWorkspaceRestore(t, controller, id)
	if state.Status != "failed" || !strings.Contains(state.Error, "no progress") {
		t.Fatalf("stalled restore not reported as stalled: %+v", state)
	}
	if meta, _ := controller.repo.WorkspaceCheckpoint(id); meta.LeaseToken != "" {
		t.Fatal("stalled restore kept its workspace lease")
	}
}

// A failed lease write that is not a fence (lock wait, dropped connection)
// must not abort a transfer that is still moving.
func TestBackgroundWorkspaceRestoreSurvivesTransientRenewalError(t *testing.T) {
	t.Parallel()
	controller, id := runnerRestoreFixture(t, workspaceRestoreTimings{idle: 150 * time.Millisecond, max: 10 * time.Second, renew: 30 * time.Millisecond})
	var renewals atomic.Int32
	controller.restoreLeaseRenewer = func(id, token string, now time.Time) error {
		if renewals.Add(1) == 1 {
			return errors.New("Error 1205: Lock wait timeout exceeded")
		}
		return controller.repo.RenewWorkspaceUse(id, token, now)
	}
	controller.WorkspaceCheckpointTransport = func(ctx context.Context, _ domain.Run, req domain.RunnerWorkspaceRequest) (domain.RunnerWorkspaceResponse, error) {
		switch req.Operation {
		case domain.RunnerWorkspaceOperationCheckpointStatus:
			return domain.RunnerWorkspaceResponse{Status: 404, Code: domain.WorkspaceErrorMissing, Error: "missing"}, nil
		case domain.RunnerWorkspaceOperationRestore:
			for i := 0; i < 6; i++ {
				select {
				case <-ctx.Done():
					return domain.RunnerWorkspaceResponse{}, ctx.Err()
				case <-time.After(50 * time.Millisecond):
				}
				reportWorkspaceTransferProgress(ctx)
			}
			return domain.RunnerWorkspaceResponse{Status: 200}, nil
		}
		return domain.RunnerWorkspaceResponse{}, errors.New("unexpected request: " + req.Operation)
	}
	if _, err := controller.StartWorkspaceRestore(id); err != nil {
		t.Fatal(err)
	}
	if state := awaitWorkspaceRestore(t, controller, id); state.Status != "ready" {
		t.Fatalf("transient renewal error aborted the restore: %+v", state)
	}
	if renewals.Load() < 2 {
		t.Fatalf("renewal was not retried after a transient error: %d", renewals.Load())
	}
}

func TestRestoreContextStopsOnceLeaseIsFenced(t *testing.T) {
	t.Parallel()
	controller, id := runnerRestoreFixture(t, workspaceRestoreTimings{idle: time.Second, max: 10 * time.Second, renew: 20 * time.Millisecond})
	ctx, cancel := controller.progressBoundedRestoreContext(id, "token-held-by-nobody")
	defer cancel()
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("restore kept running without a lease")
	}
	if cause := context.Cause(ctx); !errors.Is(cause, repo.ErrWorkspaceInUse) {
		t.Fatalf("unexpected cancellation cause: %v", cause)
	}
}
