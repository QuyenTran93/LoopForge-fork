package botinteraction

import (
	"agentflow/internal/domain"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// slackAPIRecorder is a Slack Web API fake: every call is recorded and
// answered from respond (method → status, body, headers).
type slackAPIRecorder struct {
	srv     *httptest.Server
	mu      sync.Mutex
	calls   []slackRecordedCall
	respond func(method string, body map[string]any, n int) (int, map[string]any, http.Header)
}

type slackRecordedCall struct {
	Method string
	Body   map[string]any
}

func newSlackAPIRecorder(t *testing.T, respond func(method string, body map[string]any, n int) (int, map[string]any, http.Header)) *slackAPIRecorder {
	r := &slackAPIRecorder{respond: respond}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "Bearer "+testSlackBotToken {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid_auth"})
			return
		}
		method := strings.TrimPrefix(req.URL.Path, "/api/")
		var body map[string]any
		_ = json.NewDecoder(req.Body).Decode(&body)
		r.mu.Lock()
		r.calls = append(r.calls, slackRecordedCall{Method: method, Body: body})
		n := 0
		for _, c := range r.calls {
			if c.Method == method {
				n++
			}
		}
		r.mu.Unlock()
		status, out, headers := 200, map[string]any{"ok": true}, http.Header(nil)
		if r.respond != nil {
			status, out, headers = r.respond(method, body, n)
		}
		for k, v := range headers {
			w.Header()[k] = v
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *slackAPIRecorder) channel() *slackChannel { return newSlackChannelAt(r.srv.URL + "/api") }

func (r *slackAPIRecorder) recorded() []slackRecordedCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]slackRecordedCall(nil), r.calls...)
}

func jsonRoundTrip(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	_ = json.Unmarshal(raw, &out)
	return out
}

func slackButtons(t *testing.T, blocks []map[string]any) []map[string]any {
	t.Helper()
	for _, b := range blocks {
		if b["type"] == "actions" {
			out := []map[string]any{}
			for _, e := range jsonRoundTrip(t, b["elements"]).([]any) {
				out = append(out, e.(map[string]any))
			}
			return out
		}
	}
	return nil
}

// Snapshot of the approval card: header, body, details link and the
// buttons of a waiting approval node with a rework target.
func TestSlackCardBlocksSnapshot(t *testing.T) {
	card := &PushCard{
		DeliveryID: "d-1", Title: "Review <PR>", Tag: "Awaiting human confirmation",
		Reason: "needs a & b", Required: "Approve or rework", Rows: [][2]string{{"Rework to", "Implement"}},
		DetailsURL: "https://lf.example/#/runs/r1",
		Actions:    []PushCardAction{{Key: "approve", Text: "Approve"}, {Key: "retry", Text: "Retry", Danger: true}, {Key: "reject", Text: "Rework", Danger: true}, {Key: "cancel", Text: "Cancel"}},
	}
	got, _ := json.Marshal(slackCardBlocks(card))
	want := `[{"text":{"emoji":true,"text":"Awaiting human confirmation: Review \u003cPR\u003e","type":"plain_text"},"type":"header"},` +
		`{"text":{"text":"*Reason:* needs a \u0026amp; b\n*Action needed:* Approve or rework\n*Rework to:* Implement\n\u003chttps://lf.example/#/runs/r1|View details\u003e","type":"mrkdwn"},"type":"section"},` +
		`{"block_id":"lf_actions","elements":[` +
		`{"action_id":"lf1:approve:d-1","style":"primary","text":{"emoji":true,"text":"Approve","type":"plain_text"},"type":"button","value":"lf1:approve:d-1"},` +
		`{"action_id":"lf1:retry:d-1","text":{"emoji":true,"text":"Retry","type":"plain_text"},"type":"button","value":"lf1:retry:d-1"},` +
		`{"action_id":"lf1:reject:d-1","text":{"emoji":true,"text":"Rework","type":"plain_text"},"type":"button","value":"lf1:reject:d-1"},` +
		`{"action_id":"lf1:cancel:d-1","style":"danger","text":{"emoji":true,"text":"Cancel","type":"plain_text"},"type":"button","value":"lf1:cancel:d-1"}` +
		`],"type":"actions"}]`
	if string(got) != want {
		t.Fatalf("blocks snapshot\n got: %s\nwant: %s", got, want)
	}
}

// Every action set ActionsForDelivery can offer becomes buttons whose ids
// decode back to action + delivery.
func TestSlackCardBlocksActionCombinations(t *testing.T) {
	for _, keys := range [][]string{
		{"approve", "retry", "reject", "cancel"},
		{"approve", "cancel"},
		{"retry", "decline"},
		{"retry", "pass", "cancel"},
		{"resume", "cancel"},
		{"answer"},
	} {
		card := &PushCard{DeliveryID: "delivery-42", Title: "Gate", Tag: "Execution failed"}
		for _, k := range keys {
			card.Actions = append(card.Actions, PushCardAction{Key: k})
		}
		buttons := slackButtons(t, slackCardBlocks(card))
		if len(buttons) != len(keys) {
			t.Fatalf("%v: buttons = %v", keys, buttons)
		}
		for i, b := range buttons {
			action, delivery, ok := ParseSlackCardActionID(b["action_id"].(string))
			if !ok || action != keys[i] || delivery != "delivery-42" || b["value"] != b["action_id"] {
				t.Fatalf("%v: button %d = %v", keys, i, b)
			}
			label := b["text"].(map[string]any)["text"].(string)
			if label != pushCardActionLabel(keys[i]) {
				t.Fatalf("%v: label = %q", keys, label)
			}
			switch keys[i] {
			case "approve":
				if b["style"] != "primary" {
					t.Fatalf("approve style = %v", b["style"])
				}
			case "cancel", "decline":
				if b["style"] != "danger" {
					t.Fatalf("%s style = %v", keys[i], b["style"])
				}
			default:
				if _, ok := b["style"]; ok {
					t.Fatalf("%s style = %v", keys[i], b["style"])
				}
			}
		}
	}
	// Unknown keys are dropped; a card without delivery has no buttons.
	if b := slackButtons(t, slackCardBlocks(&PushCard{DeliveryID: "d", Actions: []PushCardAction{{Key: "drop_tables"}}})); b != nil {
		t.Fatalf("unknown action rendered: %v", b)
	}
	if b := slackButtons(t, slackCardBlocks(&PushCard{Actions: []PushCardAction{{Key: "approve"}}})); b != nil {
		t.Fatalf("button without delivery: %v", b)
	}
}

// A resolved card has no actions block and shows status + actor in context.
func TestSlackResolvedCardBlocks(t *testing.T) {
	card := &PushCard{DeliveryID: "d-1", Title: "Gate", Tag: "Awaiting human confirmation", Actions: []PushCardAction{{Key: "approve"}}}
	card.Resolve(domain.GateCardResolution{Outcome: domain.CardOutcomeApproved, Actor: domain.RunActor{Kind: domain.RunActorUser, Channel: "web", Name: "Alice"}, Language: "en", At: time.Now()})
	blocks := slackCardBlocks(card)
	if slackButtons(t, blocks) != nil {
		t.Fatalf("resolved card kept buttons: %v", blocks)
	}
	last := jsonRoundTrip(t, blocks[len(blocks)-1]).(map[string]any)
	text := last["elements"].([]any)[0].(map[string]any)["text"].(string)
	if last["type"] != "context" || text != slackEscape(CardStatusText(domain.GateCardResolution{Outcome: domain.CardOutcomeApproved, Actor: domain.RunActor{Kind: domain.RunActorUser, Channel: "web", Name: "Alice"}, Language: "en"})) {
		t.Fatalf("context = %v", last)
	}
	if !strings.Contains(text, "Alice") || !strings.Contains(text, "(Web)") {
		t.Fatalf("status = %q", text)
	}
	head := jsonRoundTrip(t, blocks[0]).(map[string]any)["text"].(map[string]any)["text"]
	if head != "Handled: Gate" {
		t.Fatalf("header = %v", head)
	}
}

func TestSlackNoteModal(t *testing.T) {
	retry := jsonRoundTrip(t, slackNoteModal("retry", "d-7")).(map[string]any)
	if retry["type"] != "modal" || retry["callback_id"] != "lf1:retry:d-7" {
		t.Fatalf("retry modal = %v", retry)
	}
	input := retry["blocks"].([]any)[0].(map[string]any)
	element := input["element"].(map[string]any)
	if input["block_id"] != SlackModalNoteBlock || input["optional"] != true || element["action_id"] != SlackModalNoteAction || element["multiline"] != true || element["type"] != "plain_text_input" {
		t.Fatalf("retry input = %v", input)
	}
	if title := retry["title"].(map[string]any)["text"].(string); len([]rune(title)) > 24 {
		t.Fatalf("title too long: %q", title)
	}
	answer := jsonRoundTrip(t, slackNoteModal("answer", "d-7")).(map[string]any)
	if answer["callback_id"] != "lf1:answer:d-7" || answer["blocks"].([]any)[0].(map[string]any)["optional"] != false {
		t.Fatalf("answer modal = %v", answer)
	}
	var p SlackInteraction
	_ = json.Unmarshal([]byte(`{"type":"view_submission","view":{"callback_id":"lf1:retry:d-7","state":{"values":{"lf_note":{"note":{"type":"plain_text_input","value":"  flaky test  "}}}}}}`), &p)
	if note := slackModalNote(p); note != "flaky test" {
		t.Fatalf("note = %q", note)
	}
}

func TestSlackUpdateCard(t *testing.T) {
	res := domain.GateCardResolution{Outcome: domain.CardOutcomeApproved, Actor: domain.RunActor{Kind: domain.RunActorUser, Channel: "web", Name: "Alice"}, Language: "en", At: time.Now()}
	delivery := domain.NotificationDelivery{ID: "d-1", PlatformMessageID: "C1:1700000000.0001"}
	cred := Credential{Secret: testSlackSecret()}
	cases := []struct {
		name    string
		status  int
		body    map[string]any
		header  http.Header
		outcome CardUpdateOutcome
		detail  string
	}{
		{"ok", 200, map[string]any{"ok": true}, nil, CardUpdated, ""},
		{"message_not_found", 200, map[string]any{"ok": false, "error": "message_not_found"}, nil, CardUpdatePermanent, "message_not_found"},
		{"cant_update_message", 200, map[string]any{"ok": false, "error": "cant_update_message"}, nil, CardUpdatePermanent, "cant_update_message"},
		{"ratelimited", 429, map[string]any{"ok": false, "error": "ratelimited"}, http.Header{"Retry-After": {"30"}}, CardUpdateRetryable, "Retry-After 30s"},
		{"server error", 503, map[string]any{}, nil, CardUpdateRetryable, "will retry"},
		{"invalid_auth", 200, map[string]any{"ok": false, "error": "invalid_auth"}, nil, CardUpdatePermanent, "invalid_auth"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := newSlackAPIRecorder(t, func(string, map[string]any, int) (int, map[string]any, http.Header) {
				return tc.status, tc.body, tc.header
			})
			card := &PushCard{DeliveryID: "d-1", Title: "Gate", Tag: "Awaiting human confirmation", Actions: []PushCardAction{{Key: "approve"}}}
			out := rec.channel().UpdateCard(context.Background(), slackBot(), cred, delivery, card, res)
			if out.Outcome != tc.outcome || !strings.Contains(out.SafeDetail, tc.detail) {
				t.Fatalf("outcome = %+v", out)
			}
			if strings.Contains(out.SafeDetail, "xoxb-") {
				t.Fatalf("detail leaked token: %q", out.SafeDetail)
			}
			calls := rec.recorded()
			if len(calls) != 1 || calls[0].Method != "chat.update" {
				t.Fatalf("calls = %+v", calls)
			}
			body := calls[0].Body
			if body["channel"] != "C1" || body["ts"] != "1700000000.0001" {
				t.Fatalf("chat.update target = %v", body)
			}
			raw, _ := json.Marshal(body["blocks"])
			if strings.Contains(string(raw), `"actions"`) || !strings.Contains(string(raw), `"context"`) || !strings.Contains(string(raw), "Alice") {
				t.Fatalf("chat.update blocks = %s", raw)
			}
		})
	}
	// A malformed message id or missing tokens never call Slack.
	rec := newSlackAPIRecorder(t, nil)
	for _, bad := range []domain.NotificationDelivery{{ID: "d", PlatformMessageID: ""}, {ID: "d", PlatformMessageID: "C1"}, {ID: "d", PlatformMessageID: ":123.4"}} {
		if out := rec.channel().UpdateCard(context.Background(), slackBot(), cred, bad, nil, res); out.Outcome != CardUpdatePermanent {
			t.Fatalf("%q: %+v", bad.PlatformMessageID, out)
		}
	}
	if out := rec.channel().UpdateCard(context.Background(), slackBot(), Credential{Secret: "nope"}, delivery, nil, res); out.Outcome != CardUpdatePermanent {
		t.Fatalf("bad credential: %+v", out)
	}
	if calls := rec.recorded(); len(calls) != 0 {
		t.Fatalf("unexpected calls: %+v", calls)
	}
	// Transport failure is retryable.
	closed := newSlackAPIRecorder(t, nil)
	ch := closed.channel()
	closed.srv.Close()
	if out := ch.UpdateCard(context.Background(), slackBot(), cred, delivery, nil, res); out.Outcome != CardUpdateRetryable {
		t.Fatalf("transport: %+v", out)
	}
}

func TestSlackChannelIsCardUpdaterAndPushSender(t *testing.T) {
	var ch Channel = newSlackChannel()
	if _, ok := ch.(CardUpdater); !ok {
		t.Fatal("slack channel must implement CardUpdater")
	}
	if _, ok := ch.(PushSender); !ok {
		t.Fatal("slack channel must implement PushSender")
	}
	if _, ok := ch.(SlackTaskThreadStarter); !ok {
		t.Fatal("slack channel must start /task threads")
	}
}
