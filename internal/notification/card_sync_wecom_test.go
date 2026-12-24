package notification

import (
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

func wecomFollowUpFixture(t *testing.T, followUp bool) (*Service, *repo.Store, *fakeProvider) {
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
	if _, err := store.SaveNotificationBotChecked(bot, "wecom-secret", nil); err != nil {
		t.Fatal(err)
	}
	return svc, store, provider
}

func wecomFollowUpCard(t *testing.T, store *repo.Store, id string, actor domain.RunActor) {
	t.Helper()
	cardSyncRun(t, store, "run-"+id, "running", "succeeded")
	now := time.Now().UTC()
	if err := store.CreateNotificationDelivery(domain.NotificationDelivery{
		ID: id, ProjectID: "platform", BotID: "bot-w", RunID: "run-" + id, NodeID: "gate", EventType: "waiting", Attempt: 1, SourceName: "Review",
		Status: "sent", TargetID: "chat-1", TargetType: "group", Content: "Issue: Ship it", CardState: domain.CardStateOpen,
		CreatedAt: now, NextAttemptAt: now,
	}); err != nil {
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
