package notification

import (
	"agentflow/internal/botinteraction"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// WeCom gate follow-up messages (plan D5): WeCom cannot edit a sent card,
// so with the bot flag on the sync worker sends one text message instead.

func wecomFollowUpFixture(t *testing.T, followUp bool, edit ...func(*domain.NotificationBot)) (*Service, *repo.Store, *fakeProvider) {
	t.Helper()
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	svc := New(store)
	provider := &fakeProvider{}
	svc.Provider = provider
	bot := domain.NotificationBot{ID: "bot-w", ProjectID: "platform", Name: "W", Channel: domain.BotChannelWeCom, BotID: "wecom-app", Enabled: true, GateFollowUp: followUp}
	for _, f := range edit {
		f(&bot)
	}
	if _, err := store.SaveNotificationBotChecked(bot, "wecom-secret", nil); err != nil {
		t.Fatal(err)
	}
	return svc, store, provider
}

func wecomFollowUpCard(t *testing.T, store *repo.Store, id string, actor domain.RunActor, edit ...func(*domain.NotificationDelivery)) {
	t.Helper()
	cardSyncRun(t, store, "run-"+id, "running", "succeeded")
	now := time.Now().UTC()
	item := domain.NotificationDelivery{
		ID: id, ProjectID: "platform", BotID: "bot-w", RunID: "run-" + id, NodeID: "gate", EventType: "waiting", Attempt: 1, SourceName: "Review",
		Status: "sent", TargetID: "chat-1", TargetType: "group", Content: "Issue: Ship it", CardState: domain.CardStateOpen,
		CreatedAt: now, NextAttemptAt: now,
	}
	for _, f := range edit {
		f(&item)
	}
	if err := store.CreateNotificationDelivery(item); err != nil {
		t.Fatal(err)
	}
	res := domain.GateCardResolution{Outcome: domain.CardOutcomeApproved, Language: "en", Actor: actor}
	if err := store.MarkActionCardSyncPending(id, res); err != nil {
		t.Fatal(err)
	}
}

var webAlice = domain.RunActor{Kind: domain.RunActorUser, Name: "Alice", Channel: "web"}

func TestWeComGateFollowUpSentOnce(t *testing.T) {
	svc, store, provider := wecomFollowUpFixture(t, true)
	wecomFollowUpCard(t, store, "w-once", webAlice)
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatalf("sync = %v %v", ok, err)
	}
	if provider.sent != 1 || !strings.Contains(provider.content, `Gate "Review"`) || !strings.Contains(provider.content, "approved") || !strings.Contains(provider.content, "by Alice (Web)") {
		t.Fatalf("sent = %d %q", provider.sent, provider.content)
	}
	if got := cardState(t, store, "w-once"); got.CardState != domain.CardStateSynced {
		t.Fatalf("state = %q (%s)", got.CardState, got.CardError)
	}
	// Synced: a second pass, or the gate closing again, sends nothing.
	if ok, _ := svc.SyncOneCard(context.Background()); ok {
		t.Fatal("synced card claimed again")
	}
	if err := store.MarkActionCardSyncPending("w-once", domain.GateCardResolution{Outcome: domain.CardOutcomeFinished}); err != nil {
		t.Fatal(err)
	}
	if ok, _ := svc.SyncOneCard(context.Background()); ok || provider.sent != 1 {
		t.Fatalf("second follow-up: claimed=%v sent=%d", ok, provider.sent)
	}
}

func TestWeComGateFollowUpFlagOff(t *testing.T) {
	svc, store, provider := wecomFollowUpFixture(t, false)
	wecomFollowUpCard(t, store, "w-off", webAlice)
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatalf("sync = %v %v", ok, err)
	}
	if provider.sent != 0 {
		t.Fatalf("sent with the flag off: %d", provider.sent)
	}
	if got := cardState(t, store, "w-off"); got.CardState != domain.CardStateUnsupported {
		t.Fatalf("state = %q", got.CardState)
	}
	// Default off: new WeCom cards stay unsupported and never queue.
	bot, _ := store.NotificationBot("bot-w")
	if got := svc.wecomSentCardState(bot, true); got != "" {
		t.Fatalf("sent card state with the flag off = %q", got)
	}
	bot.GateFollowUp = true
	if got := svc.wecomSentCardState(bot, true); got != domain.CardStateOpen {
		t.Fatalf("sent card state with the flag on = %q", got)
	}
	// A waiting/failed delivery sent as plain text has no buttons to retire.
	if got := svc.wecomSentCardState(bot, false); got != "" {
		t.Fatalf("plain text delivery state with the flag on = %q", got)
	}
}

func TestWeComGateFollowUpSkipsCardClickedOnWeCom(t *testing.T) {
	svc, store, provider := wecomFollowUpFixture(t, true)
	wecomUser := domain.RunActor{Kind: domain.RunActorUser, Name: "Bob", Channel: domain.BotChannelWeCom, UserID: 7}
	wecomFollowUpCard(t, store, "w-self", wecomUser)
	click := domain.BotInteraction{ID: "click-1", BotID: "bot-w", ProjectID: "platform", SenderID: "u1", Action: "approve", DeliveryID: "w-self", CardTaskID: "w-self_abc", Status: domain.BotReplied, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if err := store.DB.Create(&click).Error; err != nil {
		t.Fatal(err)
	}
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatalf("sync = %v %v", ok, err)
	}
	if provider.sent != 0 {
		t.Fatalf("follow-up sent for a card clicked on WeCom: %q", provider.content)
	}
	if got := cardState(t, store, "w-self"); got.CardState != domain.CardStateSynced {
		t.Fatalf("state = %q (%s)", got.CardState, got.CardError)
	}
	// Decided on WeCom through another card: this card still gets one.
	wecomFollowUpCard(t, store, "w-other", wecomUser)
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatalf("sync = %v %v", ok, err)
	}
	if provider.sent != 1 || !strings.Contains(provider.content, "by Bob (WeCom)") {
		t.Fatalf("sent = %d %q", provider.sent, provider.content)
	}
}

func TestWeComGateFollowUpUnknownResultNotRetried(t *testing.T) {
	svc, store, provider := wecomFollowUpFixture(t, true)
	provider.err = errors.New("wecom-cli exited before confirming")
	wecomFollowUpCard(t, store, "w-unknown", webAlice)
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatalf("sync = %v %v", ok, err)
	}
	got := cardState(t, store, "w-unknown")
	if got.CardState != domain.CardStateSyncFailed || !strings.Contains(got.CardError, "not retried") {
		t.Fatalf("state = %q (%s)", got.CardState, got.CardError)
	}
	if ok, _ := svc.SyncOneCard(context.Background()); ok || provider.sent != 1 {
		t.Fatalf("retried: claimed=%v sent=%d", ok, provider.sent)
	}
	// An explicit platform rejection is permanent too.
	provider.err = &ProviderError{Code: 40001, Message: "invalid chat"}
	wecomFollowUpCard(t, store, "w-rejected", webAlice)
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatalf("sync = %v %v", ok, err)
	}
	if got := cardState(t, store, "w-rejected"); got.CardState != domain.CardStateSyncFailed {
		t.Fatalf("rejected state = %q (%s)", got.CardState, got.CardError)
	}
}

// A disabled bot sends no follow-up, even with the flag on.
func TestWeComGateFollowUpBotDisabled(t *testing.T) {
	svc, store, provider := wecomFollowUpFixture(t, true, func(b *domain.NotificationBot) { b.Enabled = false })
	wecomFollowUpCard(t, store, "w-disabled", webAlice)
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatalf("sync = %v %v", ok, err)
	}
	if provider.sent != 0 {
		t.Fatalf("disabled bot sent a follow-up: %q", provider.content)
	}
	if got := cardState(t, store, "w-disabled"); got.CardState != domain.CardStateUnsupported {
		t.Fatalf("state = %q (%s)", got.CardState, got.CardError)
	}
	bot, _ := store.NotificationBot("bot-w")
	if got := svc.wecomSentCardState(bot, true); got != "" {
		t.Fatalf("disabled bot records its cards %q", got)
	}
}

// A send that certainly did not go out is retried; it is posted once.
func TestWeComGateFollowUpNotSentIsRetried(t *testing.T) {
	svc, store, _ := wecomFollowUpFixture(t, true)
	pushes, delivered := 0, 0
	svc.Interactions.ConfigureWeCom(nil, func(context.Context, string, string, string, string) botinteraction.SendResult {
		pushes++
		if pushes == 1 {
			return botinteraction.SendResult{Outcome: botinteraction.NotDelivered, SafeDetail: "wecom-cli did not start"}
		}
		delivered++
		return botinteraction.SendResult{Outcome: botinteraction.Delivered}
	})
	wecomFollowUpCard(t, store, "w-retry", webAlice)
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatalf("sync = %v %v", ok, err)
	}
	if got := cardState(t, store, "w-retry"); got.CardState != domain.CardStateSyncPending {
		t.Fatalf("not-sent state = %q (%s)", got.CardState, got.CardError)
	}
	if err := store.DB.Model(&domain.NotificationDelivery{}).Where("id = ?", "w-retry").Update("card_next_at", time.Now().UTC().Add(-time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatalf("retry = %v %v", ok, err)
	}
	if got := cardState(t, store, "w-retry"); got.CardState != domain.CardStateSynced || pushes != 2 || delivered != 1 {
		t.Fatalf("state = %q pushes=%d delivered=%d", got.CardState, pushes, delivered)
	}
}

// A card taken over after a worker's lease expired mid-send is not resent:
// wecom-cli has no idempotency key, so the first send may have gone out.
func TestWeComGateFollowUpReclaimedLeaseNotResent(t *testing.T) {
	svc, store, provider := wecomFollowUpFixture(t, true)
	wecomFollowUpCard(t, store, "w-lease", webAlice)
	if item, err := store.ClaimCardSync(time.Now().UTC(), "crashed-worker"); err != nil || item == nil || item.CardSyncReclaimed {
		t.Fatalf("first claim = %+v %v", item, err)
	}
	if err := store.DB.Model(&domain.NotificationDelivery{}).Where("id = ?", "w-lease").Update("card_lease_until", time.Now().UTC().Add(-time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatalf("sync = %v %v", ok, err)
	}
	if provider.sent != 0 {
		t.Fatalf("reclaimed card resent: %q", provider.content)
	}
	if got := cardState(t, store, "w-lease"); got.CardState != domain.CardStateSyncFailed || !strings.Contains(got.CardError, "not resent") {
		t.Fatalf("state = %q (%s)", got.CardState, got.CardError)
	}
}

// A card of a run started in a WeCom chat went out over the live
// connection; its follow-up is queued there too (not wecom-cli), under one
// interaction per card, so a retry or reclaimed sync waits on the same one.
func TestWeComGateFollowUpChatOriginOverConnection(t *testing.T) {
	svc, store, provider := wecomFollowUpFixture(t, true, func(b *domain.NotificationBot) { b.InteractionEnabled = true })
	wecomFollowUpCard(t, store, "w-chat", webAlice, func(d *domain.NotificationDelivery) { d.Origin = domain.NotificationOriginChat })
	queued := func() []domain.BotInteraction {
		var rows []domain.BotInteraction
		if err := store.DB.Where("delivery_id = ? AND action = ?", "w-chat", botinteraction.ActionGateFollowUp).Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		return rows
	}
	// The live worker: fail the first send, deliver the second.
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		failed := false
		for {
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
			}
			for _, row := range queued() {
				switch {
				case row.Status == domain.BotQueued && !failed:
					store.DB.Model(&domain.BotInteraction{}).Where("id = ?", row.ID).Update("status", domain.BotReplyFailed)
					failed = true
				case (row.Status == domain.BotQueued || row.Status == domain.BotReady) && failed:
					store.DB.Model(&domain.BotInteraction{}).Where("id = ?", row.ID).Update("status", "replied")
				}
			}
		}
	}()
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatalf("sync = %v %v", ok, err)
	}
	if got := cardState(t, store, "w-chat"); got.CardState != domain.CardStateSyncPending {
		t.Fatalf("failed-send state = %q (%s)", got.CardState, got.CardError)
	}
	if err := store.DB.Model(&domain.NotificationDelivery{}).Where("id = ?", "w-chat").Update("card_next_at", time.Now().UTC().Add(-time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatalf("retry = %v %v", ok, err)
	}
	if got := cardState(t, store, "w-chat"); got.CardState != domain.CardStateSynced {
		t.Fatalf("state = %q (%s)", got.CardState, got.CardError)
	}
	rows := queued()
	if provider.sent != 0 || len(rows) != 1 || !strings.Contains(rows[0].Content, `Gate "Review"`) || rows[0].SendRoute != repo.BotSendRoutePushChat {
		t.Fatalf("wecom-cli sends=%d interactions=%+v", provider.sent, rows)
	}
}
