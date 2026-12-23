package botinteraction

import (
	"agentflow/internal/domain"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// slackChannel connects a Slack app over Socket Mode and answers mentions,
// direct messages, the /ask, /task and /link slash commands and clicks on
// action cards (block_actions, view_submission). It is also the Slack
// PushSender (slack_push.go) and CardUpdater (slack_card.go).
//
// Connection ownership matches the Discord Gateway adapter:
//   - one reader per WebSocket; writes are serialized per socket;
//   - every envelope is acknowledged by the reader before it is handled,
//     well inside Slack's 3 s window;
//   - a "disconnect" frame (refresh) opens the next socket first and closes
//     the old one only after the new one said hello;
//   - any other failure ends the Conn: the service reconnects with backoff,
//     re-reads the credential and holds the receive lease, so only one
//     replica keeps a connection per configuration.
type slackChannel struct {
	api              *slackAPI
	dialer           *websocket.Dialer
	allowInsecureWS  bool
	handshakeTimeout time.Duration
	sinkTimeout      time.Duration
	pingEvery        time.Duration
	readIdle         time.Duration
	maxInFlight      int
	limiter          *IMRateLimiter
}

// NewSlackChannelAt is the Slack adapter against another Web API base URL
// (a local fake in tests); register it with Service.RegisterChannel.
func NewSlackChannelAt(apiBase string) Channel {
	return newSlackChannelAt(apiBase)
}

func newSlackChannel() *slackChannel { return newSlackChannelAt("") }

func newSlackChannelAt(apiBase string) *slackChannel {
	return &slackChannel{
		api:              newSlackAPI(apiBase),
		handshakeTimeout: 10 * time.Second,
		sinkTimeout:      10 * time.Second,
		pingEvery:        30 * time.Second,
		readIdle:         90 * time.Second,
		maxInFlight:      8,
		limiter:          NewIMRateLimiter(0, 0),
	}
}

func (s *slackChannel) Kind() string { return ChannelSlack }

// Verify checks both tokens without opening a receiving connection:
// auth.test (bot token) must report the entered Team ID, bots.info (when
// permitted) the entered App ID, and apps.connections.open must accept the
// app-level token. Errors never contain a token.
func (s *slackChannel) Verify(ctx context.Context, bot domain.NotificationBot, cred Credential) (Verification, error) {
	creds, err := ParseSlackCredential(cred.Secret)
	if err != nil {
		return Verification{}, err
	}
	auth, err := s.api.authTest(ctx, creds.BotToken)
	if err != nil {
		return Verification{}, slackVerifyError("Bot token", err)
	}
	if expected := strings.TrimSpace(bot.TenantExpected); expected != "" && auth.TeamID != expected {
		return Verification{}, errors.New("the Bot token belongs to workspace " + truncate(auth.TeamID, 32) + ", not the entered Team ID " + truncate(expected, 32))
	}
	if auth.BotID != "" && strings.TrimSpace(bot.BotID) != "" {
		// Needs users:read; a missing scope leaves the App ID to the
		// api_app_id check on every event.
		if appID, err := s.api.botAppID(ctx, creds.BotToken, auth.BotID); err == nil && appID != "" && appID != strings.TrimSpace(bot.BotID) {
			return Verification{}, errors.New("Slack App ID does not match the Bot token")
		}
	}
	if _, err := s.api.connectionsOpen(ctx, creds.AppToken); err != nil {
		return Verification{}, slackVerifyError("App-level token (enable Socket Mode and grant connections:write)", err)
	}
	return Verification{TenantKey: auth.TeamID, TenantName: auth.Team}, nil
}

func slackVerifyError(what string, err error) error {
	var apiErr *slackAPIError
	if errors.As(err, &apiErr) {
		code := apiErr.Code
		if code == "" {
			code = "HTTP " + strconv.Itoa(apiErr.Status)
		}
		return errors.New("Slack rejected the " + what + " (" + code + ")")
	}
	return errors.New("Slack is temporarily unavailable; try again later")
}

// Connect resolves the bot user, opens the first Socket Mode connection and
// returns once Slack said hello.
func (s *slackChannel) Connect(ctx context.Context, bot domain.NotificationBot, cred Credential, sink InboundSink) (Conn, error) {
	creds, err := ParseSlackCredential(cred.Secret)
	if err != nil {
		return nil, err
	}
	auth, err := s.api.authTest(ctx, creds.BotToken)
	if err != nil {
		return nil, slackVerifyError("Bot token", err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	c := &slackConn{
		channel:   s,
		bot:       bot,
		creds:     creds,
		botUserID: auth.UserID,
		sink:      sink,
		ctx:       runCtx,
		cancel:    cancel,
		done:      make(chan struct{}),
		slots:     make(chan struct{}, max(1, s.maxInFlight)),
		sockets:   map[*slackSocket]struct{}{},
	}
	go c.closer()
	sock, err := c.openSocket(runCtx)
	if err != nil {
		cancel()
		<-c.done
		return nil, err
	}
	if !c.promote(sock) {
		cancel()
		<-c.done
		return nil, errors.New("Slack Socket Mode connection closed during setup")
	}
	return c, nil
}

type slackSocket struct {
	ws        *websocket.Conn
	writeMu   sync.Mutex
	hello     chan struct{}
	helloOnce sync.Once
	closed    chan struct{}
}

func (k *slackSocket) writeJSON(v any) error {
	k.writeMu.Lock()
	defer k.writeMu.Unlock()
	_ = k.ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return k.ws.WriteJSON(v)
}

type slackConn struct {
	channel   *slackChannel
	botMu     sync.RWMutex
	bot       domain.NotificationBot
	creds     SlackCredential
	botUserID string
	sink      InboundSink
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	slots     chan struct{}

	sockMu   sync.Mutex
	sockets  map[*slackSocket]struct{}
	current  *slackSocket
	closing  bool
	readers  sync.WaitGroup
	handlers sync.WaitGroup
	rotating atomic.Bool
}

// refreshBot applies non-connection bot fields without reconnecting.
func (c *slackConn) refreshBot(bot domain.NotificationBot) {
	c.botMu.Lock()
	c.bot = bot
	c.botMu.Unlock()
}

func (c *slackConn) currentBot() domain.NotificationBot {
	c.botMu.RLock()
	defer c.botMu.RUnlock()
	return c.bot
}

func (c *slackConn) Done() <-chan struct{} { return c.done }

// Close stops the connection and waits briefly for readers and handlers.
func (c *slackConn) Close() error {
	c.cancel()
	select {
	case <-c.done:
	case <-time.After(5 * time.Second):
	}
	return nil
}

// closer closes every socket once the connection context ends, then waits
// for readers and in-flight handlers before reporting Done.
func (c *slackConn) closer() {
	<-c.ctx.Done()
	c.sockMu.Lock()
	c.closing = true
	for sock := range c.sockets {
		_ = sock.ws.Close()
	}
	c.sockMu.Unlock()
	c.readers.Wait()
	c.handlers.Wait()
	close(c.done)
}

// openSocket asks Slack for a WebSocket URL, dials it and waits for hello.
// The socket is read from immediately but serves as current only after
// promote.
func (c *slackConn) openSocket(ctx context.Context) (*slackSocket, error) {
	ch := c.channel
	wssURL, err := ch.api.connectionsOpen(ctx, c.creds.AppToken)
	if err != nil {
		return nil, slackVerifyError("App-level token", err)
	}
	u, err := url.Parse(wssURL)
	if err != nil || u.Host == "" || (u.Scheme != "wss" && !(ch.allowInsecureWS && u.Scheme == "ws")) {
		return nil, errors.New("Slack Socket Mode address invalid")
	}
	dialer := ch.dialer
	if dialer == nil {
		dialer = &websocket.Dialer{HandshakeTimeout: ch.handshakeTimeout, Proxy: http.ProxyFromEnvironment}
	}
	dialCtx, cancelDial := context.WithTimeout(ctx, ch.handshakeTimeout)
	ws, resp, err := dialer.DialContext(dialCtx, u.String(), http.Header{"User-Agent": {slackUserAgent}})
	cancelDial()
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	if err != nil {
		// The URL carries a ticket; never log it.
		return nil, errors.New("Slack Socket Mode connection failed")
	}
	sock := &slackSocket{ws: ws, hello: make(chan struct{}), closed: make(chan struct{})}
	c.sockMu.Lock()
	if c.closing {
		c.sockMu.Unlock()
		_ = ws.Close()
		return nil, context.Canceled
	}
	c.sockets[sock] = struct{}{}
	c.readers.Add(1)
	c.sockMu.Unlock()
	ws.SetReadLimit(1 << 20)
	go c.readSocket(sock)
	timer := time.NewTimer(ch.handshakeTimeout)
	defer timer.Stop()
	select {
	case <-sock.hello:
		return sock, nil
	case <-sock.closed:
		return nil, errors.New("Slack Socket Mode handshake failed")
	case <-timer.C:
		_ = ws.Close()
		return nil, errors.New("Slack Socket Mode setup timed out")
	case <-ctx.Done():
		_ = ws.Close()
		return nil, ctx.Err()
	}
}

// promote makes sock the serving socket. It reports false when sock
// already closed, in which case the caller ends the connection.
func (c *slackConn) promote(sock *slackSocket) bool {
	c.sockMu.Lock()
	c.current = sock
	c.sockMu.Unlock()
	select {
	case <-sock.closed:
		return false
	default:
		return true
	}
}

func (c *slackConn) isCurrent(sock *slackSocket) bool {
	c.sockMu.Lock()
	defer c.sockMu.Unlock()
	return c.current == sock
}

// rotate answers a refresh "disconnect": open the next socket, switch to
// it, then close the old one. A failure ends the connection so the service
// reconnects with backoff.
func (c *slackConn) rotate(old *slackSocket) {
	if !c.rotating.CompareAndSwap(false, true) {
		return
	}
	defer c.rotating.Store(false)
	next, err := c.openSocket(c.ctx)
	if err != nil {
		if c.ctx.Err() == nil {
			log.Printf("slack socket refresh failed")
		}
		c.cancel()
		return
	}
	if !c.promote(next) {
		c.cancel()
		return
	}
	_ = old.ws.Close()
}

func (c *slackConn) readSocket(sock *slackSocket) {
	defer func() {
		close(sock.closed)
		c.sockMu.Lock()
		delete(c.sockets, sock)
		current := c.current == sock
		c.sockMu.Unlock()
		if current {
			// The serving socket died without a refresh: end the Conn.
			c.cancel()
		}
		c.readers.Done()
	}()
	idle := c.channel.readIdle
	extend := func() {
		if idle > 0 {
			_ = sock.ws.SetReadDeadline(time.Now().Add(idle))
		}
	}
	extend()
	sock.ws.SetPingHandler(func(data string) error {
		extend()
		return sock.ws.WriteControl(websocket.PongMessage, []byte(data), time.Now().Add(5*time.Second))
	})
	sock.ws.SetPongHandler(func(string) error { extend(); return nil })
	stopPing := make(chan struct{})
	defer close(stopPing)
	if every := c.channel.pingEvery; every > 0 {
		go func() {
			ticker := time.NewTicker(every)
			defer ticker.Stop()
			for {
				select {
				case <-stopPing:
					return
				case <-ticker.C:
					if sock.ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)) != nil {
						_ = sock.ws.Close()
						return
					}
				}
			}
		}()
	}
	for {
		_, data, err := sock.ws.ReadMessage()
		if err != nil {
			return
		}
		extend()
		var env SlackEnvelope
		if json.Unmarshal(data, &env) != nil {
			log.Printf("slack socket frame ignored: undecodable")
			continue
		}
		switch env.Type {
		case SlackEnvelopeHello:
			if info := env.ConnectionInfo; info != nil && info.AppID != "" && strings.TrimSpace(c.currentBot().BotID) != "" && info.AppID != strings.TrimSpace(c.currentBot().BotID) {
				log.Printf("slack socket refused: app id mismatch")
				return
			}
			sock.helloOnce.Do(func() { close(sock.hello) })
		case SlackEnvelopeDisconnect:
			if env.Reason == "link_disabled" {
				// Socket Mode was turned off for the app.
				log.Printf("slack socket disconnected reason=link_disabled")
				c.cancel()
				return
			}
			if c.isCurrent(sock) {
				go c.rotate(sock)
			}
		default:
			if env.EnvelopeID == "" {
				continue
			}
			if !c.handleEnvelope(sock, env) {
				return
			}
		}
	}
}

// handleEnvelope acknowledges env at once and hands it to a bounded worker.
// It returns false when the ack could not be written.
func (c *slackConn) handleEnvelope(sock *slackSocket, env SlackEnvelope) bool {
	ack := map[string]any{"envelope_id": env.EnvelopeID}
	var ev InboundEvent
	ok := false
	notice := ""
	switch env.Type {
	case SlackEnvelopeEventsAPI:
		var cb SlackEventCallback
		if json.Unmarshal(env.Payload, &cb) == nil {
			ev, ok = slackEventInbound(c.currentBot(), c.botUserID, env.EnvelopeID, cb)
		}
		if ok {
			if refusal := c.refusal(ev); refusal != "" {
				ok, notice = false, refusal
			}
		}
	case SlackEnvelopeSlashCommands:
		var cmd SlackSlashCommand
		if json.Unmarshal(env.Payload, &cmd) == nil {
			ev, ok = slackCommandInbound(c.currentBot(), env.EnvelopeID, cmd)
		}
		text := "Received; the answer will follow here shortly."
		switch {
		case !ok:
			text = "Unsupported command. Use `/ask <question>`, `/task <description>` or `/link`."
		default:
			if refusal := c.refusal(ev); refusal != "" {
				ok, text = false, refusal
			}
		}
		// Slash commands accept a response payload with the ack; it is
		// ephemeral, so only the invoking user sees it.
		ack["payload"] = map[string]any{"response_type": "ephemeral", "text": text}
	case SlackEnvelopeInteractive:
		// Ack first (Slack waits at most 3 s; for view_submission an empty
		// ack closes the modal), then handle the click on a worker.
		var p SlackInteraction
		if json.Unmarshal(env.Payload, &p) != nil {
			break
		}
		if err := sock.writeJSON(ack); err != nil {
			log.Printf("slack envelope ack failed type=%s", env.Type)
			return false
		}
		c.spawn(func() { c.handleInteraction(env.EnvelopeID, p) })
		return true
	}
	if err := sock.writeJSON(ack); err != nil {
		log.Printf("slack envelope ack failed type=%s", env.Type)
		return false
	}
	if notice != "" && env.Type == SlackEnvelopeEventsAPI {
		c.spawn(func() { c.postNotice(ev, notice) })
	}
	if !ok {
		return true
	}
	c.spawn(func() {
		ctx, cancel := context.WithTimeout(c.ctx, c.channel.sinkTimeout)
		defer cancel()
		if _, err := c.sink(ctx, ev); err != nil {
			log.Printf("slack event enqueue failed type=%s", env.Type)
		}
	})
	return true
}

// spawn runs fn on a bounded worker; it drops fn when the connection ends.
func (c *slackConn) spawn(fn func()) {
	select {
	case c.slots <- struct{}{}:
	case <-c.ctx.Done():
		return
	}
	c.handlers.Add(1)
	go func() {
		defer func() { <-c.slots; c.handlers.Done() }()
		fn()
	}()
}

// refusal applies the per-user rate limit and the channel allowlist (direct
// messages are not channels and stay allowed). The workspace is checked by
// the service, which locks it or records a conflict.
func (c *slackConn) refusal(ev InboundEvent) string {
	if lim := c.channel.limiter; lim != nil && !lim.Allow(ev.SenderID, time.Now().UTC()) {
		log.Printf("slack inbound ignored reason=rate_limited")
		return "Too many requests; please try again later."
	}
	if ev.ChatType == "group" && !imChannelAllowed(ev.ChatID, c.currentBot().AllowedChannelIDs) {
		log.Printf("slack inbound ignored reason=channel_not_allowed")
		return "This channel is not authorized to use this bot."
	}
	return ""
}

// postNotice answers a refused mention or DM in its thread.
func (c *slackConn) postNotice(ev InboundEvent, text string) {
	if ev.ChatType == "group" && !imChannelAllowed(ev.ChatID, c.currentBot().AllowedChannelIDs) {
		// Stay silent in channels the bot is not allowed to serve.
		return
	}
	ctx, cancel := context.WithTimeout(c.ctx, sendTimeout)
	defer cancel()
	if _, err := c.channel.api.postMessage(ctx, c.creds.BotToken, ev.ChatID, ev.Route.MessageID, slackEscape(text)); err != nil {
		log.Printf("slack notice send failed")
	}
}

// Reply answers in the original conversation: through the slash command's
// response_url (ephemeral) or with chat.postMessage threaded under the
// original message. Long text is split into Slack-sized chunks.
func (c *slackConn) Reply(ctx context.Context, msg OutboundMessage) SendResult {
	return c.channel.reply(ctx, c.creds, msg)
}

func (s *slackChannel) reply(ctx context.Context, creds SlackCredential, msg OutboundMessage) SendResult {
	chunks := ChunkSlackMessage(msg.Text)
	if len(chunks) == 0 {
		chunks = []string{"\u200b"}
	}
	if hook := strings.TrimSpace(msg.Route.Webhook); hook != "" {
		if !msg.Route.ExpiresAt.IsZero() && !time.Now().Add(sendTimeout).Before(msg.Route.ExpiresAt) {
			return SendResult{Outcome: Rejected, Code: "route_expired", SafeDetail: "session reply authorization expired"}
		}
		if !slackResponseURLAllowed(hook, s.allowInsecureWS) {
			return SendResult{Outcome: Rejected, Code: "route_invalid", SafeDetail: "Slack reply address is not a Slack URL"}
		}
		if len(chunks) > slackResponseURLUses {
			chunks = append(chunks[:slackResponseURLUses-1], "… (answer truncated; open the platform for the full text)")
		}
		for i, chunk := range chunks {
			if res := slackSendResult(s.api.postResponseURL(ctx, hook, slackEscape(chunk))); res.Outcome != Delivered {
				return slackPartialResult(i, res)
			}
		}
		return SendResult{Outcome: Delivered}
	}
	// A conversation of a card posted in a thread is "<channel>:<thread_ts>".
	chat, thread := slackSplitRef(msg.ChatID)
	if chat == "" {
		return SendResult{Outcome: Rejected, Code: "route_missing", SafeDetail: "missing Slack channel; cannot reply in the original chat"}
	}
	if ts := strings.TrimSpace(msg.Route.MessageID); ts != "" {
		thread = ts
	}
	out := SendResult{Outcome: Delivered}
	for i, chunk := range chunks {
		ts, err := s.api.postMessage(ctx, creds.BotToken, chat, thread, slackEscape(chunk))
		if res := slackSendResult(err); res.Outcome != Delivered {
			return slackPartialResult(i, res)
		}
		if i == 0 {
			out.PlatformMessageID = truncate(ts, 191)
		}
	}
	return out
}

// slackPartialResult: once an earlier chunk was delivered, any later failure
// (rejected, rate limited, transport) must not be retried, or the retry would
// post the delivered chunks again. Report the outcome as unknown instead.
func slackPartialResult(i int, res SendResult) SendResult {
	if i == 0 {
		return res
	}
	res.Outcome = Unknown
	res.Retryable = false
	res.SafeDetail = "part of the reply was delivered before Slack failed: " + res.SafeDetail
	return res
}

// slackCardStale is the notice for a click on a card whose gate no longer
// waits (or an unknown card).
const slackCardStale = "This card is no longer valid; check the run status on the platform."

// handleInteraction answers block_actions and view_submission for LoopForge
// action cards. The envelope was already acknowledged. Retry and answer
// buttons open the note modal right away (trigger_id lives 3 s); the other
// buttons and a submitted modal become a card_action InboundEvent through
// the common sink, which checks the binding, the project permission and the
// node state. The handler never edits the card on its own (plan Q7): it
// shows the clicker the sink's result through response_url, and the final
// card is written by the card sync worker.
func (c *slackConn) handleInteraction(envelopeID string, p SlackInteraction) {
	var origin slackCardOrigin
	var action, deliveryID, note string
	ok := false
	switch p.Type {
	case "block_actions":
		if len(p.Actions) == 0 {
			return
		}
		origin = p.cardOrigin()
		action, deliveryID, ok = ParseSlackCardActionID(p.Actions[0].ActionID)
		if !ok {
			// Buttons of other apps' messages never reach this app;
			// anything else is a card we no longer understand.
			c.ephemeral(origin.ResponseURL, slackCardStale)
			return
		}
	case "view_submission":
		if p.View == nil {
			return
		}
		action, deliveryID, ok = ParseSlackCardActionID(p.View.CallbackID)
		if !ok {
			return
		}
		if json.Unmarshal([]byte(p.View.PrivateMetadata), &origin) != nil {
			return
		}
		note = slackModalNote(p)
	default:
		return
	}
	if !pushCardKey(action) {
		c.ephemeral(origin.ResponseURL, slackCardStale)
		return
	}
	ev, mapped := slackCardInbound(c.currentBot(), envelopeID, p, origin, action, deliveryID, note)
	if !mapped {
		c.ephemeral(origin.ResponseURL, slackCardStale)
		return
	}
	if refusal := c.refusal(ev); refusal != "" {
		// Rate limit or channel allowlist: only the clicker sees why.
		c.ephemeral(origin.ResponseURL, refusal)
		return
	}
	if p.Type == "block_actions" && slackModalAction(action) {
		c.openNoteModal(p.TriggerID, origin, action, deliveryID)
		return
	}
	ctx, cancel := context.WithTimeout(c.ctx, c.channel.sinkTimeout)
	defer cancel()
	ack, err := c.sink(ctx, ev)
	c.applyCardAck(origin, ack, err)
}

// openNoteModal opens the retry/answer modal; the card origin travels in
// private_metadata so the submission can be routed like the click.
func (c *slackConn) openNoteModal(triggerID string, origin slackCardOrigin, action, deliveryID string) {
	view := slackNoteModal(action, deliveryID)
	meta, _ := json.Marshal(origin)
	if len(meta) > 3000 {
		// response_url is the only long field; without it the result is
		// posted in the card's thread instead.
		origin.ResponseURL = ""
		meta, _ = json.Marshal(origin)
	}
	view["private_metadata"] = string(meta)
	ctx, cancel := context.WithTimeout(c.ctx, sendTimeout)
	defer cancel()
	if err := c.channel.api.viewsOpen(ctx, c.creds.BotToken, triggerID, view); err != nil {
		log.Printf("slack note modal open failed")
		c.ephemeral(origin.ResponseURL, "Unable to open the note form; please try again.")
	}
}

// applyCardAck shows the clicker the result of the sink: a refusal or a
// stale card as an ephemeral notice (the card stays unchanged), an accepted
// click as the handled card in place of the buttons.
func (c *slackConn) applyCardAck(origin slackCardOrigin, ack InboundAck, err error) {
	switch {
	case err != nil:
		c.ephemeral(origin.ResponseURL, "Unable to process right now; please try again.")
	case ack.Card != nil && ack.Ignored == "":
		c.replaceCard(origin, ack.Card)
	case ack.Toast != "":
		c.ephemeral(origin.ResponseURL, ack.Toast)
	case ack.Ignored != "":
		c.ephemeral(origin.ResponseURL, slackCardStale)
	}
}

// replaceCard swaps the clicked card for its handled state through the
// interaction's response_url (no Web API rate tier involved).
func (c *slackConn) replaceCard(origin slackCardOrigin, card *PushCard) {
	hook := strings.TrimSpace(origin.ResponseURL)
	if hook == "" || !slackResponseURLAllowed(hook, c.channel.allowInsecureWS) {
		return
	}
	text := "\u200b"
	if chunks := ChunkSlackMessage(slackCardText(card)); len(chunks) > 0 {
		text = slackEscape(chunks[0])
	}
	ctx, cancel := context.WithTimeout(c.ctx, sendTimeout)
	defer cancel()
	if err := c.channel.api.postResponsePayload(ctx, hook, map[string]any{"replace_original": true, "text": text, "blocks": slackCardBlocks(card)}); err != nil {
		log.Printf("slack card update failed")
	}
}

// ephemeral answers the clicker only, through the interaction's response_url.
func (c *slackConn) ephemeral(responseURL, text string) {
	hook := strings.TrimSpace(responseURL)
	if hook == "" || !slackResponseURLAllowed(hook, c.channel.allowInsecureWS) {
		return
	}
	ctx, cancel := context.WithTimeout(c.ctx, sendTimeout)
	defer cancel()
	if err := c.channel.api.postResponseURL(ctx, hook, slackEscape(text)); err != nil {
		log.Printf("slack ephemeral notice failed")
	}
}
