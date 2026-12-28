package botinteraction

import (
	"agentflow/internal/credcrypt"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func slackClickEnvelope(id, actionID, responseURL string) map[string]any {
	return map[string]any{"type": "interactive", "envelope_id": id, "accepts_response_payload": false, "payload": map[string]any{
		"type": "block_actions", "api_app_id": "A0SLACKAPP", "team": map[string]any{"id": "T0TEAM"},
		"user": map[string]any{"id": "U1", "username": "alice", "name": "alice"}, "trigger_id": "trig-" + id,
		"response_url": responseURL,
		"container":    map[string]any{"type": "message", "message_ts": "1700.1", "channel_id": "C1"},
		"channel":      map[string]any{"id": "C1"}, "message": map[string]any{"ts": "1700.1"},
		"actions": []map[string]any{{"action_id": actionID, "value": actionID, "type": "button", "action_ts": "1700.2"}},
	}}
}

func connectSlack(t *testing.T, f *slackFake, sink InboundSink) *slackFakeSocket {
	t.Helper()
	conn, err := f.channel().Connect(context.Background(), slackBot(), Credential{Secret: testSlackSecret()}, sink)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return f.nextSocket(t)
}

// A button click is acked at once, becomes a card_action event with the
// action, delivery and response_url, and the accepted card replaces the
// buttons for the clicker. The handler sends nothing else (Q7).
func TestSlackBlockActionsClick(t *testing.T) {
	captureLog(t)
	f := newSlackFake(t)
	got := make(chan InboundEvent, 4)
	release := make(chan struct{})
	sock := connectSlack(t, f, func(_ context.Context, ev InboundEvent) (InboundAck, error) {
		got <- ev
		<-release
		card := &PushCard{DeliveryID: ev.DeliveryID, Title: "Gate", Actions: []PushCardAction{{Key: "approve"}}}
		card.Done("alice submitted \"Approve\"")
		return InboundAck{Accepted: true, InteractionID: "i1", Toast: "Received", Card: card}, nil
	})
	start := time.Now()
	sock.send(t, slackClickEnvelope("e1", "lf1:approve:d-9", f.srv.URL+"/hook/click"))
	ack := recv(t, sock.acks, "ack e1")
	// The ack does not wait for the sink (still blocked).
	if ack["envelope_id"] != "e1" || time.Since(start) > time.Second {
		t.Fatalf("ack = %v after %s", ack, time.Since(start))
	}
	ev := recv(t, got, "card event")
	close(release)
	if ev.MsgType != "card_action" || ev.Action != "approve" || ev.DeliveryID != "d-9" || ev.SenderID != "U1" || ev.ChatID != "C1" || ev.ChatType != "group" ||
		ev.CardChatID != "C1" || ev.TenantKey != "T0TEAM" || ev.AppID != "A0SLACKAPP" || ev.MessageID != "card:trig-e1" ||
		ev.Route.Webhook != f.srv.URL+"/hook/click" || !ev.Route.Ephemeral || ev.Route.ExpiresAt.IsZero() {
		t.Fatalf("event = %+v", ev)
	}
	hook := recv(t, f.hooks, "card replace")
	raw, _ := json.Marshal(hook["blocks"])
	if hook["replace_original"] != true || strings.Contains(string(raw), `"actions"`) || !strings.Contains(string(raw), "submitted") {
		t.Fatalf("replace = %v", hook)
	}
	select {
	case p := <-f.posts:
		t.Fatalf("handler posted: %v", p)
	case u := <-f.updates:
		t.Fatalf("handler edited the card itself: %v", u)
	case <-time.After(300 * time.Millisecond):
	}
}

// Refusals (not bound, no permission, stale card) reach only the clicker;
// the card stays unchanged.
func TestSlackBlockActionsRefusalIsEphemeral(t *testing.T) {
	captureLog(t)
	f := newSlackFake(t)
	sock := connectSlack(t, f, func(_ context.Context, ev InboundEvent) (InboundAck, error) {
		if ev.DeliveryID == "stale" {
			return InboundAck{Ignored: "card_stale", Toast: slackCardStale}, nil
		}
		return InboundAck{Ignored: "not_member", Toast: "Link your platform account in a private chat with the bot first."}, nil
	})
	sock.send(t, slackClickEnvelope("e1", "lf1:approve:d-9", f.srv.URL+"/hook/a"))
	recv(t, sock.acks, "ack e1")
	hook := recv(t, f.hooks, "refusal")
	if hook["response_type"] != "ephemeral" || hook["replace_original"] != false || !strings.Contains(hook["text"].(string), "Link your platform account") {
		t.Fatalf("refusal = %v", hook)
	}
	sock.send(t, slackClickEnvelope("e2", "lf1:cancel:stale", f.srv.URL+"/hook/b"))
	recv(t, sock.acks, "ack e2")
	hook = recv(t, f.hooks, "stale")
	if hook["response_type"] != "ephemeral" || hook["text"] != slackCardStale {
		t.Fatalf("stale = %v", hook)
	}
	// An id the platform did not issue never reaches the sink.
	sock.send(t, slackClickEnvelope("e3", "other_app_button", f.srv.URL+"/hook/c"))
	recv(t, sock.acks, "ack e3")
	hook = recv(t, f.hooks, "unknown")
	if hook["text"] != slackCardStale {
		t.Fatalf("unknown = %v", hook)
	}
}

// Retry opens the note modal (views.open with the click's trigger_id) and
// does not act; submitting the modal retries with the note.
func TestSlackRetryModalAndSubmit(t *testing.T) {
	captureLog(t)
	f := newSlackFake(t)
	got := make(chan InboundEvent, 4)
	sock := connectSlack(t, f, func(_ context.Context, ev InboundEvent) (InboundAck, error) {
		got <- ev
		return InboundAck{Accepted: true, InteractionID: "i2"}, nil
	})
	sock.send(t, slackClickEnvelope("e1", "lf1:retry:d-9", f.srv.URL+"/hook/r"))
	recv(t, sock.acks, "ack e1")
	view := recv(t, f.views, "views.open")
	modal, _ := view["view"].(map[string]any)
	if view["trigger_id"] != "trig-e1" || modal["callback_id"] != "lf1:retry:d-9" {
		t.Fatalf("views.open = %v", view)
	}
	select {
	case ev := <-got:
		t.Fatalf("retry click acted before the modal: %+v", ev)
	case <-time.After(200 * time.Millisecond):
	}
	var origin slackCardOrigin
	if err := json.Unmarshal([]byte(modal["private_metadata"].(string)), &origin); err != nil || origin.Channel != "C1" || origin.ResponseURL != f.srv.URL+"/hook/r" {
		t.Fatalf("metadata = %v %v", modal["private_metadata"], err)
	}
	sock.send(t, map[string]any{"type": "interactive", "envelope_id": "e2", "payload": map[string]any{
		"type": "view_submission", "api_app_id": "A0SLACKAPP", "team": map[string]any{"id": "T0TEAM"},
		"user": map[string]any{"id": "U1", "username": "alice"}, "trigger_id": "trig-e2",
		"view": map[string]any{"id": "V1", "callback_id": "lf1:retry:d-9", "private_metadata": modal["private_metadata"],
			"state": map[string]any{"values": map[string]any{SlackModalNoteBlock: map[string]any{SlackModalNoteAction: map[string]any{"type": "plain_text_input", "value": "flaky network"}}}}},
	}})
	ack := recv(t, sock.acks, "ack e2")
	if ack["envelope_id"] != "e2" || ack["payload"] != nil {
		// An empty ack closes the modal.
		t.Fatalf("submit ack = %v", ack)
	}
	ev := recv(t, got, "retry event")
	if ev.Action != "retry" || ev.DeliveryID != "d-9" || ev.Text != "flaky network" || ev.ChatID != "C1" || ev.Route.Webhook != f.srv.URL+"/hook/r" || ev.MessageID != "card:trig-e2" {
		t.Fatalf("retry = %+v", ev)
	}
}

// slackCardFixture stores a project, a Slack bot locked to its workspace,
// a waiting run and a delivery of its gate card.
func slackCardFixture(t *testing.T, targetType, targetID string) (*repo.Store, domain.NotificationBot, domain.NotificationDelivery) {
	t.Helper()
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	store.PutUser(domain.User{ID: 42, LoginName: "owner", ChineseName: "owner"})
	store.PutUser(domain.User{ID: 43, LoginName: "member", ChineseName: "member"})
	store.PutUser(domain.User{ID: 44, LoginName: "viewer", ChineseName: "viewer"})
	store.PutProject(domain.Project{ID: "p", Key: "LOOP", OwnerID: 42, Members: []domain.ProjectMember{{UserID: 43, Role: "member"}, {UserID: 44, Role: "viewer"}}})
	bot := domain.NotificationBot{ID: "cfg-slack", Channel: domain.BotChannelSlack, BotID: "A0SLACKAPP", ProjectID: "p", OwnerID: 42, Enabled: true, InteractionEnabled: true,
		TenantKey: "T0TEAM", TenantState: domain.BotTenantLocked, TenantExpected: "T0TEAM"}
	if _, err := store.SaveNotificationBotChecked(bot, testSlackSecret(), nil); err != nil {
		t.Fatal(err)
	}
	bot, _ = store.NotificationBot(bot.ID)
	bindClarifyTestUser(t, store, bot, "U0MEMBER", 43)
	bindClarifyTestUser(t, store, bot, "U0VIEWER", 44)
	run := domain.Run{ID: "run-s", Status: "waiting",
		WorkflowSnapshot: domain.WorkflowDefinition{Name: "SOP", Nodes: []domain.WorkflowNode{{ID: "n", Name: "Gate", Type: "approval"}}},
		ExecutionContext: domain.TelemetryContext{ProjectID: "p"},
		Nodes:            map[string]*domain.NodeRun{"n": {NodeID: "n", Status: "waiting_approval", Attempt: 1}}}
	if err := store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	delivery := domain.NotificationDelivery{ID: "d-slack", ProjectID: "p", BotID: bot.ID, RunID: run.ID, NodeID: "n", SourceName: "Gate", EventType: "waiting", Attempt: 1,
		TargetID: targetID, TargetType: targetType, Content: "need approval", Status: "sent", PlatformMessageID: "C0CHAN:1700.1", CreatedAt: now, NextAttemptAt: now}
	if err := store.CreateNotificationDelivery(delivery); err != nil {
		t.Fatal(err)
	}
	return store, bot, delivery
}

func slackCardEvent(sender, action, deliveryID, chat string) InboundEvent {
	return InboundEvent{Channel: ChannelSlack, AppID: "A0SLACKAPP", TenantKey: "T0TEAM", EventID: "env-" + sender + action, MessageID: "card:" + sender + action,
		SenderID: sender, ChatID: "C0CHAN", ChatType: "group", MsgType: "card_action", Action: action, DeliveryID: deliveryID, CardChatID: chat,
		Route: ReplyRoute{RequestID: "trig", Webhook: "https://hooks.slack.com/actions/T/1/x", ExpiresAt: time.Now().Add(time.Hour), Ephemeral: true}}
}

// The common sink checks binding and project permission for a channel card
// and refuses a stale card at once; refusals carry no card (unchanged).
func TestSlackCardActionAccept(t *testing.T) {
	store, bot, delivery := slackCardFixture(t, "group", "C0CHAN")
	svc := New(store)
	ctx := context.Background()

	for _, tc := range []struct{ sender, ignored string }{{"U0STRANGER", "not_member"}, {"U0VIEWER", "not_member"}} {
		ack, err := svc.accept(ctx, bot, slackCardEvent(tc.sender, "approve", delivery.ID, "C0CHAN"))
		if err != nil || ack.Accepted || ack.Ignored != tc.ignored || ack.Card != nil || ack.Toast == "" {
			t.Fatalf("%s: ack = %+v %v", tc.sender, ack, err)
		}
	}
	ack, err := svc.accept(ctx, bot, slackCardEvent("U0MEMBER", "approve", delivery.ID, "C0CHAN"))
	if err != nil || !ack.Accepted || ack.Card == nil || ack.Card.Status == "" || len(ack.Card.Actions) != 0 {
		t.Fatalf("member ack = %+v %v", ack, err)
	}
	item, err := store.BotInteraction(ack.InteractionID)
	if err != nil || item.Action != "approve" || item.DeliveryID != delivery.ID || !credcrypt.IsSealed(item.ReplyRoute) {
		t.Fatalf("queued = %+v %v", item, err)
	}
	// Unknown delivery and a gate that no longer waits: "no longer valid".
	ack, _ = svc.accept(ctx, bot, slackCardEvent("U0MEMBER", "approve", "missing", "C0CHAN"))
	if ack.Ignored != "card_stale" || ack.Toast != slackCardStale || ack.Card != nil {
		t.Fatalf("unknown delivery ack = %+v", ack)
	}
	run, _ := store.RunState("run-s")
	run.Nodes["n"].Status = "completed"
	if err := store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	ev := slackCardEvent("U0MEMBER", "retry", delivery.ID, "C0CHAN")
	ev.MessageID = "card:second"
	ack, _ = svc.accept(ctx, bot, ev)
	if ack.Ignored != "card_stale" || ack.Toast != slackCardStale || ack.Accepted {
		t.Fatalf("stale ack = %+v", ack)
	}
}
