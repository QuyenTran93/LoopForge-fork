package httpapi

import (
	"agentflow/internal/botinteraction"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

const imTaskSlackBotToken = "xoxb-fake-bot-token-wxyz"

// slackTaskAPI is a Slack Web API fake for the /task progress thread.
type slackTaskAPI struct {
	srv   *httptest.Server
	mu    sync.Mutex
	posts []map[string]any
	fail  bool
}

func newSlackTaskAPI(t *testing.T) *slackTaskAPI {
	f := &slackTaskAPI{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+imTaskSlackBotToken || r.URL.Path != "/api/chat.postMessage" {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid_auth"})
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.posts = append(f.posts, body)
		fail := f.fail
		f.mu.Unlock()
		if fail {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "not_in_channel"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "ts": "1700000000.0001"})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func imTaskWorkflows(t *testing.T, s *repo.Store) {
	t.Helper()
	for _, wf := range []domain.WorkflowDefinition{
		{ID: "wf-channel", Name: "Channel SOP", ProjectID: "p", SandboxProfileID: "test-native", Nodes: []domain.WorkflowNode{{ID: "n1", Name: "Step", Type: "agent", AgentID: "dev", MaxAttempts: 1}}},
		{ID: "wf-default", Name: "Default SOP", ProjectID: "p", SandboxProfileID: "test-native", Nodes: []domain.WorkflowNode{{ID: "n1", Name: "Step", Type: "agent", AgentID: "dev", MaxAttempts: 1}}},
	} {
		if err := s.PutWorkflow(wf); err != nil {
			t.Fatal(err)
		}
	}
}

func imTaskIssue(t *testing.T, s *repo.Store, text string) domain.Issue {
	t.Helper()
	for _, iss := range s.Issues() {
		if iss.ProjectID == "p" && strings.Contains(iss.Description, text) {
			return iss
		}
	}
	t.Fatalf("issue %q not created", text)
	return domain.Issue{}
}

func imTaskOriginChat(t *testing.T, s *repo.Store, issueID string) string {
	t.Helper()
	var chats []string
	if err := s.DB.Table("bot_chat_origins").Where("issue_id = ?", issueID).Pluck("chat_id", &chats).Error; err != nil || len(chats) != 1 {
		t.Fatalf("origin of %s = %v %v", issueID, chats, err)
	}
	return chats[0]
}

// Slack /task goes through the shared core: SOP map → bot default →
// project SOP, the requirement is assigned to the sender, and run progress
// is pushed to a thread under a starter message ("<channel>:<ts>").
func TestHandleIMTaskSlackCreatesIssueAndOpensThread(t *testing.T) {
	s, h, _ := botFixture(t)
	api := newSlackTaskAPI(t)
	h.notifications.service.Interactions.RegisterChannel(botinteraction.NewSlackChannelAt(api.srv.URL + "/api"))
	imTaskWorkflows(t, s)
	bot := domain.NotificationBot{
		ID: "b-slack", BotID: "A0SLACK", ProjectID: "p", OwnerID: 42, Channel: domain.BotChannelSlack,
		Enabled: true, InteractionEnabled: true, Model: domain.DefaultNotificationReportModel, WriteApproval: domain.BotWriteAuto,
		TenantExpected: "T0TEAM", DefaultWorkflowID: "wf-default", ChannelWorkflowIDs: map[string]string{"C0SPECIAL": "wf-channel"},
	}
	if err := s.SaveNotificationBot(bot, botinteraction.SlackCredential{AppToken: "xapp-fake-app-token-abcd", BotToken: imTaskSlackBotToken}.Encode()); err != nil {
		t.Fatal(err)
	}
	bot, _ = s.NotificationBot(bot.ID)
	bindBotTestUser(t, s, bot, "U0ALICE", 43)
	user, _ := s.User(43)

	reply, handled := h.handleIMTask(context.Background(), bot, domain.BotConversation{ID: "conv-s1", ChatID: "C0SPECIAL", ChatType: "group"},
		domain.BotInteraction{ID: "i1", SenderID: "U0ALICE", SenderName: "alice", Content: "/task fix the <login> page", PlatformEventID: "env-1"}, user, h.slackTaskChannel())
	if !handled || !strings.Contains(reply, "Created requirement") {
		t.Fatalf("reply = %q", reply)
	}
	issue := imTaskIssue(t, s, "fix the <login> page")
	if issue.WorkflowID != "wf-channel" || issue.AssigneeUserID != 43 || issue.Kind != "requirement" || issue.Source != "local" {
		t.Fatalf("issue = %+v", issue)
	}
	if ops := issue.Operations; len(ops) == 0 || ops[0].Detail != "Slack /task created requirement" || ops[0].ActorChannel != domain.BotChannelSlack || ops[0].ActorSender != "U0ALICE" {
		t.Fatalf("operations = %+v", issue.Operations)
	}
	api.mu.Lock()
	starter := api.posts
	api.mu.Unlock()
	if len(starter) != 1 || starter[0]["channel"] != "C0SPECIAL" || starter[0]["thread_ts"] != nil || !strings.Contains(starter[0]["text"].(string), "fix the &lt;login&gt; page") {
		t.Fatalf("starter = %v", starter)
	}
	if chat := imTaskOriginChat(t, s, issue.ID); chat != "C0SPECIAL:1700000000.0001" {
		t.Fatalf("origin chat = %q", chat)
	}

	// Another channel falls back to the bot default SOP; a thread that
	// cannot be opened keeps progress in the channel itself.
	api.mu.Lock()
	api.fail = true
	api.mu.Unlock()
	reply, handled = h.handleIMTask(context.Background(), bot, domain.BotConversation{ID: "conv-s2", ChatID: "C0OTHER", ChatType: "group"},
		domain.BotInteraction{ID: "i2", SenderID: "U0ALICE", Content: "/task second one"}, user, h.slackTaskChannel())
	if !handled || !strings.Contains(reply, "Created requirement") {
		t.Fatalf("reply = %q", reply)
	}
	second := imTaskIssue(t, s, "second one")
	if second.WorkflowID != "wf-default" {
		t.Fatalf("workflow = %q", second.WorkflowID)
	}
	if chat := imTaskOriginChat(t, s, second.ID); chat != "C0OTHER" {
		t.Fatalf("origin chat = %q", chat)
	}
}

// Without a channel map or bot default, /task uses the project SOP; write
// policy read-only refuses and confirm only drafts. The same rules apply to
// Discord and Slack because both call the shared core.
func TestHandleIMTaskWritePolicyAndProjectSOP(t *testing.T) {
	s, h, _ := botFixture(t)
	imTaskWorkflows(t, s)
	project, _ := s.Project("p")
	project.WorkflowID = "wf-default"
	s.PutProject(project)
	user, _ := s.User(43)
	for _, kind := range []string{domain.BotChannelDiscord, domain.BotChannelSlack} {
		ch := h.slackTaskChannel()
		if kind == domain.BotChannelDiscord {
			ch = imTaskChannel{Name: "Discord", Format: FormatDiscordTaskProgress}
		}
		bot := domain.NotificationBot{ID: "b-" + kind, BotID: "app-" + kind, ProjectID: "p", OwnerID: 42, Channel: kind, Enabled: true, InteractionEnabled: true,
			Model: domain.DefaultNotificationReportModel, WriteApproval: domain.BotWriteReadOnly, TenantExpected: "t"}
		if err := s.SaveNotificationBot(bot, "x"); err != nil {
			t.Fatal(err)
		}
		bot, _ = s.NotificationBot(bot.ID)
		bindBotTestUser(t, s, bot, "sender-"+kind, 43)
		conv := domain.BotConversation{ID: "conv-" + kind, ChatID: "chan-" + kind, ChatType: "group"}
		item := domain.BotInteraction{ID: "ro-" + kind, SenderID: "sender-" + kind, Content: "/task readonly " + kind}
		if reply, handled := h.handleIMTask(context.Background(), bot, conv, item, user, ch); !handled || !strings.Contains(reply, "read-only") {
			t.Fatalf("%s readonly = %v %q", kind, handled, reply)
		}
		before := len(s.Issues())
		bot.WriteApproval = domain.BotWriteConfirm
		if err := s.SaveNotificationBot(bot, ""); err != nil {
			t.Fatal(err)
		}
		bot, _ = s.NotificationBot(bot.ID)
		item.ID, item.Content, item.PlatformEventID = "cf-"+kind, "/task confirm "+kind, "ev-"+kind
		if reply, handled := h.handleIMTask(context.Background(), bot, conv, item, user, ch); !handled || !strings.Contains(reply, "Ready to create requirement") {
			t.Fatalf("%s confirm = %v %q", kind, handled, reply)
		}
		if len(s.Issues()) != before {
			t.Fatalf("%s confirm created an issue", kind)
		}
		bot.WriteApproval = domain.BotWriteAuto
		if err := s.SaveNotificationBot(bot, ""); err != nil {
			t.Fatal(err)
		}
		bot, _ = s.NotificationBot(bot.ID)
		item.ID, item.Content = "auto-"+kind, "/task auto "+kind
		if reply, handled := h.handleIMTask(context.Background(), bot, conv, item, user, ch); !handled || !strings.Contains(reply, "Created requirement") {
			t.Fatalf("%s auto = %v %q", kind, handled, reply)
		}
		if issue := imTaskIssue(t, s, "auto "+kind); issue.WorkflowID != "wf-default" {
			t.Fatalf("%s project SOP = %q", kind, issue.WorkflowID)
		}
		// Usage and non-task text.
		if reply, handled := h.handleIMTask(context.Background(), bot, conv, domain.BotInteraction{Content: "/task"}, user, ch); !handled || !strings.Contains(reply, "Usage") {
			t.Fatalf("%s usage = %v %q", kind, handled, reply)
		}
		if _, handled := h.handleIMTask(context.Background(), bot, conv, domain.BotInteraction{Content: "/taskforce"}, user, ch); handled {
			t.Fatalf("%s handled /taskforce", kind)
		}
	}
}

func TestFormatSlackTaskProgress(t *testing.T) {
	out := FormatSlackTaskProgress([]string{"Created requirement LOOP-1", " ", "Started SOP run-1"}, "https://p/run", "https://p/issue", "")
	if out != "• Created requirement LOOP-1\n• Started SOP run-1\nRun: https://p/run\nLink: https://p/issue" {
		t.Fatalf("out = %q", out)
	}
	if long := FormatSlackTaskProgress([]string{strings.Repeat("x", 9000)}, "", "", ""); utf8.RuneCountInString(long) > botinteraction.SlackMaxTextLength {
		t.Fatalf("len = %d", utf8.RuneCountInString(long))
	}
	if FormatSlackTaskProgress(nil, "", "", "") != "The task has been accepted." {
		t.Fatal("empty progress")
	}
}
