package engine

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

// WorkspaceRestoreStatus is durable, so a refresh or another API instance sees
// the same background restore instead of launching a competing transfer.
func (e *Engine) WorkspaceRestoreStatus(id string) (domain.WorkspaceRestoreStatus, error) {
	// Read the lease before the run. A restore clears the run's cleanup mark
	// before releasing its lease, so a released lease is never paired with a
	// stale cleanup mark (which would be reported as "idle" instead of "ready").
	meta, _ := e.repo.WorkspaceCheckpoint(id)
	run, ok := e.repo.RunState(id)
	if !ok {
		return domain.WorkspaceRestoreStatus{}, fmt.Errorf("run not found")
	}
	if sharesWorkspace(run) {
		return e.WorkspaceRestoreStatus(workspaceRunID(run))
	}
	state := domain.WorkspaceRestoreStatus{Status: "idle", StartedAt: meta.RestoreStarted}
	// A restore clears the cleanup mark when it binds the workspace, before its
	// remaining work finishes. Its recorded outcome therefore takes precedence
	// over the binding: a failed or interrupted restore is never "ready".
	switch {
	case meta.RestoreStatus == "restoring" && meta.LeaseUntil != nil && meta.LeaseUntil.After(time.Now()):
		state.Status = "restoring"
	case meta.RestoreStatus == "failed":
		state.Status, state.Error = "failed", meta.RestoreError
	case meta.RestoreStatus == "restoring":
		state.Status, state.Error = "failed", repo.WorkspaceRestoreInterrupted
	case run.WorkspaceCleanedAt.IsZero() || meta.SavedAt == nil:
		state.Status = "ready"
	}
	return state, nil
}

// StartWorkspaceRestore acknowledges promptly. The bounded background operation
// owns its DB lease until restoration and binding acknowledgement have finished;
// closing an HTTP request cannot release it while the Runner is still working.
func (e *Engine) StartWorkspaceRestore(id string) (domain.WorkspaceRestoreStatus, error) {
	run, ok := e.repo.RunState(id)
	if !ok {
		return domain.WorkspaceRestoreStatus{}, fmt.Errorf("run not found")
	}
	if sharesWorkspace(run) {
		return e.StartWorkspaceRestore(workspaceRunID(run))
	}
	state, err := e.WorkspaceRestoreStatus(id)
	if err != nil || state.Status == "restoring" || state.Status == "ready" {
		return state, err
	}
	token, err := e.repo.BeginWorkspaceRestore(id, time.Now().UTC())
	if errors.Is(err, repo.ErrWorkspaceInUse) {
		// Another API may have claimed the restore between our read and claim.
		state, readErr := e.WorkspaceRestoreStatus(id)
		if readErr == nil && (state.Status == "restoring" || state.Status == "ready") {
			return state, nil
		}
	}
	if err != nil {
		return domain.WorkspaceRestoreStatus{}, err
	}
	if token == "" {
		return e.WorkspaceRestoreStatus(id)
	}
	go e.restoreWorkspaceInBackground(id, token)
	return e.WorkspaceRestoreStatus(id)
}

// A large checkpoint can take longer than one workspace-use lease to reach a
// Runner behind a slow link. The background restore therefore renews its lease
// and is bounded by inactivity: it stops once no chunk has moved for idle, or
// after max overall. idle matches the former wall-clock bound, so phases that
// report no progress (contention waits, the inline restore RPC, the Runner's
// commit) get at least as long as before.
type workspaceRestoreTimings struct {
	idle, max, renew time.Duration
}

var defaultWorkspaceRestoreTimings = workspaceRestoreTimings{idle: 10 * time.Minute, max: 2 * time.Hour, renew: time.Minute}

func (e *Engine) renewRestoreLease(id, token string, now time.Time) error {
	if e.restoreLeaseRenewer != nil {
		return e.restoreLeaseRenewer(id, token, now)
	}
	return e.repo.RenewWorkspaceUse(id, token, now)
}

func (e *Engine) workspaceRestoreTimings() workspaceRestoreTimings {
	if e.restoreTimings != nil {
		return *e.restoreTimings
	}
	return defaultWorkspaceRestoreTimings
}

type workspaceTransferProgressKey struct{}

// withWorkspaceTransferProgress lets checkpoint transfers report each chunk
// that moved, so a progress-bounded caller can keep a slow transfer alive.
func withWorkspaceTransferProgress(ctx context.Context, report func()) context.Context {
	return context.WithValue(ctx, workspaceTransferProgressKey{}, report)
}

func reportWorkspaceTransferProgress(ctx context.Context) {
	if report, ok := ctx.Value(workspaceTransferProgressKey{}).(func()); ok {
		report()
	}
}

// progressBoundedRestoreContext cancels once no progress was reported for
// idle, renews the workspace lease every renew interval while it is alive, and
// cancels when another owner fenced the lease. Other renewal errors (a lock
// wait or a dropped connection) are retried on the next tick: the lease still
// has most of its term left, so one failed write must not abort the transfer.
func (e *Engine) progressBoundedRestoreContext(id, token string) (context.Context, context.CancelFunc) {
	timings := e.workspaceRestoreTimings()
	ctx, cancel := context.WithTimeoutCause(context.Background(), timings.max, errWorkspaceRestoreTooLong)
	var mu sync.Mutex
	last := time.Now()
	ctx = withWorkspaceTransferProgress(ctx, func() {
		mu.Lock()
		last = time.Now()
		mu.Unlock()
	})
	watchCtx, stopWatch := context.WithCancelCause(ctx)
	idle := timings.idle
	tick := min(timings.renew, idle/2)
	go func() {
		ticker := time.NewTicker(tick)
		defer ticker.Stop()
		renewedAt := time.Now()
		for {
			select {
			case <-watchCtx.Done():
				return
			case now := <-ticker.C:
				mu.Lock()
				quiet := now.Sub(last)
				mu.Unlock()
				if quiet >= idle {
					stopWatch(errWorkspaceRestoreStalled)
					return
				}
				if now.Sub(renewedAt) >= timings.renew {
					if err := e.renewRestoreLease(id, token, now.UTC()); err != nil {
						if errors.Is(err, repo.ErrWorkspaceInUse) {
							stopWatch(fmt.Errorf("renew workspace restore lease: %w", err))
							return
						}
						log.Printf("renew workspace restore lease %s: %v (retrying)", id, err)
						continue
					}
					renewedAt = now
				}
			}
		}
	}()
	return watchCtx, func() { stopWatch(context.Canceled); cancel() }
}

var (
	errWorkspaceRestoreStalled = errors.New("workspace restore made no progress; retry")
	errWorkspaceRestoreTooLong = errors.New("workspace restore exceeded its maximum duration")
)

func (e *Engine) restoreWorkspaceInBackground(id, token string) {
	ctx, cancel := e.progressBoundedRestoreContext(id, token)
	defer cancel()
	ctx = WithConversationWorkspaceToken(ctx, token, id)
	var err error
	for {
		err = e.EnsureConversationWorkspace(ctx, id, token)
		if !errors.Is(err, repo.ErrWorkspaceInUse) {
			break
		}
		select {
		case <-ctx.Done():
			err = ctx.Err()
		case <-time.After(time.Second):
			continue
		}
		break
	}
	message := ""
	if err != nil {
		if cause := context.Cause(ctx); cause != nil && ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			err = cause
		}
		message = err.Error()
	}
	if finishErr := e.repo.FinishWorkspaceRestore(id, token, time.Now().UTC(), message); finishErr != nil {
		log.Printf("finish workspace restore %s: %v", id, finishErr)
	}
}
