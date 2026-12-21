package engine

import (
	"agentflow/internal/domain"
	"context"
	"strings"
)

// Run actors (docs/plans/2026-12-21-slack-bot-gate-card-sync.md, Q3). A
// caller names who decides with WithActor and calls a …Context operation; the
// operation binds the actor to the run while it runs, and the decision events
// it appends (gate.approved, run.cancelled, …) carry it in RunEvent.Actor.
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

type actorBinding struct{ actor domain.RunActor }

// bindActor attaches the actor of ctx to runID until the returned function
// runs. Without an actor, or inside an operation already bound to the run,
// it does nothing.
func (e *Engine) bindActor(ctx context.Context, runID string) func() {
	actor, ok := actorFrom(ctx)
	if !ok || runID == "" {
		return func() {}
	}
	b := &actorBinding{actor: actor}
	if _, loaded := e.actors.LoadOrStore(runID, b); loaded {
		// A nested operation keeps the outer decider.
		return func() {}
	}
	return func() { e.actors.CompareAndDelete(runID, b) }
}

// boundActor is the actor of the operation in flight on runID, or nil.
func (e *Engine) boundActor(runID string) *domain.RunActor {
	v, ok := e.actors.Load(runID)
	if !ok {
		return nil
	}
	actor := v.(*actorBinding).actor
	return &actor
}

// ApproveContext is Approve attributed to the actor of ctx.
func (e *Engine) ApproveContext(ctx context.Context, runID, nodeID, humanContext string, expected ...NodeExpectation) error {
	defer e.bindActor(ctx, runID)()
	return e.Approve(runID, nodeID, humanContext, expected...)
}

// RejectContext is Reject attributed to the actor of ctx.
func (e *Engine) RejectContext(ctx context.Context, runID string, req domain.RejectRequest, expected ...NodeExpectation) error {
	defer e.bindActor(ctx, runID)()
	return e.Reject(runID, req, expected...)
}

// PassContext is Pass attributed to the actor of ctx.
func (e *Engine) PassContext(ctx context.Context, runID, nodeID, humanContext string, expected ...NodeExpectation) error {
	defer e.bindActor(ctx, runID)()
	return e.Pass(runID, nodeID, humanContext, expected...)
}

// DeclineRetryContext is DeclineRetry attributed to the actor of ctx.
func (e *Engine) DeclineRetryContext(ctx context.Context, runID, nodeID string, expected ...NodeExpectation) error {
	defer e.bindActor(ctx, runID)()
	return e.DeclineRetry(runID, nodeID, expected...)
}

// CancelContext is Cancel attributed to the actor of ctx.
func (e *Engine) CancelContext(ctx context.Context, runID string) error {
	defer e.bindActor(ctx, runID)()
	return e.Cancel(runID)
}

// PauseContext is Pause attributed to the actor of ctx.
func (e *Engine) PauseContext(ctx context.Context, runID string) error {
	defer e.bindActor(ctx, runID)()
	return e.Pause(runID)
}
