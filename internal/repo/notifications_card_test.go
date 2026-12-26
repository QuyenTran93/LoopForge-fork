package repo

import (
	"agentflow/internal/domain"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"
)

func cardTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func cardTestRun(id, status, nodeStatus string) domain.Run {
	return domain.Run{ID: id, Status: status, ExecutionContext: domain.TelemetryContext{Language: "en"},
		Nodes: map[string]*domain.NodeRun{"gate": {NodeID: "gate", Status: nodeStatus, Attempt: 1}}}
}

func openCard(t *testing.T, s *Store, id, runID string) {
	t.Helper()
	now := time.Now().UTC()
	if err := s.CreateNotificationDelivery(domain.NotificationDelivery{
		ID: id, ProjectID: "p", BotID: "bot", RunID: runID, NodeID: "gate", EventType: "waiting", Attempt: 1,
		Status: "sent", PlatformMessageID: "m-" + id, TargetID: "chan", CardState: domain.CardStateOpen, CreatedAt: now, NextAttemptAt: now,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPersistRunQueuesStaleCardWithResolution(t *testing.T) {
	s := cardTestStore(t)
	run := cardTestRun("run-card", "waiting", "waiting_approval")
	if err := s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	openCard(t, s, "card-1", run.ID)
	// A write that keeps the gate open leaves the card alone.
	run, _ = s.RunState(run.ID)
	run.Events = append(run.Events, domain.RunEvent{ID: "e0", RunID: run.ID, NodeID: "gate", Type: "gate.waiting", Timestamp: time.Now().UTC()})
	if err := s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.NotificationDelivery("card-1"); got.CardState != domain.CardStateOpen {
		t.Fatalf("open gate: card state %q", got.CardState)
	}
	run, _ = s.RunState(run.ID)
	run.Nodes["gate"].Status = "succeeded"
	run.Status = "running"
	actor := &domain.RunActor{Kind: domain.RunActorUser, Name: "Alice", Channel: "web"}
	run.Events = append(run.Events,
		domain.RunEvent{ID: "e1", RunID: run.ID, NodeID: "gate", Type: "gate.approved", Actor: actor, Timestamp: time.Now().UTC()},
		domain.RunEvent{ID: "e2", RunID: run.ID, NodeID: "gate", Type: "route.decided", Timestamp: time.Now().UTC()})
	if err := s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	got, err := s.NotificationDelivery("card-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.CardState != domain.CardStateSyncPending || got.CardResolution == nil {
		t.Fatalf("card = %q %+v", got.CardState, got.CardResolution)
	}
	if res := got.CardResolution; res.Outcome != domain.CardOutcomeApproved || res.Actor.Name != "Alice" || res.Language != "en" {
		t.Fatalf("resolution = %+v", res)
	}
	// The persisted event keeps its actor.
	stored, _ := s.RunState(run.ID)
	for _, ev := range stored.Events {
		if ev.Type == "gate.approved" && (ev.Actor == nil || ev.Actor.Name != "Alice") {
			t.Fatalf("stored event actor = %+v", ev.Actor)
		}
	}
}

func TestPersistRunWithoutEventsOrStatusChangeSkipsCardQuery(t *testing.T) {
	s := cardTestStore(t)
	run := cardTestRun("run-hot", "running", "running")
	run.Events = []domain.RunEvent{{ID: "e0", RunID: run.ID, Type: "run.started", Timestamp: time.Now().UTC()}}
	if err := s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	var cardQueries atomic.Int64
	count := func(db *gorm.DB) {
		if db.Statement.Table == "notification_deliveries" {
			cardQueries.Add(1)
		}
	}
	if err := s.DB.Callback().Query().After("gorm:query").Register("test:count_card_queries", count); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Callback().Update().After("gorm:update").Register("test:count_card_updates", count); err != nil {
		t.Fatal(err)
	}
	run, _ = s.RunState(run.ID)
	run.Telemetry = append(run.Telemetry, domain.TelemetryEvent{Sequence: 1, Name: "tick"})
	if err := s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	if n := cardQueries.Load(); n != 0 {
		t.Fatalf("telemetry-only write ran %d card queries", n)
	}
	// A status change does look at the cards.
	run, _ = s.RunState(run.ID)
	run.Status = "waiting"
	if err := s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	if n := cardQueries.Load(); n == 0 {
		t.Fatal("status change did not check cards")
	}
}

func TestClaimCardSyncSingleWinnerAndLeaseExpiry(t *testing.T) {
	s := cardTestStore(t)
	openCard(t, s, "card-claim", "run-x")
	if err := s.MarkActionCardSyncPending("card-claim", domain.GateCardResolution{Outcome: domain.CardOutcomeCancelled, Actor: domain.EngineActor()}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(time.Second)
	var wg sync.WaitGroup
	var winners atomic.Int64
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			item, err := s.ClaimCardSync(now, "token-"+string(rune('a'+i)))
			if err != nil {
				t.Error(err)
				return
			}
			if item != nil {
				winners.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if winners.Load() != 1 {
		t.Fatalf("winners = %d", winners.Load())
	}
	if again, err := s.ClaimCardSync(now, "token-c"); err != nil || again != nil {
		t.Fatalf("leased card claimed again: %+v %v", again, err)
	}
	// After the lease expires another worker takes it over; the first
	// worker's late finish is fenced off.
	late := now.Add(CardSyncLease + time.Second)
	taken, err := s.ClaimCardSync(late, "token-d")
	if err != nil || taken == nil || taken.CardAttempts != 2 || taken.CardResolution == nil || taken.CardResolution.Outcome != domain.CardOutcomeCancelled {
		t.Fatalf("expired lease: %+v %v", taken, err)
	}
	stale := *taken
	stale.CardLeaseToken = "token-a"
	if ok, _ := s.FinishCardSync(stale, domain.CardStateSynced, "", late); ok {
		t.Fatal("finish with a lost lease applied")
	}
	if ok, err := s.FinishCardSync(*taken, domain.CardStateSynced, "", late); !ok || err != nil {
		t.Fatalf("finish = %v %v", ok, err)
	}
	if got, _ := s.NotificationDelivery("card-claim"); got.CardState != domain.CardStateSynced {
		t.Fatalf("state = %q", got.CardState)
	}
}

func TestRetryableFinishWaitsForBackoff(t *testing.T) {
	s := cardTestStore(t)
	openCard(t, s, "card-backoff", "run-y")
	if err := s.MarkActionCardSyncPending("card-backoff", domain.GateCardResolution{Outcome: domain.CardOutcomeApproved}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(time.Second)
	item, _ := s.ClaimCardSync(now, "t1")
	if item == nil {
		t.Fatal("not claimed")
	}
	if _, err := s.FinishCardSync(*item, domain.CardStateSyncPending, "5xx", now.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	if again, _ := s.ClaimCardSync(now.Add(time.Second), "t2"); again != nil {
		t.Fatal("claimed before backoff")
	}
	if again, _ := s.ClaimCardSync(now.Add(31*time.Second), "t3"); again == nil {
		t.Fatal("not claimed after backoff")
	}
}

func TestFinishNotificationMarksWeComActionCardUnsupported(t *testing.T) {
	s := cardTestStore(t)
	now := time.Now().UTC()
	item := domain.NotificationDelivery{ID: "wecom-card", ProjectID: "p", BotID: "b", RunID: "r", NodeID: "gate", EventType: "waiting", Status: "sending", LeaseToken: "lt", CreatedAt: now, NextAttemptAt: now}
	if err := s.CreateNotificationDelivery(item); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishNotification(item, "sent", "", now); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.NotificationDelivery(item.ID); got.CardState != domain.CardStateUnsupported {
		t.Fatalf("card state = %q", got.CardState)
	}
	// A WeCom bot with gate follow-ups on records its cards open (plan D5).
	followUp := domain.NotificationDelivery{ID: "wecom-follow-up", ProjectID: "p", BotID: "b", RunID: "r", NodeID: "gate", EventType: "failed", Status: "sending", LeaseToken: "lt", CreatedAt: now, NextAttemptAt: now}
	if err := s.CreateNotificationDelivery(followUp); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishNotificationCard(followUp, "sent", "", now, domain.CardStateOpen); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.NotificationDelivery(followUp.ID); got.CardState != domain.CardStateOpen {
		t.Fatalf("follow-up card state = %q", got.CardState)
	}
	push := domain.NotificationDelivery{ID: "push-card", ProjectID: "p", BotID: "b", RunID: "r", NodeID: "gate", EventType: "waiting", Status: "sending", LeaseToken: "lt", CreatedAt: now, NextAttemptAt: now}
	if err := s.CreateNotificationDelivery(push); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishNotificationPush(push, NotificationPushResult{Status: "sent", PlatformMessageID: "m1", CardState: domain.CardStateOpen, Next: now}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.NotificationDelivery(push.ID); got.CardState != domain.CardStateOpen || got.PlatformMessageID != "m1" {
		t.Fatalf("push card = %q %q", got.CardState, got.PlatformMessageID)
	}
}

func TestOpenActionCardsForReconcilePages(t *testing.T) {
	s := cardTestStore(t)
	for _, id := range []string{"a", "b", "c"} {
		openCard(t, s, "rc-"+id, "run-rc")
	}
	since := time.Now().UTC().Add(-time.Hour)
	first, err := s.OpenActionCardsForReconcile(since, time.Time{}, "", 2)
	if err != nil || len(first) != 2 {
		t.Fatalf("first page = %d %v", len(first), err)
	}
	last := first[len(first)-1]
	rest, err := s.OpenActionCardsForReconcile(since, last.CreatedAt, last.ID, 2)
	if err != nil || len(rest) != 1 {
		t.Fatalf("second page = %d %v", len(rest), err)
	}
	seen := map[string]bool{}
	for _, item := range append(first, rest...) {
		if seen[item.ID] {
			t.Fatalf("duplicate %s", item.ID)
		}
		seen[item.ID] = true
	}
}
