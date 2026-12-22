package botinteraction

import (
	"agentflow/internal/domain"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const (
	testSlackAppToken = "xapp-fake-app-token-abcd"
	testSlackBotToken = "xoxb-fake-bot-token-wxyz"
)

func testSlackSecret() string {
	return SlackCredential{AppToken: testSlackAppToken, BotToken: testSlackBotToken}.Encode()
}

func TestParseSlackCredential(t *testing.T) {
	c, err := ParseSlackCredential(" " + testSlackSecret() + " ")
	if err != nil || c.AppToken != testSlackAppToken || c.BotToken != testSlackBotToken {
		t.Fatalf("parse = %+v %v", c, err)
	}
	again, err := ParseSlackCredential(c.Encode())
	if err != nil || again != c {
		t.Fatalf("round trip = %+v %v", again, err)
	}
	for name, secret := range map[string]string{
		"not json":        testSlackBotToken,
		"swapped":         SlackCredential{AppToken: testSlackBotToken, BotToken: testSlackAppToken}.Encode(),
		"missing app":     `{"botToken":"` + testSlackBotToken + `"}`,
		"user token":      `{"appToken":"` + testSlackAppToken + `","botToken":"xoxp-fake-user-token-1234"}`,
		"too short":       `{"appToken":"xapp-1","botToken":"xoxb-1"}`,
		"whitespace":      `{"appToken":"` + testSlackAppToken + ` x","botToken":"` + testSlackBotToken + `"}`,
		"empty":           ``,
		"json array":      `[]`,
		"bot token field": `{"token":"` + testSlackBotToken + `"}`,
	} {
		_, err := ParseSlackCredential(secret)
		if err != ErrSlackCredentialFormat {
			t.Fatalf("%s: err = %v", name, err)
		}
		if strings.Contains(err.Error(), "fake-bot-token") || strings.Contains(err.Error(), "fake-app-token") {
			t.Fatalf("%s: error echoes the secret: %v", name, err)
		}
	}
}

func TestSlackSecretHintAndRedaction(t *testing.T) {
	c, _ := ParseSlackCredential(testSlackSecret())
	hint := SlackSecretHint(c)
	if strings.Contains(hint, "xoxb-") || strings.Contains(hint, "xapp-") || !strings.Contains(hint, "wxyz") || !strings.Contains(hint, "abcd") {
		t.Fatalf("hint = %q", hint)
	}
	msg := "failed with " + testSlackBotToken + " and " + testSlackAppToken
	red := RedactSlackSecrets(msg, c)
	if strings.Contains(red, "xoxb-") || strings.Contains(red, "xapp-") {
		t.Fatalf("redacted = %q", red)
	}
	if MaskIMSecret("abc") != "••••" || MaskDiscordToken("abcdef") != "••••cdef" {
		t.Fatal("mask")
	}
}

func TestChunkSlackMessage(t *testing.T) {
	if ChunkSlackMessage("") != nil {
		t.Fatal("empty")
	}
	long := strings.Repeat("长", 9001)
	chunks := ChunkSlackMessage(long)
	if len(chunks) != 3 {
		t.Fatalf("chunks = %d", len(chunks))
	}
	total := 0
	for _, c := range chunks {
		n := utf8.RuneCountInString(c)
		if n == 0 || n > SlackMaxTextLength {
			t.Fatalf("chunk size %d", n)
		}
		total += n
	}
	if total != 9001 {
		t.Fatalf("total = %d", total)
	}
	if got := ChunkIMText("abc", 0); len(got) != 1 || got[0] != "abc" {
		t.Fatalf("no limit = %v", got)
	}
	// Discord keeps its own 2000 default through the shared helper.
	if got := ChunkDiscordMessage(strings.Repeat("a", 2001), 0); len(got) != 2 {
		t.Fatalf("discord chunks = %d", len(got))
	}
}

func TestSlackEscape(t *testing.T) {
	if got := slackEscape("a < b && c > d"); got != "a &lt; b &amp;&amp; c &gt; d" {
		t.Fatal(got)
	}
	if got := slackUnescape("a &lt; b &amp;&amp; c &gt; d"); got != "a < b && c > d" {
		t.Fatal(got)
	}
}

func TestIMChannelAllowlistAndRateLimiter(t *testing.T) {
	if !imChannelAllowed("C1", nil) || !imChannelAllowed("C1", []string{"C2", "C1"}) || imChannelAllowed("C3", []string{"C1"}) {
		t.Fatal("allowlist")
	}
	lim := NewIMRateLimiter(2, time.Minute)
	now := time.Now()
	if !lim.Allow("U1", now) || !lim.Allow("U1", now) || lim.Allow("U1", now) {
		t.Fatal("limit")
	}
	if !lim.Allow("U2", now) || !lim.Allow("U1", now.Add(2*time.Minute)) || lim.Allow("", now) {
		t.Fatal("window / per user")
	}
	var nilLimiter *IMRateLimiter
	if !nilLimiter.Allow("U1", now) {
		t.Fatal("nil limiter allows")
	}
	bot := domain.NotificationBot{TenantExpected: "G1", AllowedChannelIDs: []string{"c1"}}
	if ok, _ := DiscordAllowed("G1", "c1", bot); !ok {
		t.Fatal("discord allowed")
	}
	if ok, reason := DiscordAllowed("G2", "c1", bot); ok || reason != "guild_not_allowed" {
		t.Fatal("discord guild", reason)
	}
	if ok, reason := DiscordAllowed("G1", "c2", bot); ok || reason != "channel_not_allowed" {
		t.Fatal("discord channel", reason)
	}
}

func slackBot() domain.NotificationBot {
	return domain.NotificationBot{ID: "cfg-slack", Channel: domain.BotChannelSlack, BotID: "A0SLACKAPP", TenantExpected: "T0TEAM"}
}

func TestSlackEventInboundMention(t *testing.T) {
	cb := SlackEventCallback{TeamID: "T0TEAM", APIAppID: "A0SLACKAPP", EventID: "Ev1", Event: SlackEvent{
		Type: "app_mention", User: "U1", Text: "<@UBOT> what is &lt;run&gt; status?", TS: "100.1", Channel: "C1", ChannelType: "channel",
	}}
	ev, ok := slackEventInbound(slackBot(), "UBOT", "env-1", cb)
	if !ok {
		t.Fatal("mention ignored")
	}
	if ev.Channel != ChannelSlack || ev.AppID != "A0SLACKAPP" || ev.TenantKey != "T0TEAM" || ev.EventID != "Ev1" {
		t.Fatalf("identity = %+v", ev)
	}
	if ev.Text != "what is <run> status?" || ev.ChatType != "group" || ev.ChatID != "C1" || !ev.Mentioned || ev.MsgType != "text" {
		t.Fatalf("event = %+v", ev)
	}
	if ev.MessageID != "msg:C1:100.1" || ev.Route.MessageID != "100.1" || ev.Route.Webhook != "" {
		t.Fatalf("route = %+v id=%s", ev.Route, ev.MessageID)
	}
	// A mention inside a thread answers in that thread.
	cb.Event.ThreadTS = "90.0"
	ev, _ = slackEventInbound(slackBot(), "UBOT", "env-1", cb)
	if ev.Route.MessageID != "90.0" {
		t.Fatalf("thread = %+v", ev.Route)
	}
}

func TestSlackEventInboundDirectMessage(t *testing.T) {
	dm := func(text string) SlackEventCallback {
		return SlackEventCallback{TeamID: "T0TEAM", APIAppID: "A0SLACKAPP", Event: SlackEvent{Type: "message", User: "U1", Text: text, TS: "200.2", Channel: "D1", ChannelType: "im"}}
	}
	ev, ok := slackEventInbound(slackBot(), "UBOT", "env-2", dm("hello there"))
	if !ok || ev.ChatType != "single" || ev.Text != "hello there" || ev.Route.MessageID != "" || ev.EventID != "env-2" {
		t.Fatalf("dm = %+v ok=%v", ev, ok)
	}
	for text, want := range map[string]string{"link": "/link", "LINK  ABC123": "/link ABC123", "unbind": "/unbind", "link to docs please": "link to docs please"} {
		ev, _ = slackEventInbound(slackBot(), "UBOT", "env-2", dm(text))
		if ev.Text != want {
			t.Fatalf("%q => %q want %q", text, ev.Text, want)
		}
	}
	ignored := []SlackEventCallback{
		{Event: SlackEvent{Type: "message", Subtype: "message_changed", User: "U1", Text: "x", TS: "1", Channel: "D1", ChannelType: "im"}},
		{Event: SlackEvent{Type: "message", BotID: "B1", User: "U1", Text: "x", TS: "1", Channel: "D1", ChannelType: "im"}},
		{Event: SlackEvent{Type: "message", User: "UBOT", Text: "x", TS: "1", Channel: "D1", ChannelType: "im"}},
		{Event: SlackEvent{Type: "message", User: "U1", Text: "x", TS: "1", Channel: "C1", ChannelType: "channel"}},
		{Event: SlackEvent{Type: "app_mention", User: "U1", Text: "<@UBOT> x", TS: "1", Channel: "D1", ChannelType: "im"}},
		{Event: SlackEvent{Type: "reaction_added", User: "U1", TS: "1", Channel: "C1"}},
	}
	for i, cb := range ignored {
		if _, ok := slackEventInbound(slackBot(), "UBOT", "env", cb); ok {
			t.Fatalf("event %d should be ignored", i)
		}
	}
}

func TestSlackCommandInbound(t *testing.T) {
	cmd := SlackSlashCommand{TeamID: "T0TEAM", APIAppID: "A0SLACKAPP", ChannelID: "C1", UserID: "U1", UserName: "alice", Command: "/ask", Text: "how many runs?", ResponseURL: "https://hooks.slack.com/commands/T/1/abc", TriggerID: "trig-1"}
	ev, ok := slackCommandInbound(slackBot(), "env-3", cmd)
	if !ok || ev.Text != "how many runs?" || ev.MessageID != "cmd:trig-1" || ev.SenderName != "alice" || ev.ChatType != "group" {
		t.Fatalf("ask = %+v ok=%v", ev, ok)
	}
	if ev.Route.Webhook != cmd.ResponseURL || !ev.Route.Ephemeral || ev.Route.ExpiresAt.Before(time.Now().Add(25*time.Minute)) {
		t.Fatalf("route = %+v", ev.Route)
	}
	cmd.Command, cmd.Text = "/link", ""
	if ev, _ = slackCommandInbound(slackBot(), "env-3", cmd); ev.Text != "/link" {
		t.Fatal(ev.Text)
	}
	cmd.Text = " CODE42 "
	if ev, _ = slackCommandInbound(slackBot(), "env-3", cmd); ev.Text != "/link CODE42" {
		t.Fatal(ev.Text)
	}
	cmd.ChannelID = "D9"
	if ev, _ = slackCommandInbound(slackBot(), "env-3", cmd); ev.ChatType != "single" {
		t.Fatal(ev.ChatType)
	}
	// /task keeps its description as ordinary text; an empty /task asks
	// for the usage.
	cmd.Command, cmd.Text = "/task", " fix the &lt;login&gt; page "
	if ev, ok := slackCommandInbound(slackBot(), "env-4", cmd); !ok || ev.Text != "/task fix the <login> page" || !ev.Route.Ephemeral {
		t.Fatalf("task = %+v ok=%v", ev, ok)
	}
	cmd.Text = ""
	if ev, ok := slackCommandInbound(slackBot(), "env-5", cmd); !ok || ev.Text != "/task" {
		t.Fatalf("empty task = %+v ok=%v", ev, ok)
	}
	for _, bad := range []SlackSlashCommand{
		{Command: "/ask", Text: " ", UserID: "U1", ChannelID: "C1", ResponseURL: "https://hooks.slack.com/x", TriggerID: "t"},
		{Command: "/deploy", Text: "x", UserID: "U1", ChannelID: "C1", ResponseURL: "https://hooks.slack.com/x", TriggerID: "t"},
		{Command: "/link", Text: "a b", UserID: "U1", ChannelID: "C1", ResponseURL: "https://hooks.slack.com/x", TriggerID: "t"},
		{Command: "/ask", Text: "x", ChannelID: "C1", ResponseURL: "https://hooks.slack.com/x", TriggerID: "t"},
		{Command: "/ask", Text: "x", UserID: "U1", ChannelID: "C1", TriggerID: "t"},
	} {
		if _, ok := slackCommandInbound(slackBot(), "env", bad); ok {
			t.Fatalf("accepted %+v", bad)
		}
	}
}

func TestSlackResponseURLAllowed(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://hooks.slack.com/commands/T/1/abc": true,
		"https://slack.com/x":                      true,
		"http://hooks.slack.com/commands":          false,
		"https://hooks.slack.com.evil.test/x":      false,
		"https://evil.test/hooks.slack.com":        false,
		"https://user@hooks.slack.com/x":           false,
		"not a url":                                false,
	} {
		if got := slackResponseURLAllowed(raw, false); got != want {
			t.Fatalf("%s = %v", raw, got)
		}
	}
	if !slackResponseURLAllowed("http://127.0.0.1:1234/hook", true) {
		t.Fatal("insecure test host")
	}
}

func TestSlackEnvelopeDecode(t *testing.T) {
	var env SlackEnvelope
	raw := `{"type":"hello","num_connections":1,"connection_info":{"app_id":"A0SLACKAPP"}}`
	if err := json.Unmarshal([]byte(raw), &env); err != nil || env.Type != SlackEnvelopeHello || env.ConnectionInfo.AppID != "A0SLACKAPP" {
		t.Fatalf("hello = %+v %v", env, err)
	}
	raw = `{"type":"disconnect","reason":"refresh_requested"}`
	if err := json.Unmarshal([]byte(raw), &env); err != nil || env.Reason != "refresh_requested" {
		t.Fatalf("disconnect = %+v", env)
	}
}
