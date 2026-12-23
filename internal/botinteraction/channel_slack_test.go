package botinteraction

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// slackFake is a Slack Web API + Socket Mode server.
type slackFake struct {
	t        *testing.T
	srv      *httptest.Server
	mu       sync.Mutex
	opens    int
	team     string
	appID    string
	appError string
	sockets  chan *slackFakeSocket
	posts    chan map[string]any
	hooks    chan map[string]any
	// views records views.open bodies; updates chat.update bodies.
	views   chan map[string]any
	updates chan map[string]any
	// postLimit > 0: chat.postMessage calls after that many are rate limited.
	postLimit int
	postCount int
	hookCount int
}

type slackFakeSocket struct {
	n      int
	ws     *websocket.Conn
	mu     sync.Mutex
	acks   chan map[string]any
	closed chan struct{}
}

func (s *slackFakeSocket) send(t *testing.T, v any) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ws.WriteJSON(v); err != nil {
		t.Fatalf("fake socket write: %v", err)
	}
}

func newSlackFake(t *testing.T) *slackFake {
	f := &slackFake{t: t, team: "T0TEAM", appID: "A0SLACKAPP", sockets: make(chan *slackFakeSocket, 8), posts: make(chan map[string]any, 32), hooks: make(chan map[string]any, 32), views: make(chan map[string]any, 8), updates: make(chan map[string]any, 8)}
	upgrader := websocket.Upgrader{}
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
	auth := func(r *http.Request, token string) bool { return r.Header.Get("Authorization") == "Bearer "+token }
	mux.HandleFunc("/api/auth.test", func(w http.ResponseWriter, r *http.Request) {
		if !auth(r, testSlackBotToken) {
			reply(w, map[string]any{"ok": false, "error": "invalid_auth"})
			return
		}
		f.mu.Lock()
		team := f.team
		f.mu.Unlock()
		reply(w, map[string]any{"ok": true, "team_id": team, "team": "Acme", "user_id": "UBOT", "bot_id": "B1"})
	})
	mux.HandleFunc("/api/bots.info", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		app := f.appID
		f.mu.Unlock()
		reply(w, map[string]any{"ok": true, "bot": map[string]any{"id": "B1", "app_id": app}})
	})
	mux.HandleFunc("/api/apps.connections.open", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		appErr := f.appError
		f.opens++
		n := f.opens
		f.mu.Unlock()
		if !auth(r, testSlackAppToken) {
			reply(w, map[string]any{"ok": false, "error": "invalid_auth"})
			return
		}
		if appErr != "" {
			reply(w, map[string]any{"ok": false, "error": appErr})
			return
		}
		reply(w, map[string]any{"ok": true, "url": "ws" + strings.TrimPrefix(f.srv.URL, "http") + "/ws?n=" + strconv.Itoa(n)})
	})
	mux.HandleFunc("/api/chat.postMessage", func(w http.ResponseWriter, r *http.Request) {
		if !auth(r, testSlackBotToken) {
			reply(w, map[string]any{"ok": false, "error": "invalid_auth"})
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.postCount++
		limited := f.postLimit > 0 && f.postCount > f.postLimit
		f.mu.Unlock()
		if limited {
			w.WriteHeader(http.StatusTooManyRequests)
			reply(w, map[string]any{"ok": false, "error": "ratelimited"})
			return
		}
		f.posts <- body
		reply(w, map[string]any{"ok": true, "ts": "999." + strconv.Itoa(len(f.posts))})
	})
	record := func(ch chan map[string]any, extra map[string]any) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !auth(r, testSlackBotToken) {
				reply(w, map[string]any{"ok": false, "error": "invalid_auth"})
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			ch <- body
			out := map[string]any{"ok": true}
			for k, v := range extra {
				out[k] = v
			}
			reply(w, out)
		}
	}
	mux.HandleFunc("/api/views.open", record(f.views, nil))
	mux.HandleFunc("/api/chat.update", record(f.updates, nil))
	mux.HandleFunc("/hook/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("response_url must not carry a token")
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		body["path"] = r.URL.Path
		f.hooks <- body
		if strings.HasSuffix(r.URL.Path, "/flaky") {
			f.mu.Lock()
			f.hookCount++
			n := f.hookCount
			f.mu.Unlock()
			if n > 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				io.WriteString(w, "ratelimited")
				return
			}
		}
		if strings.HasSuffix(r.URL.Path, "/expired") {
			w.WriteHeader(404)
			io.WriteString(w, "expired_url")
			return
		}
		io.WriteString(w, "ok")
	})
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		sock := &slackFakeSocket{n: n, ws: ws, acks: make(chan map[string]any, 16), closed: make(chan struct{})}
		f.mu.Lock()
		app := f.appID
		f.mu.Unlock()
		sock.mu.Lock()
		_ = ws.WriteJSON(map[string]any{"type": "hello", "num_connections": 1, "connection_info": map[string]any{"app_id": app}})
		sock.mu.Unlock()
		f.sockets <- sock
		defer close(sock.closed)
		for {
			var frame map[string]any
			if err := ws.ReadJSON(&frame); err != nil {
				return
			}
			sock.acks <- frame
		}
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *slackFake) channel() *slackChannel {
	ch := newSlackChannelAt(f.srv.URL + "/api")
	ch.allowInsecureWS = true
	ch.handshakeTimeout = 2 * time.Second
	ch.sinkTimeout = 2 * time.Second
	ch.limiter = NewIMRateLimiter(100, time.Minute)
	return ch
}

func (f *slackFake) nextSocket(t *testing.T) *slackFakeSocket {
	t.Helper()
	select {
	case s := <-f.sockets:
		return s
	case <-time.After(3 * time.Second):
		t.Fatal("no socket connection")
		return nil
	}
}

func recv[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(3 * time.Second):
		t.Fatalf("timeout waiting for %s", what)
		var zero T
		return zero
	}
}

// captureLog collects log output for the test and checks at the end that
// no Slack token prefix was written.
func captureLog(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	prev := log.Writer()
	log.SetOutput(buf)
	t.Cleanup(func() {
		log.SetOutput(prev)
		out := buf.String()
		if strings.Contains(out, "xoxb-") || strings.Contains(out, "xapp-") {
			t.Errorf("log leaked a Slack token:\n%s", out)
		}
	})
	return buf
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func mentionEnvelope(id, team, channel, ts, text string) map[string]any {
	return map[string]any{"type": "events_api", "envelope_id": id, "accepts_response_payload": false, "payload": map[string]any{
		"team_id": team, "api_app_id": "A0SLACKAPP", "event_id": "Ev" + id, "type": "event_callback",
		"event": map[string]any{"type": "app_mention", "user": "U1", "text": "<@UBOT> " + text, "ts": ts, "channel": channel, "channel_type": "channel"},
	}}
}

func TestSlackVerify(t *testing.T) {
	captureLog(t)
	f := newSlackFake(t)
	ch := f.channel()
	ctx := context.Background()
	bot := slackBot()
	v, err := ch.Verify(ctx, bot, Credential{Secret: testSlackSecret()})
	if err != nil || v.TenantKey != "T0TEAM" || v.TenantName != "Acme" {
		t.Fatalf("verify ok = %+v %v", v, err)
	}
	noToken := func(err error) {
		t.Helper()
		if err == nil {
			t.Fatal("expected an error")
		}
		if strings.Contains(err.Error(), "xoxb-") || strings.Contains(err.Error(), "xapp-") || strings.Contains(err.Error(), "fake-bot-token") {
			t.Fatalf("error leaks token: %v", err)
		}
	}
	// Wrong team.
	other := bot
	other.TenantExpected = "T0OTHER"
	_, err = ch.Verify(ctx, other, Credential{Secret: testSlackSecret()})
	noToken(err)
	if !strings.Contains(err.Error(), "T0OTHER") || !strings.Contains(err.Error(), "T0TEAM") {
		t.Fatalf("wrong team = %v", err)
	}
	// Wrong bot token.
	bad := SlackCredential{AppToken: testSlackAppToken, BotToken: "xoxb-fake-wrong-bot-token"}.Encode()
	_, err = ch.Verify(ctx, bot, Credential{Secret: bad})
	noToken(err)
	if !strings.Contains(err.Error(), "Bot token") || !strings.Contains(err.Error(), "invalid_auth") {
		t.Fatalf("wrong bot token = %v", err)
	}
	// Wrong app token.
	bad = SlackCredential{AppToken: "xapp-fake-wrong-app-token", BotToken: testSlackBotToken}.Encode()
	_, err = ch.Verify(ctx, bot, Credential{Secret: bad})
	noToken(err)
	if !strings.Contains(err.Error(), "App-level token") || !strings.Contains(err.Error(), "invalid_auth") {
		t.Fatalf("wrong app token = %v", err)
	}
	// Socket Mode disabled.
	f.mu.Lock()
	f.appError = "not_allowed_token_type"
	f.mu.Unlock()
	_, err = ch.Verify(ctx, bot, Credential{Secret: testSlackSecret()})
	noToken(err)
	if !strings.Contains(err.Error(), "not_allowed_token_type") {
		t.Fatalf("socket mode off = %v", err)
	}
	f.mu.Lock()
	f.appError, f.appID = "", "A0ANOTHER"
	f.mu.Unlock()
	// App ID of another app.
	_, err = ch.Verify(ctx, bot, Credential{Secret: testSlackSecret()})
	noToken(err)
	if !strings.Contains(err.Error(), "App ID") {
		t.Fatalf("app id = %v", err)
	}
	// Malformed secret.
	_, err = ch.Verify(ctx, bot, Credential{Secret: testSlackBotToken})
	noToken(err)
	// Slack unreachable.
	down := newSlackChannelAt("http://127.0.0.1:1")
	_, err = down.Verify(ctx, bot, Credential{Secret: testSlackSecret()})
	noToken(err)
	if !strings.Contains(err.Error(), "temporarily unavailable") {
		t.Fatalf("down = %v", err)
	}
}

func TestSlackSocketModeAckAndInbound(t *testing.T) {
	logs := captureLog(t)
	f := newSlackFake(t)
	ch := f.channel()
	got := make(chan InboundEvent, 8)
	bot := slackBot()
	conn, err := ch.Connect(context.Background(), bot, Credential{Secret: testSlackSecret()}, func(_ context.Context, ev InboundEvent) (InboundAck, error) {
		got <- ev
		return InboundAck{Accepted: true}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	sock := f.nextSocket(t)

	// app_mention: acked well inside 3 s, then handed to the sink.
	start := time.Now()
	sock.send(t, mentionEnvelope("e1", "T0TEAM", "C1", "100.1", "status?"))
	ack := recv(t, sock.acks, "ack e1")
	if ack["envelope_id"] != "e1" || time.Since(start) > time.Second {
		t.Fatalf("ack = %v after %s", ack, time.Since(start))
	}
	ev := recv(t, got, "mention event")
	if ev.Text != "status?" || ev.TenantKey != "T0TEAM" || ev.Route.MessageID != "100.1" || ev.ChatType != "group" {
		t.Fatalf("mention = %+v", ev)
	}

	// Slash command: the ack carries an ephemeral receipt; the answer
	// goes to response_url.
	sock.send(t, map[string]any{"type": "slash_commands", "envelope_id": "e2", "accepts_response_payload": true, "payload": map[string]any{
		"team_id": "T0TEAM", "api_app_id": "A0SLACKAPP", "channel_id": "C1", "user_id": "U1", "user_name": "alice",
		"command": "/link", "text": "", "response_url": f.srv.URL + "/hook/cmd", "trigger_id": "trig-2",
	}})
	ack = recv(t, sock.acks, "ack e2")
	payload, _ := ack["payload"].(map[string]any)
	if ack["envelope_id"] != "e2" || payload["response_type"] != "ephemeral" {
		t.Fatalf("slash ack = %v", ack)
	}
	ev = recv(t, got, "slash event")
	if ev.Text != "/link" || ev.Route.Webhook != f.srv.URL+"/hook/cmd" || ev.MessageID != "cmd:trig-2" {
		t.Fatalf("slash = %+v", ev)
	}

	// Unknown command: acked with guidance, not handed to the sink.
	sock.send(t, map[string]any{"type": "slash_commands", "envelope_id": "e3", "payload": map[string]any{
		"team_id": "T0TEAM", "channel_id": "C1", "user_id": "U1", "command": "/deploy", "text": "x", "response_url": f.srv.URL + "/hook/x", "trigger_id": "trig-3",
	}})
	ack = recv(t, sock.acks, "ack e3")
	if p, _ := ack["payload"].(map[string]any); !strings.Contains(p["text"].(string), "/ask") {
		t.Fatalf("unknown ack = %v", ack)
	}

	// Channel allowlist applies without reconnecting; DMs stay allowed.
	live := bot
	live.AllowedChannelIDs = []string{"C2"}
	conn.(liveBotConfig).refreshBot(live)
	sock.send(t, mentionEnvelope("e4", "T0TEAM", "C1", "100.4", "blocked?"))
	recv(t, sock.acks, "ack e4")
	sock.send(t, map[string]any{"type": "slash_commands", "envelope_id": "e5", "payload": map[string]any{
		"team_id": "T0TEAM", "channel_id": "C1", "user_id": "U1", "command": "/ask", "text": "x", "response_url": f.srv.URL + "/hook/x", "trigger_id": "trig-5",
	}})
	ack = recv(t, sock.acks, "ack e5")
	if p, _ := ack["payload"].(map[string]any); !strings.Contains(p["text"].(string), "not authorized") {
		t.Fatalf("blocked slash ack = %v", ack)
	}
	sock.send(t, map[string]any{"type": "events_api", "envelope_id": "e6", "payload": map[string]any{
		"team_id": "T0TEAM", "api_app_id": "A0SLACKAPP",
		"event": map[string]any{"type": "message", "user": "U1", "text": "link", "ts": "300.1", "channel": "D1", "channel_type": "im"},
	}})
	recv(t, sock.acks, "ack e6")
	ev = recv(t, got, "dm event")
	if ev.Text != "/link" || ev.ChatType != "single" {
		t.Fatalf("dm = %+v (blocked events must not reach the sink)", ev)
	}
	sock.send(t, mentionEnvelope("e7", "T0TEAM", "C2", "100.7", "allowed"))
	recv(t, sock.acks, "ack e7")
	if ev = recv(t, got, "allowed channel"); ev.ChatID != "C2" {
		t.Fatalf("allowed = %+v", ev)
	}
	select {
	case p := <-f.posts:
		t.Fatalf("silent in channels the bot may not serve, posted %v", p)
	default:
	}
	if !strings.Contains(logs.String(), "channel_not_allowed") {
		t.Fatal("refusal not logged")
	}
}

func TestSlackSocketModeRefreshOpensNewBeforeClosingOld(t *testing.T) {
	captureLog(t)
	f := newSlackFake(t)
	ch := f.channel()
	got := make(chan InboundEvent, 8)
	conn, err := ch.Connect(context.Background(), slackBot(), Credential{Secret: testSlackSecret()}, func(_ context.Context, ev InboundEvent) (InboundAck, error) {
		got <- ev
		return InboundAck{Accepted: true}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	first := f.nextSocket(t)
	first.send(t, map[string]any{"type": "disconnect", "reason": "refresh_requested"})
	second := f.nextSocket(t)
	// The old socket closes only after the new one is serving.
	select {
	case <-first.closed:
	case <-time.After(3 * time.Second):
		t.Fatal("old socket kept open after refresh")
	}
	select {
	case <-conn.Done():
		t.Fatal("refresh must not end the connection")
	default:
	}
	second.send(t, mentionEnvelope("e9", "T0TEAM", "C1", "101.1", "after refresh"))
	if ack := recv(t, second.acks, "ack on new socket"); ack["envelope_id"] != "e9" {
		t.Fatalf("ack = %v", ack)
	}
	if ev := recv(t, got, "event after refresh"); ev.Text != "after refresh" {
		t.Fatalf("event = %+v", ev)
	}
	// Socket Mode turned off: the connection ends; the service backs off.
	second.send(t, map[string]any{"type": "disconnect", "reason": "link_disabled"})
	select {
	case <-conn.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("link_disabled did not end the connection")
	}
}

func TestSlackSocketDropEndsConnection(t *testing.T) {
	captureLog(t)
	f := newSlackFake(t)
	conn, err := f.channel().Connect(context.Background(), slackBot(), Credential{Secret: testSlackSecret()}, func(context.Context, InboundEvent) (InboundAck, error) {
		return InboundAck{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sock := f.nextSocket(t)
	_ = sock.ws.Close()
	select {
	case <-conn.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("dropped socket did not end the connection")
	}
	_ = conn.Close()
	// Wrong app on the socket: refused at hello.
	f.mu.Lock()
	f.appID = "A0ANOTHER"
	f.mu.Unlock()
	if _, err := f.channel().Connect(context.Background(), slackBot(), Credential{Secret: testSlackSecret()}, nil); err == nil {
		t.Fatal("hello from another app accepted")
	}
}

func TestSlackReplyThreadsChunksAndResponseURL(t *testing.T) {
	captureLog(t)
	f := newSlackFake(t)
	ch := f.channel()
	creds, _ := ParseSlackCredential(testSlackSecret())
	ctx := context.Background()
	long := strings.Repeat("a<b ", 2500) // 10000 runes before escaping
	res := ch.reply(ctx, creds, OutboundMessage{ChatID: "C1", Text: long, Route: ReplyRoute{MessageID: "100.1"}})
	if res.Outcome != Delivered || res.PlatformMessageID == "" {
		t.Fatalf("reply = %+v", res)
	}
	var joined strings.Builder
	for i := 0; i < 3; i++ {
		p := recv(t, f.posts, "post")
		if p["channel"] != "C1" || p["thread_ts"] != "100.1" {
			t.Fatalf("post %d = %v", i, p)
		}
		joined.WriteString(p["text"].(string))
	}
	if !strings.Contains(joined.String(), "a&lt;b") || strings.Contains(joined.String(), "<") {
		t.Fatal("text not escaped")
	}
	// DM without thread.
	ch.reply(ctx, creds, OutboundMessage{ChatID: "D1", Text: "hi"})
	if p := recv(t, f.posts, "dm post"); p["thread_ts"] != nil || p["text"] != "hi" {
		t.Fatalf("dm post = %v", p)
	}
	// Slash command answers are ephemeral through response_url.
	route := ReplyRoute{Webhook: f.srv.URL + "/hook/cmd", ExpiresAt: time.Now().Add(time.Hour)}
	if res := ch.reply(ctx, creds, OutboundMessage{ChatID: "C1", Text: "answer", Route: route}); res.Outcome != Delivered {
		t.Fatalf("hook reply = %+v", res)
	}
	if h := recv(t, f.hooks, "hook"); h["response_type"] != "ephemeral" || h["text"] != "answer" {
		t.Fatalf("hook = %v", h)
	}
	if res := ch.reply(ctx, creds, OutboundMessage{Text: "x", Route: ReplyRoute{Webhook: f.srv.URL + "/hook/expired"}}); res.Outcome != Rejected || res.Code != "route_expired" {
		t.Fatalf("expired hook = %+v", res)
	}
	recv(t, f.hooks, "expired hook")
	if res := ch.reply(ctx, creds, OutboundMessage{Text: "x", Route: ReplyRoute{Webhook: f.srv.URL + "/hook/cmd", ExpiresAt: time.Now().Add(time.Second)}}); res.Code != "route_expired" {
		t.Fatalf("stale route = %+v", res)
	}
	strict := newSlackChannelAt(f.srv.URL + "/api")
	if res := strict.reply(ctx, creds, OutboundMessage{Text: "x", Route: ReplyRoute{Webhook: f.srv.URL + "/hook/cmd"}}); res.Code != "route_invalid" {
		t.Fatalf("non-Slack response_url = %+v", res)
	}
	if res := ch.reply(ctx, creds, OutboundMessage{Text: "x"}); res.Code != "route_missing" {
		t.Fatalf("no chat = %+v", res)
	}
	bad := creds
	bad.BotToken = "xoxb-fake-revoked-token"
	if res := ch.reply(ctx, bad, OutboundMessage{ChatID: "C1", Text: "x"}); res.Outcome != Rejected || strings.Contains(res.SafeDetail, "xoxb-") {
		t.Fatalf("revoked = %+v", res)
	}
}

// The service loop with the real Slack adapter: the entered Team ID locks
// on the first matching event and the answer goes to the thread; another
// workspace after locking is dropped; a first event from another workspace
// records a conflict and is not processed.
func TestSlackServiceLocksWorkspaceAndRepliesInThread(t *testing.T) {
	captureLog(t)
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	f := newSlackFake(t)
	bot := domain.NotificationBot{ID: "cfg-slack", Channel: domain.BotChannelSlack, BotID: "A0SLACKAPP", ProjectID: "p", OwnerID: 1, Enabled: true, InteractionEnabled: true, TenantExpected: "T0TEAM", TenantExpectedBy: 7}
	saved, err := store.SaveNotificationBotChecked(bot, testSlackSecret(), nil)
	if err != nil || saved.TenantState != domain.BotTenantAwaiting {
		t.Fatal(saved, err)
	}
	service := New(store)
	service.RegisterChannel(f.channel())
	var mu sync.Mutex
	generated := []string{}
	service.Generate = func(_ context.Context, _ domain.NotificationBot, _ domain.BotConversation, _ []domain.BotInteraction, item domain.BotInteraction) (string, error) {
		mu.Lock()
		generated = append(generated, item.Content)
		mu.Unlock()
		return "answer: " + item.Content, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	service.Start(ctx)
	defer func() { cancel(); <-service.Done }()
	sock := f.nextSocket(t)

	sock.send(t, mentionEnvelope("s1", "T0TEAM", "C1", "500.1", "how is run 7?"))
	recv(t, sock.acks, "ack s1")
	post := recv(t, f.posts, "threaded answer")
	if post["text"] != "answer: how is run 7?" || post["thread_ts"] != "500.1" || post["channel"] != "C1" {
		t.Fatalf("answer = %v", post)
	}
	locked, _ := store.NotificationBot(bot.ID)
	if locked.TenantState != domain.BotTenantLocked || locked.TenantKey != "T0TEAM" || locked.TenantConfirmedBy != 7 {
		t.Fatalf("lock = %+v", locked)
	}
	// A platform post into the conversation (clarify questions/conclusion,
	// SendRoute push_chat) goes out as a new top-level message in the channel.
	clarify := domain.BotInteraction{ID: "slack-clarify-post", BotID: bot.ID, ProjectID: bot.ProjectID, SenderID: "U1", Action: ActionClarifyPost, DeliveryID: "sess-1", Quote: ClarifyPostQuestions, Content: "LOOP-7 · round 1\nQ1 acceptance?", ContentLength: 26, MsgType: "text", SendRoute: repo.BotSendRoutePushChat}
	if ok, err := store.EnqueueBotInteraction(clarify, "group", "C1"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	cp := recv(t, f.posts, "clarify post")
	if cp["channel"] != "C1" || cp["thread_ts"] != nil || cp["text"] != "LOOP-7 · round 1\nQ1 acceptance?" {
		t.Fatalf("clarify post = %v", cp)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		got, _ := store.BotInteraction(clarify.ID)
		if got.Status == domain.BotReplied {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("clarify status = %s", got.Status)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// Redelivery of the same message is de-duplicated.
	sock.send(t, mentionEnvelope("s1-retry", "T0TEAM", "C1", "500.1", "how is run 7?"))
	recv(t, sock.acks, "ack retry")
	// Another workspace after locking: dropped.
	sock.send(t, mentionEnvelope("s2", "T0OTHER", "C1", "500.2", "intruder"))
	recv(t, sock.acks, "ack s2")
	select {
	case p := <-f.posts:
		t.Fatalf("foreign or duplicate event answered: %v", p)
	case <-time.After(1500 * time.Millisecond):
	}
	mu.Lock()
	if len(generated) != 1 {
		t.Fatalf("generated = %v", generated)
	}
	mu.Unlock()

	// A second configuration whose first event comes from another workspace.
	other := domain.NotificationBot{ID: "cfg-slack-2", Channel: domain.BotChannelSlack, BotID: "A0SECOND", ProjectID: "p", OwnerID: 1, Enabled: true, InteractionEnabled: true, TenantExpected: "T0TEAM"}
	if _, err := store.SaveNotificationBotChecked(other, testSlackSecret(), nil); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.appID = "A0SECOND"
	f.mu.Unlock()
	sock2 := f.nextSocket(t)
	ev := mentionEnvelope("c1", "T0OTHER", "C1", "600.1", "hello")
	ev["payload"].(map[string]any)["api_app_id"] = "A0SECOND"
	sock2.send(t, ev)
	recv(t, sock2.acks, "ack c1")
	notice := recv(t, f.posts, "conflict notice")
	if strings.Contains(notice["text"].(string), "answer:") {
		t.Fatalf("conflicting workspace was processed: %v", notice)
	}
	conflicted, _ := store.NotificationBot(other.ID)
	if conflicted.TenantState != domain.BotTenantConflict || conflicted.TenantCandidate == nil || conflicted.TenantCandidate.Conflict != "T0OTHER" {
		t.Fatalf("conflict = %+v", conflicted)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(generated) != 1 {
		t.Fatalf("conflict generated = %v", generated)
	}
}

// A later chunk failing after earlier chunks were delivered must not be
// retried (Retryable), or the retry would post the delivered chunks again.
func TestSlackReplyLaterChunkFailureIsNotRetried(t *testing.T) {
	captureLog(t)
	f := newSlackFake(t)
	ch := f.channel()
	creds, _ := ParseSlackCredential(testSlackSecret())
	ctx := context.Background()
	long := strings.Repeat("word ", 2500) // three chunks
	f.mu.Lock()
	f.postLimit = 1
	f.mu.Unlock()
	res := ch.reply(ctx, creds, OutboundMessage{ChatID: "C1", Text: long, Route: ReplyRoute{MessageID: "100.1"}})
	recv(t, f.posts, "first chunk")
	if res.Outcome != Unknown || res.Retryable {
		t.Fatalf("later chunk rate limited = %+v", res)
	}
	// The first chunk failing with the same error stays retryable.
	f.mu.Lock()
	f.postLimit, f.postCount = 1, 1
	f.mu.Unlock()
	if res := ch.reply(ctx, creds, OutboundMessage{ChatID: "C1", Text: "hi"}); res.Outcome != NotDelivered || !res.Retryable {
		t.Fatalf("first chunk rate limited = %+v", res)
	}
	// response_url: the second chunk is rate limited after the first went out.
	route := ReplyRoute{Webhook: f.srv.URL + "/hook/flaky", ExpiresAt: time.Now().Add(time.Hour)}
	res = ch.reply(ctx, creds, OutboundMessage{ChatID: "C1", Text: long, Route: route})
	recv(t, f.hooks, "hook chunk 1")
	recv(t, f.hooks, "hook chunk 2")
	if res.Outcome != Unknown || res.Retryable {
		t.Fatalf("hook later chunk = %+v", res)
	}
}
