package engine

import (
	"agentflow/internal/domain"
	"context"
	"strings"
)

// Run actors (docs/plans/2026-12-21-slack-bot-gate-card-sync.md, Q3). A
// caller names who decides with WithActor and calls a …Context operation; the
// operation passes the actor down to the decision events it appends itself
// (gate.approved, run.cancelled, …), which carry it in RunEvent.Actor.
// Operations without a context (the old signatures) and decisions the engine
// makes by itself (preemption, recovery, closed issues) leave the actor empty,
// which readers treat as the engine.

type actorKey struct{}

// WithActor returns ctx carrying the decider of the next run operation.
func WithActor(ctx context.Context, actor domain.RunActor) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	actor.Kind = strings.TrimSpace(actor.Kind)
	if actor.Kind == "" {
		return ctx
	}
	return context.WithValue(ctx, actorKey{}, actor)
}

// actorFrom reports the actor carried by ctx.
func actorFrom(ctx context.Context) (domain.RunActor, bool) {
	if ctx == nil {
		return domain.RunActor{}, false
	}
	actor, ok := ctx.Value(actorKey{}).(domain.RunActor)
	return actor, ok && actor.Kind != ""
}

// actorOf is the actor of ctx, or nil when the engine decides.
func actorOf(ctx context.Context) *domain.RunActor {
	actor, ok := actorFrom(ctx)
	if !ok {
		return nil
	}
	return &actor
}

// decisionEvent appends a run event attributed to actor (nil: the engine).
// The actor travels with the operation that writes the event, never with the
// run, so a concurrent decision on the same run keeps its own decider.
func (e *Engine) decisionEvent(r *domain.Run, actor *domain.RunActor, nodeID, t, msg string) {
	e.event(r, nodeID, t, msg)
	if actor != nil && actor.Kind != "" {
		a := *actor
		r.Events[len(r.Events)-1].Actor = &a
	}
}

// controlActor is actor, or else the recorded requester of the cancel/pause
// r is settling, so a request finished later by the scheduler or another
// instance keeps its decider.
func controlActor(actor *domain.RunActor, r *domain.Run) *domain.RunActor {
	if actor != nil || r == nil || (!r.CancelRequested && !r.PauseRequested) || r.ControlActor == nil {
		return actor
	}
	a := *r.ControlActor
	return &a
}

// ApproveContext is Approve attributed to the actor of ctx.
func (e *Engine) ApproveContext(ctx context.Context, runID, nodeID, humanContext string, expected ...NodeExpectation) error {
	return e.approve(actorOf(ctx), runID, nodeID, humanContext, expected...)
}

// RejectContext is Reject attributed to the actor of ctx.
func (e *Engine) RejectContext(ctx context.Context, runID string, req domain.RejectRequest, expected ...NodeExpectation) error {
	return e.reject(runID, req, false, actorOf(ctx), expected...)
}

// PassContext is Pass attributed to the actor of ctx.
func (e *Engine) PassContext(ctx context.Context, runID, nodeID, humanContext string, expected ...NodeExpectation) error {
	return e.passAndResumeParent(actorOf(ctx), runID, nodeID, humanContext, expected...)
}

// DeclineRetryContext is DeclineRetry attributed to the actor of ctx.
func (e *Engine) DeclineRetryContext(ctx context.Context, runID, nodeID string, expected ...NodeExpectation) error {
	return e.declineRetry(actorOf(ctx), runID, nodeID, expected...)
}

// CancelContext is Cancel attributed to the actor of ctx.
func (e *Engine) CancelContext(ctx context.Context, runID string) error {
	return e.cancel(actorOf(ctx), runID)
}

// PauseContext is Pause attributed to the actor of ctx.
func (e *Engine) PauseContext(ctx context.Context, runID string) error {
	return e.pause(actorOf(ctx), runID)
}
