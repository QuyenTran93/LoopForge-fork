package notification

import (
	"agentflow/internal/botinteraction"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeDiscord counts message PATCHes and answers with a scripted status.
type fakeDiscord struct {
	srv     *httptest.Server
	patches atomic.Int64
	status  atomic.Int64
	mu      sync.Mutex
	last    map[string]any
}

func newFakeDiscord(t *testing.T) *fakeDiscord {
	f := &fakeDiscord{}
	f.status.Store(http.StatusOK)
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || !strings.Contains(r.URL.Path, "/channels/") {
			http.NotFound(w, r)
			return
		}
		f.patches.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.last = body
		f.mu.Unlock()
		w.WriteHeader(int(f.status.Load()))
		_, _ = w.Write([]byte(`{"id":"m"}`))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func cardSyncFixture(t *testing.T) (*Service, *repo.Store, *fakeDiscord) {
	t.Helper()
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	svc := New(store)
	fake := newFakeDiscord(t)
	svc.Interactions.RegisterChannel(botinteraction.NewDiscordChannelAt(fake.srv.URL))
	bot := domain.NotificationBot{ID: "bot-d", ProjectID: "platform", Name: "D", Channel: domain.BotChannelDiscord, BotID: "app-1", Enabled: true, InteractionEnabled: true, TenantExpected: "g1"}
	if _, err := store.SaveNotificationBotChecked(bot, "discord-token", nil); err != nil {
		t.Fatal(err)
	}
	return svc, store, fake
}

func cardSyncRun(t *testing.T, store *repo.Store, id, runStatus, nodeStatus string) {
	t.Helper()
	run := domain.Run{ID: id, Status: runStatus, ExecutionContext: domain.TelemetryContext{Language: "en"},
		WorkflowSnapshot: domain.WorkflowDefinition{ID: "wf", Name: "Flow"},
		Nodes:            map[string]*domain.NodeRun{"gate": {NodeID: "gate", Status: nodeStatus, Attempt: 1}}}
	if err := store.PutRun(run); err != nil {
		t.Fatal(err)
	}
}

func cardSyncDelivery(t *testing.T, store *repo.Store, id, runID, state string) {
	t.Helper()
	now := time.Now().UTC()
	if err := store.CreateNotificationDelivery(domain.NotificationDelivery{
		ID: id, ProjectID: "platform", BotID: "bot-d", RunID: runID, NodeID: "gate", EventType: "waiting", Attempt: 1, SourceName: "Review",
		Status: "sent", TargetID: "chan-1", TargetType: "group", PlatformMessageID: "msg-" + id, Content: "Issue: Ship it", CardState: state,
		CreatedAt: now, NextAttemptAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if state == domain.CardStateSyncPending {
		// Mark through the outbox API so the resolution is stored.
		if err := store.DB.Model(&domain.NotificationDelivery{}).Where("id = ?", id).Update("card_state", domain.CardStateOpen).Error; err != nil {
			t.Fatal(err)
		}
		res := domain.GateCardResolution{Outcome: domain.CardOutcomeApproved, Language: "en", Actor: domain.RunActor{Kind: domain.RunActorUser, Name: "Alice", Channel: "web"}}
		if err := store.MarkActionCardSyncPending(id, res); err != nil {
			t.Fatal(err)
		}
	}
}

func cardState(t *testing.T, store *repo.Store, id string) domain.NotificationDelivery {
	t.Helper()
	d, err := store.NotificationDelivery(id)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestSyncOneCardEditsDiscordOnce(t *testing.T) {
	svc, store, fake := cardSyncFixture(t)
	cardSyncRun(t, store, "run-sync", "running", "succeeded")
	cardSyncDelivery(t, store, "card-ok", "run-sync", domain.CardStateSyncPending)
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatalf("sync = %v %v", ok, err)
	}
	if fake.patches.Load() != 1 {
		t.Fatalf("patches = %d", fake.patches.Load())
	}
	if got := cardState(t, store, "card-ok"); got.CardState != domain.CardStateSynced {
		t.Fatalf("state = %q (%s)", got.CardState, got.CardError)
	}
	fake.mu.Lock()
	body := fake.last
	fake.mu.Unlock()
	content, _ := body["content"].(string)
	if comps, _ := body["components"].([]any); len(comps) != 0 || !strings.Contains(content, "approved") || !strings.Contains(content, "by Alice (Web)") {
		t.Fatalf("patch body = %#v", body)
	}
	// Nothing left to do: no second PATCH.
	if ok, _ := svc.SyncOneCard(context.Background()); ok {
		t.Fatal("synced card claimed again")
	}
	if fake.patches.Load() != 1 {
		t.Fatalf("patches = %d", fake.patches.Load())
	}
}

func TestSyncOneCardRetriesServerErrorsThenFails(t *testing.T) {
	svc, store, fake := cardSyncFixture(t)
	cardSyncRun(t, store, "run-5xx", "running", "succeeded")
	cardSyncDelivery(t, store, "card-5xx", "run-5xx", domain.CardStateSyncPending)
	fake.status.Store(http.StatusBadGateway)
	for attempt := 1; attempt <= cardSyncMaxAttempts; attempt++ {
		if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
			t.Fatalf("attempt %d: %v %v", attempt, ok, err)
		}
		got := cardState(t, store, "card-5xx")
		if attempt < cardSyncMaxAttempts {
			if got.CardState != domain.CardStateSyncPending || got.CardNextAt == nil || !got.CardNextAt.After(time.Now().UTC()) {
				t.Fatalf("attempt %d: %q next=%v", attempt, got.CardState, got.CardNextAt)
			}
			// Skip the backoff.
			if err := store.DB.Model(&domain.NotificationDelivery{}).Where("id = ?", "card-5xx").Update("card_next_at", time.Now().UTC().Add(-time.Second)).Error; err != nil {
				t.Fatal(err)
			}
		} else if got.CardState != domain.CardStateSyncFailed {
			t.Fatalf("final state = %q", got.CardState)
		}
	}
	if fake.patches.Load() != cardSyncMaxAttempts {
		t.Fatalf("patches = %d", fake.patches.Load())
	}
}

func TestSyncOneCardUnknownMessageFailsImmediately(t *testing.T) {
	svc, store, fake := cardSyncFixture(t)
	cardSyncRun(t, store, "run-404", "running", "succeeded")
	cardSyncDelivery(t, store, "card-404", "run-404", domain.CardStateSyncPending)
	fake.status.Store(http.StatusNotFound)
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatalf("sync = %v %v", ok, err)
	}
	if got := cardState(t, store, "card-404"); got.CardState != domain.CardStateSyncFailed || got.CardAttempts != 1 {
		t.Fatalf("state = %q attempts=%d", got.CardState, got.CardAttempts)
	}
}

func TestTwoWorkersPatchACardOnce(t *testing.T) {
	svc, store, fake := cardSyncFixture(t)
	cardSyncRun(t, store, "run-2w", "running", "succeeded")
	cardSyncDelivery(t, store, "card-2w", "run-2w", domain.CardStateSyncPending)
	other := New(store)
	other.Interactions.RegisterChannel(botinteraction.NewDiscordChannelAt(fake.srv.URL))
	var wg sync.WaitGroup
	for _, s := range []*Service{svc, other} {
		wg.Add(1)
		go func(s *Service) {
			defer wg.Done()
			for i := 0; i < 3; i++ {
				_, _ = s.SyncOneCard(context.Background())
			}
		}(s)
	}
	wg.Wait()
	if fake.patches.Load() != 1 {
		t.Fatalf("patches = %d", fake.patches.Load())
	}
	if got := cardState(t, store, "card-2w"); got.CardState != domain.CardStateSynced {
		t.Fatalf("state = %q", got.CardState)
	}
}

func TestReconcileQueuesCardsClosedByDirectUpdates(t *testing.T) {
	svc, store, fake := cardSyncFixture(t)
	cardSyncRun(t, store, "run-open", "waiting", "waiting_approval")
	cardSyncRun(t, store, "run-direct", "waiting", "waiting_approval")
	cardSyncDelivery(t, store, "card-open", "run-open", domain.CardStateOpen)
	cardSyncDelivery(t, store, "card-direct", "run-direct", domain.CardStateOpen)
	// A direct UPDATE (like recovery or ReleaseParkedRunSlot) bypasses
	// persistRun and its outbox.
	if err := store.DB.Exec("UPDATE runs SET status = 'cancelled' WHERE id = ?", "run-direct").Error; err != nil {
		t.Fatal(err)
	}
	if got := cardState(t, store, "card-direct"); got.CardState != domain.CardStateOpen {
		t.Fatalf("before sweep: %q", got.CardState)
	}
	queued, err := svc.ReconcileOpenCards(context.Background())
	if err != nil || queued != 1 {
		t.Fatalf("queued = %d %v", queued, err)
	}
	got := cardState(t, store, "card-direct")
	if got.CardState != domain.CardStateSyncPending || got.CardResolution == nil || got.CardResolution.Actor.Kind != domain.RunActorEngine {
		t.Fatalf("direct card = %q %+v", got.CardState, got.CardResolution)
	}
	if got := cardState(t, store, "card-open"); got.CardState != domain.CardStateOpen {
		t.Fatalf("still-open card = %q", got.CardState)
	}
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil || fake.patches.Load() != 1 {
		t.Fatalf("sync after sweep = %v %v patches=%d", ok, err, fake.patches.Load())
	}
}

func TestReconcileLoopRunsOnConfiguredInterval(t *testing.T) {
	old := CardReconcileInterval
	CardReconcileInterval = 50 * time.Millisecond
	t.Cleanup(func() { CardReconcileInterval = old })
	svc, store, fake := cardSyncFixture(t)
	cardSyncRun(t, store, "run-loop", "waiting", "waiting_approval")
	cardSyncDelivery(t, store, "card-loop", "run-loop", domain.CardStateOpen)
	if err := store.DB.Exec("UPDATE runs SET status = 'cancelled' WHERE id = ?", "run-loop").Error; err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.startCardSync(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cardState(t, store, "card-loop").CardState == domain.CardStateSynced {
			if fake.patches.Load() != 1 {
				t.Fatalf("patches = %d", fake.patches.Load())
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("card not synced within one sweep + sync tick: %q", cardState(t, store, "card-loop").CardState)
}

func TestSentCardStateByChannel(t *testing.T) {
	svc, _, _ := cardSyncFixture(t)
	card := &botinteraction.PushCard{DeliveryID: "d"}
	discord := domain.NotificationBot{Channel: domain.BotChannelDiscord}
	if got := svc.sentCardState(discord, card, "m1"); got != domain.CardStateOpen {
		t.Fatalf("discord = %q", got)
	}
	if got := svc.sentCardState(discord, card, ""); got != domain.CardStateUnsupported {
		t.Fatalf("discord without message id = %q", got)
	}
	// Feishu and DingTalk edit sent cards (D2); WeCom cannot (Q4).
	feishu := domain.NotificationBot{Channel: domain.BotChannelFeishu}
	dingtalk := domain.NotificationBot{Channel: domain.BotChannelDingTalk, CardTemplateID: "tpl.schema"}
	for _, bot := range []domain.NotificationBot{feishu, dingtalk} {
		if got := svc.sentCardState(bot, card, "m1"); got != domain.CardStateOpen {
			t.Fatalf("%s = %q", bot.Channel, got)
		}
	}
	// A DingTalk bot without a card template sends plain text: not editable.
	if got := svc.sentCardState(domain.NotificationBot{Channel: domain.BotChannelDingTalk}, card, "m1"); got != domain.CardStateUnsupported {
		t.Fatalf("dingtalk text = %q", got)
	}
	if got := svc.sentCardState(domain.NotificationBot{Channel: domain.BotChannelWeCom}, card, "m1"); got != domain.CardStateUnsupported {
		t.Fatalf("wecom = %q", got)
	}
	if got := svc.sentCardState(discord, nil, "m1"); got != "" {
		t.Fatalf("plain message = %q", got)
	}
}
