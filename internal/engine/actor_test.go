package engine

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"context"
	"testing"
)

func actorTestRun(id string) domain.Run {
	return domain.Run{ID: id, Status: "waiting", Nodes: map[string]*domain.NodeRun{"gate": {NodeID: "gate", Status: "waiting_approval", Attempt: 1}}}
}

func lastEvent(t *testing.T, store *repo.Store, runID, eventType string) domain.RunEvent {
	t.Helper()
	run, ok := store.RunState(runID)
	if !ok {
		t.Fatal("run missing")
	}
	for i := len(run.Events) - 1; i >= 0; i-- {
		if run.Events[i].Type == eventType {
			return run.Events[i]
		}
	}
	t.Fatalf("no %s event in %+v", eventType, run.Events)
	return domain.RunEvent{}
}

func TestApproveContextStampsActorOnDecisionEvent(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	e := New(store, nil)
	if err := store.PutRun(actorTestRun("run-actor")); err != nil {
		t.Fatal(err)
	}
	actor := domain.RunActor{Kind: domain.RunActorUser, UserID: 7, Name: "Alice", Channel: "web"}
	if err := e.ApproveContext(WithActor(context.Background(), actor), "run-actor", "gate", ""); err != nil {
		t.Fatal(err)
	}
	ev := lastEvent(t, store, "run-actor", "gate.approved")
	if ev.Actor == nil || *ev.Actor != actor {
		t.Fatalf("actor = %+v", ev.Actor)
	}
}

func TestOldSignatureLeavesEngineActor(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	e := New(store, nil)
	if err := store.PutRun(actorTestRun("run-engine")); err != nil {
		t.Fatal(err)
	}
	if err := e.Approve("run-engine", "gate", ""); err != nil {
		t.Fatal(err)
	}
	if ev := lastEvent(t, store, "run-engine", "gate.approved"); ev.Actor != nil {
		t.Fatalf("actor = %+v, want none (engine)", ev.Actor)
	}
}

func TestCancelContextStampsRunCancelled(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	e := New(store, nil)
	if err := store.PutRun(actorTestRun("run-cancel")); err != nil {
		t.Fatal(err)
	}
	actor := domain.RunActor{Kind: domain.RunActorAutomation, SourceType: "schedule_job", SourceID: "job-1", Name: "Nightly"}
	if err := e.CancelContext(WithActor(context.Background(), actor), "run-cancel"); err != nil {
		t.Fatal(err)
	}
	ev := lastEvent(t, store, "run-cancel", "run.cancelled")
	if ev.Actor == nil || ev.Actor.Kind != domain.RunActorAutomation || ev.Actor.Name != "Nightly" {
		t.Fatalf("actor = %+v", ev.Actor)
	}
}

// The actor belongs to the operation that writes the event, not to the run:
// another write on the same run (an engine decision, or a second operation
// without an actor) never inherits it.
func TestDecisionEventActorIsPerOperation(t *testing.T) {
	e := &Engine{}
	run := actorTestRun("r")
	alice := domain.RunActor{Kind: domain.RunActorUser, Name: "Alice", Channel: "web"}
	e.decisionEvent(&run, &alice, "gate", "gate.approved", "approved")
	e.decisionEvent(&run, nil, "", "run.failed", "engine")
	e.event(&run, "", "run.succeeded", "engine")
	alice.Name = "changed"
	if got := run.Events[0].Actor; got == nil || got.Name != "Alice" {
		t.Fatalf("operation actor = %+v", got)
	}
	if run.Events[1].Actor != nil || run.Events[2].Actor != nil {
		t.Fatalf("engine events inherited an actor: %+v %+v", run.Events[1].Actor, run.Events[2].Actor)
	}
	if got := actorOf(WithActor(context.Background(), domain.RunActor{})); got != nil {
		t.Fatalf("empty actor = %+v", got)
	}
	if got := actorOf(context.Background()); got != nil {
		t.Fatalf("no actor = %+v", got)
	}
}

// An engine decision after an attributed operation on the same run stays the
// engine's.
func TestEngineDecisionAfterContextOperationHasNoActor(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	e := New(store, nil)
	if err := store.PutRun(actorTestRun("run-mixed")); err != nil {
		t.Fatal(err)
	}
	bob := domain.RunActor{Kind: domain.RunActorUser, Name: "Bob", Channel: "im"}
	if err := e.RejectContext(WithActor(context.Background(), bob), "run-mixed", domain.RejectRequest{NodeID: "gate", TargetID: "gate", Reason: "redo"}); err != nil {
		t.Fatal(err)
	}
	if ev := lastEvent(t, store, "run-mixed", "gate.rejected"); ev.Actor == nil || ev.Actor.Name != "Bob" {
		t.Fatalf("reject actor = %+v", ev.Actor)
	}
	e.forceTerminate("run-mixed", "cancelled", "engine stop")
	if ev := lastEvent(t, store, "run-mixed", "run.cancelled"); ev.Actor != nil {
		t.Fatalf("engine cancel actor = %+v", ev.Actor)
	}
}

// A cancel/pause the scheduler (or another instance) settles later keeps the
// requester recorded by the request, not the engine (review F6).
func TestSchedulerSettledControlKeepsRequester(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	e := New(store, nil)
	actor := domain.RunActor{Kind: domain.RunActorUser, UserID: 7, Name: "Alice", Channel: "web"}
	running := func(id string) domain.Run {
		return domain.Run{ID: id, Status: "running", Nodes: map[string]*domain.NodeRun{"work": {NodeID: "work", Status: "running", Attempt: 1}}}
	}

	if err := store.PutRun(running("run-sched-cancel")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RequestRunCancelBy("run-sched-cancel", &actor); err != nil {
		t.Fatal(err)
	}
	e.settleOrphan("run-sched-cancel", "Run was force-terminated")
	if ev := lastEvent(t, store, "run-sched-cancel", "run.cancelled"); ev.Actor == nil || *ev.Actor != actor {
		t.Fatalf("cancel actor = %+v, want %+v", ev.Actor, actor)
	}

	if err := store.PutRun(running("run-sched-pause")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RequestRunPauseBy("run-sched-pause", &actor); err != nil {
		t.Fatal(err)
	}
	e.pauseAt("run-sched-pause", 0, "Run paused by the user")
	if ev := lastEvent(t, store, "run-sched-pause", "run.paused"); ev.Actor == nil || *ev.Actor != actor {
		t.Fatalf("pause actor = %+v, want %+v", ev.Actor, actor)
	}

	// A later request without an actor overwrites the stored requester.
	if err := store.PutRun(running("run-sched-engine")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RequestRunCancelBy("run-sched-engine", &actor); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RequestRunCancel("run-sched-engine"); err != nil {
		t.Fatal(err)
	}
	e.settleOrphan("run-sched-engine", "Run was force-terminated")
	if ev := lastEvent(t, store, "run-sched-engine", "run.cancelled"); ev.Actor != nil {
		t.Fatalf("actor = %+v, want none (engine)", ev.Actor)
	}
}
