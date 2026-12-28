package notification

import (
	"agentflow/internal/botinteraction"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const testSlackBotToken = "xoxb-fake-bot-token-wxyz"

func testSlackSecret() string {
	return botinteraction.SlackCredential{AppToken: "xapp-fake-app-token-abcd", BotToken: testSlackBotToken}.Encode()
}

// fakeSlackWebAPI records Slack Web API calls (no real network).
type fakeSlackWebAPI struct {
	srv   *httptest.Server
	mu    sync.Mutex
	calls []slackCall
	// updateError, when set, is the error chat.update answers with.
	updateError string
}

type slackCall struct {
	method string
	body   map[string]any
}

func newFakeSlackWebAPI(t *testing.T) *fakeSlackWebAPI {
	f := &fakeSlackWebAPI{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testSlackBotToken {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid_auth"})
			return
		}
		method := strings.TrimPrefix(r.URL.Path, "/api/")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.calls = append(f.calls, slackCall{method, body})
		n := len(f.calls)
		updateError := f.updateError
		f.mu.Unlock()
		out := map[string]any{"ok": true}
		switch method {
		case "conversations.open":
			out["channel"] = map[string]any{"id": "D0DM"}
		case "chat.postMessage":
			out["ts"] = "1700000000.00" + strconv.Itoa(10+n)
		case "chat.update":
			if updateError != "" {
				out = map[string]any{"ok": false, "error": updateError}
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeSlackWebAPI) byMethod(method string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []map[string]any{}
	for _, c := range f.calls {
		if c.method == method {
			out = append(out, c.body)
		}
	}
	return out
}

func slackSyncFixture(t *testing.T) (*Service, *fakeSlackWebAPI, domain.NotificationBot) {
	t.Helper()
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	store.PutUser(domain.User{ID: 42, LoginName: "owner"})
	store.PutUser(domain.User{ID: 43, LoginName: "member", ChineseName: "Alice"})
	store.PutProject(domain.Project{ID: "p", OwnerID: 42, Members: []domain.ProjectMember{{UserID: 43, Role: "member"}}})
	svc := New(store)
	svc.PublicURL = "https://platform.example"
	fake := newFakeSlackWebAPI(t)
	svc.Interactions.RegisterChannel(botinteraction.NewSlackChannelAt(fake.srv.URL + "/api"))
	bot := domain.NotificationBot{ID: "cfg-slack", ProjectID: "p", OwnerID: 42, Name: "S", Channel: domain.BotChannelSlack, BotID: "A0SLACK", Enabled: true, InteractionEnabled: true,
		TenantKey: "T0TEAM", TenantState: domain.BotTenantLocked, TenantExpected: "T0TEAM"}
	if err := store.SaveNotificationBot(bot, testSlackSecret()); err != nil {
		t.Fatal(err)
	}
	bot, _ = store.NotificationBot(bot.ID)
	now := time.Now().UTC()
	token, err := store.NewBotBindingChallenge(bot, "U0MEMBER", now, true)
	if err != nil {
		t.Fatal(err)
	}
	code, err := store.ClaimBotBindingChallenge(token, 43, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ConfirmBotUserBinding(bot, "U0MEMBER", code, now); err != nil {
		t.Fatal(err)
	}
	return svc, fake, bot
}

// E2E (simulated): gate waiting → Slack card in the member's DM → reminder
// in the card's thread → the gate is approved on the web → the card sync
// edits the Slack card exactly once with chat.update, buttons removed and
// "approved … by Alice (Web)".
func TestSlackGateCardSyncAfterWebApproval(t *testing.T) {
	svc, fake, bot := slackSyncFixture(t)
	target, err := svc.VerifyPushTarget(context.Background(), bot, "U0MEMBER")
	if err != nil {
		t.Fatal(err)
	}
	bot.Target = &target
	if err := svc.Store.SaveNotificationBot(bot, ""); err != nil {
		t.Fatal(err)
	}
	bot, _ = svc.Store.NotificationBot(bot.ID)
	trialPosts := len(fake.byMethod("chat.postMessage"))
	if trialPosts != 1 || len(fake.byMethod("conversations.open")) != 1 {
		t.Fatalf("trial: %+v", fake.calls)
	}

	run := putPushRun(t, svc, bot, "gate.waiting")
	run.ExecutionContext.Language = "en"
	if err := svc.Store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	drain(t, svc)
	posts := fake.byMethod("chat.postMessage")
	if len(posts) != trialPosts+1 {
		t.Fatalf("posts = %v", posts)
	}
	cardPost := posts[len(posts)-1]
	raw, _ := json.Marshal(cardPost["blocks"])
	if cardPost["channel"] != "D0DM" || cardPost["thread_ts"] != nil || !strings.Contains(string(raw), `"actions"`) || !strings.Contains(string(raw), "lf1:approve:") {
		t.Fatalf("card post = %v", cardPost)
	}
	card := deliveries(t, svc)["waiting"]
	if card.Status != "sent" || card.CardState != domain.CardStateOpen || !strings.HasPrefix(card.PlatformMessageID, "D0DM:1700000000.") {
		t.Fatalf("card delivery = %+v", card)
	}
	_, cardTS, _ := strings.Cut(card.PlatformMessageID, ":")

	// A reminder for the same run goes into the thread of the card.
	now := time.Now().UTC()
	reminder := domain.NotificationDelivery{ID: "reminder-1", ProjectID: "p", BotID: bot.ID, RunID: run.ID, NodeID: "a", Attempt: 1, EventType: domain.NotificationEventWaitingReminder, SourceName: "节点a",
		TargetID: card.TargetID, TargetType: card.TargetType, Content: "still waiting", Status: "pending", CreatedAt: now, NextAttemptAt: now.Add(-time.Second)}
	if err := svc.Store.CreateNotificationDelivery(reminder); err != nil {
		t.Fatal(err)
	}
	drain(t, svc)
	posts = fake.byMethod("chat.postMessage")
	if last := posts[len(posts)-1]; last["thread_ts"] != cardTS || last["blocks"] != nil {
		t.Fatalf("reminder post = %v (card ts %s)", last, cardTS)
	}

	// The gate is approved on the web: the engine records gate.approved with
	// the web actor, which queues the card for sync.
	run, _ = svc.Store.RunState(run.ID)
	run.Nodes["a"].Status = "succeeded"
	run.Status = "running"
	run.Events = append(run.Events, domain.RunEvent{ID: "approved", NodeID: "a", Type: "gate.approved", Timestamp: time.Now().UTC(),
		Actor: &domain.RunActor{Kind: domain.RunActorUser, UserID: 43, Name: "Alice", Channel: "web"}})
	if err := svc.Store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.Store.NotificationDelivery(card.ID); got.CardState != domain.CardStateSyncPending {
		t.Fatalf("after approval: %q", got.CardState)
	}
	for i := 0; i < 3; i++ {
		if _, err := svc.SyncOneCard(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	updates := fake.byMethod("chat.update")
	if len(updates) != 1 {
		t.Fatalf("chat.update calls = %d, want 1", len(updates))
	}
	update := updates[0]
	raw, _ = json.Marshal(update["blocks"])
	if update["channel"] != "D0DM" || update["ts"] != cardTS || strings.Contains(string(raw), `"actions"`) ||
		!strings.Contains(string(raw), "approved") || !strings.Contains(string(raw), "by Alice (Web)") {
		t.Fatalf("chat.update = %v", update)
	}
	if got, _ := svc.Store.NotificationDelivery(card.ID); got.CardState != domain.CardStateSynced {
		t.Fatalf("after sync: %q (%s)", got.CardState, got.CardError)
	}
}

// A deleted Slack message cannot be edited: sync_failed, no retry.
func TestSlackGateCardSyncMessageNotFound(t *testing.T) {
	svc, fake, bot := slackSyncFixture(t)
	fake.updateError = "message_not_found"
	cardSyncRun(t, svc.Store, "run-gone", "running", "succeeded")
	now := time.Now().UTC()
	if err := svc.Store.CreateNotificationDelivery(domain.NotificationDelivery{ID: "card-gone", ProjectID: "p", BotID: bot.ID, RunID: "run-gone", NodeID: "gate", EventType: "waiting", Attempt: 1,
		SourceName: "Review", Status: "sent", TargetID: "C0CHAN", TargetType: "group", PlatformMessageID: "C0CHAN:1700.1", Content: "x", CardState: domain.CardStateOpen, CreatedAt: now, NextAttemptAt: now}); err != nil {
		t.Fatal(err)
	}
	res := domain.GateCardResolution{Outcome: domain.CardOutcomeApproved, Language: "en", Actor: domain.RunActor{Kind: domain.RunActorUser, Name: "Alice", Channel: "web"}}
	if err := svc.Store.MarkActionCardSyncPending("card-gone", res); err != nil {
		t.Fatal(err)
	}
	if ok, err := svc.SyncOneCard(context.Background()); !ok || err != nil {
		t.Fatal(ok, err)
	}
	got, _ := svc.Store.NotificationDelivery("card-gone")
	if got.CardState != domain.CardStateSyncFailed || !strings.Contains(got.CardError, "message_not_found") {
		t.Fatalf("state = %q (%s)", got.CardState, got.CardError)
	}
	if ok, _ := svc.SyncOneCard(context.Background()); ok {
		t.Fatal("failed card claimed again")
	}
	if n := len(fake.byMethod("chat.update")); n != 1 {
		t.Fatalf("chat.update calls = %d", n)
	}
}

// Slack channel Targets are entered by ID and verified with a trial post;
// the Target list shows them with the bound members.
func TestSlackChannelPushTarget(t *testing.T) {
	svc, fake, bot := slackSyncFixture(t)
	target, err := svc.VerifyPushTarget(context.Background(), bot, "C0CHANNEL1")
	if err != nil || target.ID != "C0CHANNEL1" || target.Type != "group" || target.VerifiedAt == nil {
		t.Fatalf("target = %+v %v", target, err)
	}
	if posts := fake.byMethod("chat.postMessage"); len(posts) != 1 || posts[0]["channel"] != "C0CHANNEL1" {
		t.Fatalf("trial = %v", posts)
	}
	bot.Target = &target
	if err := svc.Store.SaveNotificationBot(bot, ""); err != nil {
		t.Fatal(err)
	}
	bot, _ = svc.Store.NotificationBot(bot.ID)
	targets, err := svc.pushTargets(bot)
	if err != nil || len(targets) != 2 || targets[0].ID != "C0CHANNEL1" || targets[1].ID != "U0MEMBER" || !strings.HasPrefix(targets[1].Name, "DM · ") {
		t.Fatalf("targets = %+v %v", targets, err)
	}
	if _, err := svc.checkDeliveryTarget(bot, domain.NotificationDelivery{TargetID: "C0CHANNEL1", TargetType: "group"}); err != nil {
		t.Fatalf("channel target check = %v", err)
	}
	if _, err := svc.checkDeliveryTarget(bot, domain.NotificationDelivery{TargetID: "C0OTHER99", TargetType: "group"}); err == nil {
		t.Fatal("unverified channel accepted")
	}
	// A /task thread origin and a DM origin need no member binding; a DM
	// origin still needs the starter's project access.
	if _, err := svc.checkDeliveryTarget(bot, domain.NotificationDelivery{Origin: domain.NotificationOriginChat, TargetID: "C0CHAN:1700.1", TargetType: "group"}); err != nil {
		t.Fatalf("thread origin = %v", err)
	}
	if _, err := svc.checkDeliveryTarget(bot, domain.NotificationDelivery{Origin: domain.NotificationOriginChat, TargetID: "D0DM", TargetType: "single", OriginUserID: 43}); err != nil {
		t.Fatalf("dm origin = %v", err)
	}
	if _, err := svc.checkDeliveryTarget(bot, domain.NotificationDelivery{Origin: domain.NotificationOriginChat, TargetID: "D0DM", TargetType: "single", OriginUserID: 99}); err == nil {
		t.Fatal("dm origin without project access accepted")
	}
}
