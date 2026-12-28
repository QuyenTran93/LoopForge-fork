package httpapi

import (
	"agentflow/internal/botinteraction"
	"agentflow/internal/credcrypt"
	"agentflow/internal/domain"
	"agentflow/internal/locale"
	"agentflow/internal/notification"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	slackTestAppToken = "xapp-fake-app-token-6789"
	slackTestBotToken = "xoxb-fake-bot-token-0000"
)

func slackTestSecret(app, bot string) string {
	return botinteraction.SlackCredential{AppToken: app, BotToken: bot}.Encode()
}

// slackWebAPIFake answers auth.test, bots.info and apps.connections.open for
// workspace T0TEAM.
func slackWebAPIFake(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/auth.test":
			if auth != "Bearer "+slackTestBotToken {
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid_auth"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "team_id": "T0TEAM", "team": "Acme", "user_id": "UBOT", "bot_id": "B1"})
		case "/bots.info":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "bot": map[string]any{"app_id": "A0SLACKAPP"}})
		case "/apps.connections.open":
			if auth != "Bearer "+slackTestAppToken {
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid_auth"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "url": "wss://wss.example/link"})
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestBotChannelOpenIncludesSlack(t *testing.T) {
	bot := domain.NotificationBot{Channel: domain.BotChannelSlack}
	if !botChannelOpen(domain.BotChannelSlack) || botChannelName(bot) != "Slack" || bot.ChannelKind() != domain.BotChannelSlack {
		t.Fatal("slack channel")
	}
	if botClarifyCards(bot) {
		t.Fatal("Slack clarifications are text until cards ship")
	}
}

func TestSlackBotSaveValidatesVerifiesAndSealsSecret(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	keyring, err := credcrypt.Parse("k1:" + base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))))
	if err != nil {
		t.Fatal(err)
	}
	f.s.SetCredentialKeyring(keyring)
	nh := &notificationHandlers{deps: &deps{repo: f.s, engine: f.e}, service: notification.New(f.s)}
	nh.service.Interactions.RegisterChannel(botinteraction.NewSlackChannelAt(slackWebAPIFake(t).URL))
	save := func(method, path string, body map[string]any) (int, map[string]any, string) {
		rec := cvBDirectHandlerRequest(t, f, method, path, body, nh.bots, nil, true)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out, rec.Body.String()
	}
	base := func() map[string]any {
		return map[string]any{
			"projectId": "platform", "name": "Slack", "channel": "slack", "botId": "A0SLACKAPP",
			"secret": slackTestSecret(slackTestAppToken, slackTestBotToken), "enabled": true, "interactionEnabled": true,
			"tenantKey": "T0TEAM",
		}
	}
	noTokens := func(raw string) {
		t.Helper()
		if strings.Contains(raw, "xoxb-") || strings.Contains(raw, "xapp-") || strings.Contains(raw, "fake-bot-token") {
			t.Fatalf("response leaks a token: %s", raw)
		}
	}
	cases := []struct {
		name string
		edit func(map[string]any)
		code string
		msg  string
	}{
		{"missing team", func(b map[string]any) { delete(b, "tenantKey") }, "tenant_required", "Team ID"},
		{"bad team", func(b map[string]any) { b["tenantKey"] = "team one" }, "", "Team ID format"},
		{"bad app id", func(b map[string]any) { b["botId"] = "app-1" }, "", "App ID format"},
		{"plain token", func(b map[string]any) { b["secret"] = slackTestBotToken }, "credential_invalid", "JSON"},
		{"swapped tokens", func(b map[string]any) { b["secret"] = slackTestSecret(slackTestBotToken, slackTestAppToken) }, "credential_invalid", "JSON"},
		{"wrong bot token", func(b map[string]any) {
			b["secret"] = slackTestSecret(slackTestAppToken, "xoxb-fake-wrong-bot-token")
		}, "credential_invalid", "invalid_auth"},
		{"wrong team", func(b map[string]any) { b["tenantKey"] = "T0OTHER" }, "credential_invalid", "T0OTHER"},
		{"wrong app token", func(b map[string]any) {
			b["secret"] = slackTestSecret("xapp-fake-wrong-app-token", slackTestBotToken)
		}, "credential_invalid", "App-level token"},
		{"auto writes", func(b map[string]any) { b["writeApproval"] = "auto" }, "", "read-only"},
		{"bad channel", func(b map[string]any) { b["allowedChannelIds"] = []string{"general"} }, "", "Channel ID"},
		{"bad channel sop map", func(b map[string]any) { b["channelWorkflowIds"] = map[string]string{"general": "wf-2"} }, "", "Channel to SOP mapping"},
	}
	for _, tc := range cases {
		body := base()
		tc.edit(body)
		code, out, raw := save(http.MethodPost, "/api/notification-bots", body)
		noTokens(raw)
		msg, _ := out["error"].(string)
		if code != 400 || (tc.code != "" && out["code"] != tc.code) || !strings.Contains(msg, tc.msg) {
			t.Fatalf("%s = %d %v", tc.name, code, out)
		}
	}

	ok := base()
	ok["allowedChannelIds"] = []string{" C1 ", "C1", "G2"}
	ok["defaultWorkflowId"] = "wf-1"
	ok["channelWorkflowIds"] = map[string]string{" C1 ": " wf-2 ", "": "wf-x", "C9": ""}
	ok["writeApproval"] = "confirm"
	ok["shared"] = true
	code, out, raw := save(http.MethodPost, "/api/notification-bots", ok)
	if code != 200 {
		t.Fatalf("create = %d %s", code, raw)
	}
	noTokens(raw)
	if out["channel"] != "slack" || out["secretConfigured"] != true || out["tenantExpected"] != "T0TEAM" || out["health"] != "ready" || out["shared"] != true {
		t.Fatalf("created = %v", out)
	}
	hint, _ := out["secretHint"].(string)
	if !strings.Contains(hint, "6789") || !strings.Contains(hint, "0000") {
		t.Fatalf("hint = %q", hint)
	}
	id := out["id"].(string)
	stored, _ := f.s.NotificationBot(id)
	if len(stored.AllowedChannelIDs) != 2 || stored.AllowedChannelIDs[0] != "C1" || stored.DefaultWorkflowID != "wf-1" || stored.WriteApproval != domain.BotWriteConfirm || stored.TenantState != domain.BotTenantAwaiting {
		t.Fatalf("stored = %+v", stored)
	}
	if len(stored.ChannelWorkflowIDs) != 1 || stored.ChannelWorkflowIDs["C1"] != "wf-2" {
		t.Fatalf("stored channel SOP map = %v", stored.ChannelWorkflowIDs)
	}
	var sealed string
	f.s.DB.Table("user_bot_credentials").Where("bot_id = ?", id).Pluck("ciphertext", &sealed)
	if !strings.HasPrefix(sealed, "lf1:") || strings.Contains(sealed, "xoxb-") || strings.Contains(sealed, "xapp-") {
		t.Fatalf("stored secret not sealed: %q", sealed)
	}
	if secret, err := f.s.BotCredential(id); err != nil || secret != slackTestSecret(slackTestAppToken, slackTestBotToken) {
		t.Fatalf("credential = %v", err)
	}
	// Listing never returns the tokens either.
	rec := cvBDirectHandlerRequest(t, f, http.MethodGet, "/api/notification-bots?projectId=platform", nil, nh.bots, nil, true)
	noTokens(rec.Body.String())
	if !regexp.MustCompile(`"secretConfigured":true`).MatchString(rec.Body.String()) {
		t.Fatalf("list = %s", rec.Body.String())
	}
}

// Slack binding: the link reply names /link (never /bind), the claim page
// shows "/link CODE", and "/link CODE" from the same sender binds the
// Slack user id to the account, which then executes turns.
func TestSlackBindingFlow(t *testing.T) {
	s, assistant, _ := botFixture(t)
	bot := domain.NotificationBot{ID: "b-slack", BotID: "A0SLACKAPP", ProjectID: "p", OwnerID: 42, Channel: domain.BotChannelSlack, Enabled: true, InteractionEnabled: true, Model: domain.DefaultNotificationReportModel}
	if err := s.SaveNotificationBot(bot, slackTestSecret(slackTestAppToken, slackTestBotToken)); err != nil {
		t.Fatal(err)
	}
	h := &botIdentityHandlers{deps: assistant.deps, publicURL: staticPublicURL("https://platform.example/")}
	handled, reply, err := h.message(bot, domain.BotInteraction{SenderID: "U0SLACKUSER", Content: "/link"}, locale.ForMessage("/link"))
	if err != nil || !handled {
		t.Fatal(reply, err)
	}
	if !strings.Contains(reply, "/bot-bind.html#request=") || !strings.Contains(reply, "/link") || strings.Contains(reply, "/bind ") {
		t.Fatalf("link reply = %q", reply)
	}
	// Unbound sender asking a question gets the pending-link guidance.
	handled, pending, err := h.message(bot, domain.BotInteraction{SenderID: "U0SLACKUSER", Content: "status?"}, locale.English)
	if err != nil || !handled || strings.Contains(pending, "/bind") || !strings.Contains(pending, "/link") {
		t.Fatalf("pending = %q %v", pending, err)
	}
	if _, err := assistant.botExecutionUser(bot, "U0SLACKUSER"); err == nil {
		t.Fatal("unbound Slack user executed")
	}
	// Bind through the platform (claim) and confirm with /link CODE.
	now := time.Now().UTC()
	token, err := s.NewBotBindingChallenge(bot, "U0SLACKBIND", now, true)
	if err != nil {
		t.Fatal(err)
	}
	code, err := s.ClaimBotBindingChallenge(token, 43, now)
	if err != nil {
		t.Fatal(err)
	}
	// Another Slack user cannot use the code.
	if _, bad, _ := h.message(bot, domain.BotInteraction{SenderID: "U0SOMEONEELSE", Content: "/link " + code}, locale.English); strings.Contains(bad, "Linked platform account") {
		t.Fatalf("other sender = %q", bad)
	}
	if _, err := s.BotUserBinding(bot.IdentityScope(), "U0SOMEONEELSE"); err == nil {
		t.Fatal("code bound another sender")
	}
	handled, done, err := h.message(bot, domain.BotInteraction{SenderID: "U0SLACKBIND", Content: "/link " + code}, locale.English)
	if err != nil || !handled || !strings.Contains(done, "other-user") {
		t.Fatalf("confirm = %q %v", done, err)
	}
	binding, err := s.BotUserBinding(bot.IdentityScope(), "U0SLACKBIND")
	if err != nil || binding.UserID != 43 || binding.Channel != domain.BotChannelSlack || binding.ConfigID != bot.ID {
		t.Fatalf("binding = %+v %v", binding, err)
	}
	user, err := assistant.botExecutionUser(bot, "U0SLACKBIND")
	if err != nil || user.ID != 43 {
		t.Fatalf("execution user = %+v %v", user, err)
	}
	// Bound senders pass through to the assistant.
	if handled, _, _ := h.message(bot, domain.BotInteraction{SenderID: "U0SLACKBIND", Content: "status?"}); handled {
		t.Fatal("bound sender stuck in identity flow")
	}
}

func TestSlackBindingClaimHint(t *testing.T) {
	s, assistant, _ := botFixture(t)
	bot := domain.NotificationBot{ID: "b-slack-claim", BotID: "A0SLACKAPP", ProjectID: "p", OwnerID: 42, Channel: domain.BotChannelSlack, Enabled: true, InteractionEnabled: true}
	if err := s.SaveNotificationBot(bot, slackTestSecret(slackTestAppToken, slackTestBotToken)); err != nil {
		t.Fatal(err)
	}
	h := &botIdentityHandlers{deps: assistant.deps, publicURL: staticPublicURL("https://platform.example/")}
	token, err := s.NewBotBindingChallenge(bot, "U0CLAIM", time.Now().UTC(), true)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := h.bindingMeta(token, domain.User{ID: 43, LoginName: "other-user"})
	if err != nil || meta["channel"] != domain.BotChannelSlack || meta["channelName"] != "Slack" {
		t.Fatalf("meta = %v %v", meta, err)
	}
}
