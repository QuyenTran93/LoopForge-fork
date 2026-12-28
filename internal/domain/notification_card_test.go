package domain

import "testing"

func TestActionCardStale(t *testing.T) {
	waitingRun := func(status, nodeStatus string, attempt, rework int) Run {
		return Run{Status: status, Nodes: map[string]*NodeRun{"n": {NodeID: "n", Status: nodeStatus, Attempt: attempt, ReworkCount: rework}}}
	}
	card := func(event string) NotificationDelivery {
		return NotificationDelivery{NodeID: "n", EventType: event, Attempt: 1, ReworkCount: 0}
	}
	cases := []struct {
		name string
		run  Run
		card NotificationDelivery
		want bool
	}{
		{"waiting still open", waitingRun("waiting", "waiting_approval", 1, 0), card("waiting"), false},
		{"waiting approved", waitingRun("running", "succeeded", 1, 0), card("waiting"), true},
		{"waiting newer attempt", waitingRun("waiting", "waiting_approval", 2, 0), card("waiting"), true},
		{"waiting rework", waitingRun("waiting", "waiting_approval", 1, 1), card("waiting"), true},
		{"waiting run cancelled", waitingRun("cancelled", "waiting_approval", 1, 0), card("waiting"), true},
		{"waiting node gone", Run{Status: "waiting", Nodes: map[string]*NodeRun{}}, card("waiting"), true},
		{"reminder run no longer accepts approval", waitingRun("queued", "waiting_approval", 1, 0), card(NotificationEventWaitingReminder), true},
		{"failed still failed", waitingRun("failed", "failed", 1, 0), card("failed"), false},
		{"failed retried", waitingRun("running", "running", 1, 0), card("failed"), true},
		{"failed new attempt", waitingRun("failed", "failed", 2, 0), card("failed"), true},
		{"failed run cancelled", waitingRun("cancelled", "failed", 1, 0), card("failed"), true},
		{"succeeded event is not a card", waitingRun("succeeded", "succeeded", 1, 0), card("succeeded"), false},
	}
	for _, tc := range cases {
		if got := ActionCardStale(tc.run, tc.card); got != tc.want {
			t.Errorf("%s: stale = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestResolveActionCardMapsEvents(t *testing.T) {
	user := &RunActor{Kind: RunActorUser, Name: "Alice", Channel: "web"}
	cases := map[string]string{
		"gate.approved":           CardOutcomeApproved,
		"gate.rejected":           CardOutcomeReworked,
		"node.retry_requested":    CardOutcomeRetried,
		"node.passed":             CardOutcomePassed,
		"agent.turns.declined":    CardOutcomeDeclined,
		"run.cancelled":           CardOutcomeCancelled,
		"run.rewound_for_refresh": CardOutcomeRewound,
		"run.succeeded":           CardOutcomeFinished,
		"run.failed":              CardOutcomeFinished,
		"run.paused":              CardOutcomePaused,
		"node.started":            CardOutcomeSuperseded,
	}
	run := Run{ExecutionContext: TelemetryContext{Language: "en"}}
	card := NotificationDelivery{NodeID: "n", EventType: "waiting"}
	for eventType, want := range cases {
		node := "n"
		if eventType[:4] == "run." {
			node = ""
		}
		res := ResolveActionCard(run, card, []RunEvent{{NodeID: node, Type: eventType, Actor: user}})
		if res.Outcome != want {
			t.Errorf("%s: outcome %q, want %q", eventType, res.Outcome, want)
		}
		if res.Language != "en" {
			t.Errorf("%s: language %q", eventType, res.Language)
		}
		if want != CardOutcomeSuperseded && (res.Actor.Kind != RunActorUser || res.Actor.Name != "Alice" || res.EventType != eventType) {
			t.Errorf("%s: actor %+v event %q", eventType, res.Actor, res.EventType)
		}
	}
}

func TestResolveActionCardPicksNewestDecisionOfCardNode(t *testing.T) {
	card := NotificationDelivery{NodeID: "n", EventType: "waiting"}
	events := []RunEvent{
		{NodeID: "n", Type: "gate.approved", Actor: &RunActor{Kind: RunActorUser, Name: "Bob"}},
		{NodeID: "n", Type: "route.decided"},
		{NodeID: "other", Type: "gate.rejected", Actor: &RunActor{Kind: RunActorUser, Name: "Eve"}},
	}
	res := ResolveActionCard(Run{}, card, events)
	if res.Outcome != CardOutcomeApproved || res.Actor.Name != "Bob" {
		t.Fatalf("resolution = %+v", res)
	}
	// No decision event: superseded, by the engine.
	res = ResolveActionCard(Run{}, card, []RunEvent{{NodeID: "n", Type: "node.started"}})
	if res.Outcome != CardOutcomeSuperseded || res.Actor.Kind != RunActorEngine {
		t.Fatalf("fallback = %+v", res)
	}
	// A decision without an actor is the engine's.
	res = ResolveActionCard(Run{}, card, []RunEvent{{Type: "run.cancelled"}})
	if res.Outcome != CardOutcomeCancelled || res.Actor.Kind != RunActorEngine {
		t.Fatalf("engine cancel = %+v", res)
	}
}
