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
	if _, bound := e.actors.Load("run-actor"); bound {
		t.Fatal("actor binding leaked after the operation")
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

func TestBindActorNestedKeepsOuterAndIgnoresEmpty(t *testing.T) {
	e := &Engine{}
	if got := e.boundActor("r"); got != nil {
		t.Fatalf("unbound = %+v", got)
	}
	release := e.bindActor(context.Background(), "r")
	release()
	if got := e.boundActor("r"); got != nil {
		t.Fatal("empty context bound an actor")
	}
	outer := e.bindActor(WithActor(context.Background(), domain.RunActor{Kind: domain.RunActorUser, Name: "outer"}), "r")
	inner := e.bindActor(WithActor(context.Background(), domain.RunActor{Kind: domain.RunActorUser, Name: "inner"}), "r")
	inner()
	if got := e.boundActor("r"); got == nil || got.Name != "outer" {
		t.Fatalf("nested = %+v", got)
	}
	outer()
	if got := e.boundActor("r"); got != nil {
		t.Fatalf("after release = %+v", got)
	}
	if ctx := WithActor(context.Background(), domain.RunActor{}); ctx != context.Background() {
		if _, ok := actorFrom(ctx); ok {
			t.Fatal("empty actor stored")
		}
	}
}
