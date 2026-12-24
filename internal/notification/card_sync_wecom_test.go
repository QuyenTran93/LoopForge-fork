package notification

import (
	"agentflow/internal/botinteraction"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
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
	wecomBindSender(t, store, "u1", 7)
	wecomClick(t, store, "click-1", "u1", "w-self")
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

// wecomBindSender links a WeCom sender of bot-w to a platform user.
func wecomBindSender(t *testing.T, store *repo.Store, sender string, userID int64) {
	t.Helper()
	bot, err := store.NotificationBot("bot-w")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DB.Create(&domain.BotUserBinding{ID: repo.BotMessageID(bot.IdentityScope(), sender), BotID: bot.IdentityScope(), ConfigID: bot.ID, Channel: domain.BotChannelWeCom, UserID: userID}).Error; err != nil {
		t.Fatal(err)
	}
}

// wecomClick stores an approve click of sender on the card deliveryID.
func wecomClick(t *testing.T, store *repo.Store, id, sender, deliveryID string) {
	t.Helper()
	click := domain.BotInteraction{ID: id, BotID: "bot-w", ProjectID: "platform", SenderID: sender, Action: "approve", DeliveryID: deliveryID, CardTaskID: deliveryID + "_abc", Status: domain.BotReplied, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if err := store.DB.Create(&click).Error; err != nil {
		t.Fatal(err)
	}
}

// A refused click (an unlinked sender, or another user) on the card does
// not silence the follow-up when someone else decided the gate on WeCom.
func TestWeComGateFollowUpIgnoresRefusedClick(t *testing.T) {
	svc, store, provider := wecomFollowUpFixture(t, true)
	bob := domain.RunActor{Kind: domain.RunActorUser, Name: "Bob", Channel: domain.BotChannelWeCom, UserID: 7}
	wecomFollowUpCard(t, store, "w-refused", bob)
	wecomClick(t, store, "click-unlinked", "stranger", "w-refused")
	wecomBindSender(t, store, "carol", 8)
	wecomClick(t, store, "click-carol", "carol", "w-refused")
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatalf("sync = %v %v", ok, err)
	}
	if provider.sent != 1 || !strings.Contains(provider.content, "by Bob (WeCom)") {
		t.Fatalf("sent = %d %q", provider.sent, provider.content)
	}
	if got := cardState(t, store, "w-refused"); got.CardState != domain.CardStateSynced {
		t.Fatalf("state = %q (%s)", got.CardState, got.CardError)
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
	setStatus := func(status string) {
		if err := store.DB.Model(&domain.BotInteraction{}).Where("delivery_id = ? AND action = ?", "w-chat", botinteraction.ActionGateFollowUp).Update("status", status).Error; err != nil {
			t.Fatal(err)
		}
	}
	sync := func(want string) domain.NotificationDelivery {
		t.Helper()
		if err := store.DB.Model(&domain.NotificationDelivery{}).Where("id = ?", "w-chat").Update("card_next_at", time.Now().UTC().Add(-time.Second)).Error; err != nil {
			t.Fatal(err)
		}
		if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
			t.Fatalf("sync = %v %v", ok, err)
		}
		got := cardState(t, store, "w-chat")
		if got.CardState != want {
			t.Fatalf("state = %q, want %q (%s)", got.CardState, want, got.CardError)
		}
		return got
	}
	// Queued without waiting on the bot connection.
	sync(domain.CardStateSyncPending)
	if rows := queued(); len(rows) != 1 || rows[0].Status != domain.BotQueued {
		t.Fatalf("queued = %+v", rows)
	}
	// The send failed: requeued as a new attempt.
	setStatus(domain.BotReplyFailed)
	if got := sync(domain.CardStateSyncPending); !strings.Contains(got.CardError, "requeued") {
		t.Fatalf("failed-send detail = %q", got.CardError)
	}
	if rows := queued(); len(rows) != 1 || rows[0].Status != domain.BotReady {
		t.Fatalf("requeued = %+v", rows)
	}
	setStatus(domain.BotReplied)
	sync(domain.CardStateSynced)
	rows := queued()
	if provider.sent != 0 || len(rows) != 1 || !strings.Contains(rows[0].Content, `Gate "Review"`) || rows[0].SendRoute != repo.BotSendRoutePushChat {
		t.Fatalf("wecom-cli sends=%d interactions=%+v", provider.sent, rows)
	}
}

// A follow-up queued behind a busy bot connection does not hold up the card
// sync worker: the check returns at once and other cards are synced.
func TestWeComGateFollowUpQueuedDoesNotBlockSync(t *testing.T) {
	svc, store, provider := wecomFollowUpFixture(t, true, func(b *domain.NotificationBot) { b.InteractionEnabled = true })
	wecomFollowUpCard(t, store, "w-busy", webAlice, func(d *domain.NotificationDelivery) { d.Origin = domain.NotificationOriginChat })
	wecomFollowUpCard(t, store, "w-next", webAlice)
	start := time.Now()
	for i := 0; i < 2; i++ {
		if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
			t.Fatalf("sync %d = %v %v", i, ok, err)
		}
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("queued follow-up held up the sync worker for %v", elapsed)
	}
	if got := cardState(t, store, "w-next"); got.CardState != domain.CardStateSynced || provider.sent != 1 {
		t.Fatalf("other card state = %q sent=%d (%s)", got.CardState, provider.sent, got.CardError)
	}
	if got := cardState(t, store, "w-busy"); got.CardState != domain.CardStateSyncPending {
		t.Fatalf("queued card state = %q (%s)", got.CardState, got.CardError)
	}
}

// Turning gateFollowUp off cancels a follow-up still queued on the bot
// connection, so it is never posted.
func TestWeComGateFollowUpTurnedOffCancelsQueued(t *testing.T) {
	svc, store, _ := wecomFollowUpFixture(t, true, func(b *domain.NotificationBot) { b.InteractionEnabled = true })
	wecomFollowUpCard(t, store, "w-cancel", webAlice, func(d *domain.NotificationDelivery) { d.Origin = domain.NotificationOriginChat })
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatalf("sync = %v %v", ok, err)
	}
	bot, err := store.NotificationBot("bot-w")
	if err != nil {
		t.Fatal(err)
	}
	bot.GateFollowUp = false
	if _, err := store.SaveNotificationBotChecked(bot, "wecom-secret", nil); err != nil {
		t.Fatal(err)
	}
	if bot, _ := store.NotificationBot("bot-w"); bot.GateFollowUp {
		t.Fatal("flag still on")
	}
	if err := store.DB.Model(&domain.NotificationDelivery{}).Where("id = ?", "w-cancel").Update("card_next_at", time.Now().UTC().Add(-time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatalf("sync = %v %v", ok, err)
	}
	if got := cardState(t, store, "w-cancel"); got.CardState != domain.CardStateUnsupported {
		t.Fatalf("state = %q (%s)", got.CardState, got.CardError)
	}
	var item domain.BotInteraction
	if err := store.DB.Where("delivery_id = ? AND action = ?", "w-cancel", botinteraction.ActionGateFollowUp).First(&item).Error; err != nil || item.Status != domain.BotCancelled {
		t.Fatalf("interaction = %+v %v", item, err)
	}
}

// With the real wecom-cli provider, a token request that fails before the
// CLI starts is retried (it certainly did not post), and the follow-up gets
// more time than the default send timeout.
func TestWeComGateFollowUpTokenFailureIsRetried(t *testing.T) {
	svc, store, _ := wecomFollowUpFixture(t, true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	svc.Provider = &CLIProvider{HTTP: server.Client(), authURL: server.URL, Binary: "agentflow-missing-wecom-cli"}
	wecomFollowUpCard(t, store, "w-token", webAlice)
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatalf("sync = %v %v", ok, err)
	}
	if got := cardState(t, store, "w-token"); got.CardState != domain.CardStateSyncPending || !strings.Contains(got.CardError, "will retry") {
		t.Fatalf("token failure state = %q (%s)", got.CardState, got.CardError)
	}
	var budget time.Duration
	svc.Interactions.ConfigureWeCom(nil, func(ctx context.Context, _, _, _, _ string) botinteraction.SendResult {
		if deadline, ok := ctx.Deadline(); ok {
			budget = time.Until(deadline)
		}
		return botinteraction.SendResult{Outcome: botinteraction.Delivered}
	})
	if err := store.DB.Model(&domain.NotificationDelivery{}).Where("id = ?", "w-token").Update("card_next_at", time.Now().UTC().Add(-time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatalf("retry = %v %v", ok, err)
	}
	if got := cardState(t, store, "w-token"); got.CardState != domain.CardStateSynced {
		t.Fatalf("state = %q (%s)", got.CardState, got.CardError)
	}
	if budget <= 50*time.Second || budget >= repo.CardSyncLease {
		t.Fatalf("follow-up time budget = %v; want more than wecom-cli's 50s, less than the lease", budget)
	}
}

// A chat-origin follow-up still queued on the live connection keeps its
// card pending without using up sync attempts, then follows the message's
// final status.
func TestWeComGateFollowUpQueuedDoesNotUseAttempts(t *testing.T) {
	svc, store, _ := wecomFollowUpFixture(t, true, func(b *domain.NotificationBot) { b.InteractionEnabled = true })
	wecomFollowUpCard(t, store, "w-queued", webAlice, func(d *domain.NotificationDelivery) { d.Origin = domain.NotificationOriginChat })
	due := func() {
		if err := store.DB.Model(&domain.NotificationDelivery{}).Where("id = ?", "w-queued").Update("card_next_at", time.Now().UTC().Add(-time.Second)).Error; err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i <= cardSyncMaxAttempts; i++ {
		if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
			t.Fatalf("sync %d = %v %v", i, ok, err)
		}
		if got := cardState(t, store, "w-queued"); got.CardState != domain.CardStateSyncPending || got.CardAttempts != 0 {
			t.Fatalf("queued sync %d: state = %q attempts=%d (%s)", i, got.CardState, got.CardAttempts, got.CardError)
		}
		due()
	}
	if err := store.DB.Model(&domain.BotInteraction{}).Where("delivery_id = ? AND action = ?", "w-queued", botinteraction.ActionGateFollowUp).Update("status", "replied").Error; err != nil {
		t.Fatal(err)
	}
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatalf("sync = %v %v", ok, err)
	}
	if got := cardState(t, store, "w-queued"); got.CardState != domain.CardStateSynced {
		t.Fatalf("state = %q (%s)", got.CardState, got.CardError)
	}
}

// A follow-up queued too long is cancelled before its card is given up, so
// the message cannot go out after the card was marked failed.
func TestWeComGateFollowUpQueuedTooLongIsCancelled(t *testing.T) {
	svc, store, _ := wecomFollowUpFixture(t, true, func(b *domain.NotificationBot) { b.InteractionEnabled = true })
	wecomFollowUpCard(t, store, "w-stale", webAlice, func(d *domain.NotificationDelivery) { d.Origin = domain.NotificationOriginChat })
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatalf("sync = %v %v", ok, err)
	}
	rows := store.DB.Model(&domain.BotInteraction{}).Where("delivery_id = ? AND action = ?", "w-stale", botinteraction.ActionGateFollowUp)
	if err := rows.Update("created_at", time.Now().UTC().Add(-31*time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	if err := store.DB.Model(&domain.NotificationDelivery{}).Where("id = ?", "w-stale").Update("card_next_at", time.Now().UTC().Add(-time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatalf("sync = %v %v", ok, err)
	}
	if got := cardState(t, store, "w-stale"); got.CardState != domain.CardStateSyncFailed || !strings.Contains(got.CardError, "cancelled") {
		t.Fatalf("state = %q (%s)", got.CardState, got.CardError)
	}
	var item domain.BotInteraction
	if err := store.DB.Where("delivery_id = ? AND action = ?", "w-stale", botinteraction.ActionGateFollowUp).First(&item).Error; err != nil || item.Status != domain.BotCancelled {
		t.Fatalf("interaction = %+v %v", item, err)
	}
}

// When sync retries run out while a chat-origin follow-up is still queued on
// the bot connection, the queued message is cancelled with the card, so it
// is never posted after the card ends sync_failed (review F6).
func TestWeComGateFollowUpRetriesExhaustedCancelsQueued(t *testing.T) {
	svc, store, _ := wecomFollowUpFixture(t, true, func(b *domain.NotificationBot) { b.InteractionEnabled = true })
	weComBob := domain.RunActor{Kind: domain.RunActorUser, Name: "Bob", Channel: domain.BotChannelWeCom, UserID: 7}
	wecomFollowUpCard(t, store, "w-exhaust", weComBob, func(d *domain.NotificationDelivery) { d.Origin = domain.NotificationOriginChat })
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatalf("sync = %v %v", ok, err)
	}
	// The click check fails from now on (a retryable result) and this is
	// the last sync attempt.
	failClicks := errors.New("click lookup failed")
	if err := store.DB.Callback().Query().Before("gorm:query").Register("test:fail_card_clicks", func(db *gorm.DB) {
		if db.Statement.Table == "bot_interactions" && db.Statement.Distinct {
			db.AddError(failClicks)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.DB.Model(&domain.NotificationDelivery{}).Where("id = ?", "w-exhaust").Updates(map[string]any{"card_next_at": time.Now().UTC().Add(-time.Second), "card_attempts": cardSyncMaxAttempts - 1}).Error; err != nil {
		t.Fatal(err)
	}
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatalf("sync = %v %v", ok, err)
	}
	if got := cardState(t, store, "w-exhaust"); got.CardState != domain.CardStateSyncFailed || !strings.Contains(got.CardError, "retries exhausted") {
		t.Fatalf("state = %q (%s)", got.CardState, got.CardError)
	}
	var item domain.BotInteraction
	if err := store.DB.Where("delivery_id = ? AND action = ?", "w-exhaust", botinteraction.ActionGateFollowUp).First(&item).Error; err != nil || item.Status != domain.BotCancelled {
		t.Fatalf("interaction = %+v %v", item, err)
	}
}
