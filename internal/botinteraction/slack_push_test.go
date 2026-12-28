package botinteraction

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

// slackPostOK answers chat.postMessage with increasing ts values and
// conversations.open with a DM channel.
func slackPostOK(method string, body map[string]any, n int) (int, map[string]any, http.Header) {
	switch method {
	case "conversations.open":
		return 200, map[string]any{"ok": true, "channel": map[string]any{"id": "D0DM" + body["users"].(string)}}, nil
	case "chat.postMessage":
		return 200, map[string]any{"ok": true, "ts": "1700000000.000" + strconv.Itoa(n)}, nil
	}
	return 200, map[string]any{"ok": true}, nil
}

func TestSlackPushCardToChannel(t *testing.T) {
	rec := newSlackAPIRecorder(t, slackPostOK)
	card := &PushCard{DeliveryID: "d-1", Title: "Gate", Tag: "Awaiting human confirmation", Actions: []PushCardAction{{Key: "approve"}, {Key: "retry"}}}
	res := rec.channel().Push(context.Background(), slackBot(), Credential{Secret: testSlackSecret()}, OutboundMessage{ChatID: "C0CHAN", ChatType: "group", Text: "plain", Card: card})
	if res.Outcome != Delivered || res.PlatformMessageID != "C0CHAN:1700000000.0001" {
		t.Fatalf("push = %+v", res)
	}
	calls := rec.recorded()
	if len(calls) != 1 || calls[0].Method != "chat.postMessage" {
		t.Fatalf("calls = %+v", calls)
	}
	body := calls[0].Body
	if body["channel"] != "C0CHAN" || body["thread_ts"] != nil || !strings.Contains(body["text"].(string), "Gate") {
		t.Fatalf("body = %v", body)
	}
	raw, _ := json.Marshal(body["blocks"])
	if !strings.Contains(string(raw), "lf1:approve:d-1") || !strings.Contains(string(raw), "lf1:retry:d-1") {
		t.Fatalf("blocks = %s", raw)
	}
}

// A bound member target (U…) opens the bot DM first; the stored id is the
// DM channel, which chat.update can edit later.
func TestSlackPushToBoundMemberOpensDM(t *testing.T) {
	rec := newSlackAPIRecorder(t, slackPostOK)
	res := rec.channel().Push(context.Background(), slackBot(), Credential{Secret: testSlackSecret()}, OutboundMessage{ChatID: "U0ALICE", ChatType: "single", Text: "Run finished"})
	if res.Outcome != Delivered || res.PlatformMessageID != "D0DMU0ALICE:1700000000.0001" {
		t.Fatalf("push = %+v", res)
	}
	calls := rec.recorded()
	if len(calls) != 2 || calls[0].Method != "conversations.open" || calls[0].Body["users"] != "U0ALICE" || calls[1].Body["channel"] != "D0DMU0ALICE" {
		t.Fatalf("calls = %+v", calls)
	}
	// A failing conversations.open sent nothing and is safe to retry.
	failing := newSlackAPIRecorder(t, func(method string, _ map[string]any, _ int) (int, map[string]any, http.Header) {
		return 500, map[string]any{}, nil
	})
	if res := failing.channel().Push(context.Background(), slackBot(), Credential{Secret: testSlackSecret()}, OutboundMessage{ChatID: "U0ALICE", Text: "x"}); res.Outcome != NotDelivered || !res.Retryable {
		t.Fatalf("open failure = %+v", res)
	}
}

// Reminders and progress go into the run thread: either the thread of the
// target ("<channel>:<ts>", a /task thread) or Route.MessageID. Long text
// is chunked, every chunk in the same thread.
func TestSlackPushThreadAndChunks(t *testing.T) {
	rec := newSlackAPIRecorder(t, slackPostOK)
	ch := rec.channel()
	cred := Credential{Secret: testSlackSecret()}
	res := ch.Push(context.Background(), slackBot(), cred, OutboundMessage{ChatID: "C0CHAN:1600000000.0001", ChatType: "group", Text: "progress"})
	if res.Outcome != Delivered {
		t.Fatalf("push = %+v", res)
	}
	reminder := ch.Push(context.Background(), slackBot(), cred, OutboundMessage{ChatID: "C0CHAN", Text: strings.Repeat("a", SlackMaxTextLength+10), Route: ReplyRoute{MessageID: "1500000000.0009"}})
	if reminder.Outcome != Delivered || reminder.PlatformMessageID != "C0CHAN:1700000000.0002" {
		t.Fatalf("reminder = %+v", reminder)
	}
	calls := rec.recorded()
	if len(calls) != 3 {
		t.Fatalf("calls = %+v", calls)
	}
	if calls[0].Body["channel"] != "C0CHAN" || calls[0].Body["thread_ts"] != "1600000000.0001" {
		t.Fatalf("thread target = %v", calls[0].Body)
	}
	for _, c := range calls[1:] {
		if c.Body["thread_ts"] != "1500000000.0009" {
			t.Fatalf("reminder chunk not threaded: %v", c.Body)
		}
	}
}

func TestSlackPushFailures(t *testing.T) {
	cred := Credential{Secret: testSlackSecret()}
	limited := newSlackAPIRecorder(t, func(string, map[string]any, int) (int, map[string]any, http.Header) {
		return 429, map[string]any{"ok": false, "error": "ratelimited"}, http.Header{"Retry-After": {"5"}}
	})
	if res := limited.channel().Push(context.Background(), slackBot(), cred, OutboundMessage{ChatID: "C0CHAN", Text: "x"}); res.Outcome != NotDelivered || !res.Retryable || res.Code != "429" {
		t.Fatalf("rate limited = %+v", res)
	}
	rejected := newSlackAPIRecorder(t, func(string, map[string]any, int) (int, map[string]any, http.Header) {
		return 200, map[string]any{"ok": false, "error": "not_in_channel"}, nil
	})
	if res := rejected.channel().Push(context.Background(), slackBot(), cred, OutboundMessage{ChatID: "C0CHAN", Text: "x"}); res.Outcome != Rejected || res.Code != "not_in_channel" {
		t.Fatalf("rejected = %+v", res)
	}
	none := newSlackAPIRecorder(t, nil)
	if res := none.channel().Push(context.Background(), slackBot(), cred, OutboundMessage{ChatID: " ", Text: "x"}); res.Outcome != Rejected || res.Code != "target_missing" {
		t.Fatalf("missing target = %+v", res)
	}
	if res := none.channel().Push(context.Background(), slackBot(), Credential{Secret: "xoxb-only"}, OutboundMessage{ChatID: "C0CHAN", Text: "x"}); res.Outcome != Rejected || res.Code != "credential_missing" || strings.Contains(res.SafeDetail, "xoxb") {
		t.Fatalf("missing credential = %+v", res)
	}
	if calls := none.recorded(); len(calls) != 0 {
		t.Fatalf("unexpected calls: %+v", calls)
	}
}

func TestSlackStartTaskThread(t *testing.T) {
	rec := newSlackAPIRecorder(t, slackPostOK)
	thread, err := rec.channel().StartTaskThread(context.Background(), Credential{Secret: testSlackSecret()}, "C0CHAN", "LoopForge `/task`: fix <login>")
	if err != nil || thread != "C0CHAN:1700000000.0001" {
		t.Fatalf("thread = %q %v", thread, err)
	}
	if body := rec.recorded()[0].Body; body["channel"] != "C0CHAN" || body["thread_ts"] != nil || body["text"] != "LoopForge `/task`: fix &lt;login&gt;" {
		t.Fatalf("starter = %v", body)
	}
	if _, err := rec.channel().StartTaskThread(context.Background(), Credential{Secret: testSlackSecret()}, "", "x"); err == nil {
		t.Fatal("empty channel accepted")
	}
}

func TestSlackChannelTargetIDs(t *testing.T) {
	for id, want := range map[string]bool{"C0123ABCD": true, "G0123ABCD": true, "D0123ABCD": false, "U0123ABCD": false, "C01": false, "c0123abcd": false, "C0123:ABC": false} {
		if got := SlackChannelTarget(id); got != want {
			t.Fatalf("%s: %v", id, got)
		}
	}
}
