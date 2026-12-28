package httpapi

import (
	"agentflow/internal/botinteraction"
	"agentflow/internal/domain"
	"agentflow/internal/locale"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// The IM "/task <description>" command (Discord, Slack): a bound user
// creates a local requirement in the Bot's project and, when the write
// policy allows, starts its SOP with progress reported back to a thread of
// the chat. The channel adapters only differ in how the progress thread is
// opened and how the reply is formatted (imTaskChannel).

const imTaskDescMax = 2000
const imTaskTitleMax = 80

// imTaskChannel is what a channel contributes to /task.
type imTaskChannel struct {
	// Name is the channel shown in the issue history ("Discord", "Slack").
	Name string
	// OpenThread opens the progress thread under the chat channelID and
	// returns the chat id progress is pushed to, or "" to stay in the
	// channel. threadKey identifies the /task message.
	OpenThread func(ctx context.Context, bot domain.NotificationBot, channelID, threadKey, title string) string
	// Format renders the steps, links and error of the reply.
	Format func(steps []string, runURL, issueURL, errMsg string) string
}

// handleIMTask handles "/task …" from a bound user. Non-task messages
// return handled=false so the normal model path continues.
func (h *assistantHandlers) handleIMTask(ctx context.Context, bot domain.NotificationBot, conv domain.BotConversation, item domain.BotInteraction, user domain.User, ch imTaskChannel) (string, bool) {
	cmd := botIdentityCommand(item.Content)
	desc, ok := imTaskDescription(cmd)
	if !ok {
		return "", false
	}
	if desc == "" {
		return "Usage: `/task requirement description`\nThe requirement will be created in the current project and started by channel/default/project SOP. The description is treated as ordinary text and will not be executed as a command.", true
	}
	if utf8.RuneCountInString(desc) > imTaskDescMax {
		desc = truncateRunes(desc, imTaskDescMax)
	}
	// SOP map keys are channel IDs; conv.ChatID is the channel the command
	// came from (never a thread id before bind).
	channelID := strings.TrimSpace(conv.ChatID)
	workflowID := imTaskWorkflowID(bot, channelID)
	if workflowID == "" {
		if project, ok := h.repo.Project(bot.ProjectID); ok {
			workflowID = strings.TrimSpace(project.WorkflowID)
		}
	}
	title := truncateRunes(desc, imTaskTitleMax)

	switch bot.EffectiveWriteApproval() {
	case domain.BotWriteReadOnly:
		return "Currently Bot is in read-only mode: `/task` needs to create requirements and start SOP. Please go to the platform page to operate, or ask the administrator to change the writing strategy to \"Webpage Confirmation\" or \"Automatic Execution\".", true
	case domain.BotWriteConfirm:
		body, err := json.Marshal(map[string]any{
			"projectId": bot.ProjectID, "title": title, "description": desc,
			"kind": "requirement", "source": "local", "workflowId": workflowID,
			"assigneeUserId": user.ID, "priority": "medium", "status": "todo",
		})
		if err != nil {
			return "Failed to prepare the requirement draft, please try again later or go to the platform page to create it manually.", true
		}
		head := "Ready to create requirement \"" + title + "\"."
		return head + h.confirmBotDrafts(ctx, bot, user, item, []assistantDraft{{Tool: "issues_save", Body: body}}), true
	}

	issue := domain.Issue{
		ID:             fmt.Sprintf("issue-%d", time.Now().UnixNano()),
		ProjectID:      bot.ProjectID,
		Title:          title,
		Description:    desc,
		Status:         "todo",
		Priority:       "medium",
		Kind:           "requirement",
		Source:         "local",
		WorkflowID:     workflowID,
		AssigneeUserID: user.ID,
	}
	actor := strings.TrimSpace(user.ChineseName)
	if actor == "" {
		actor = user.LoginName
	}
	issue.AppendOperation(domain.IssueOperation{
		Actor: actor, ActorUserID: user.ID, Action: "create",
		Detail:       ch.Name + " /task created requirement",
		ActorChannel: bot.ChannelKind(), ActorSender: item.SenderID, ActorSenderName: item.SenderName,
	})
	if err := h.repo.PutIssue(issue); err != nil {
		return "Failed to create the requirement, please try again later or go to the platform page to create it manually.", true
	}
	stored, ok := h.repo.Issue(issue.ID)
	if !ok {
		stored = issue
	}
	progressChatID := channelID
	threadKey := strings.TrimSpace(item.PlatformEventID)
	if threadKey == "" {
		threadKey = item.ID
	}
	if ch.OpenThread != nil {
		if threadID := ch.OpenThread(ctx, bot, channelID, threadKey, title); threadID != "" {
			progressChatID = threadID
		}
	}
	origin := domain.BotChatOrigin{
		ConfigID: bot.ID, ProjectID: bot.ProjectID, ConversationID: conv.ID,
		ChatType: conv.ChatType, ChatID: progressChatID, SenderID: item.SenderID, UserID: user.ID,
	}
	h.recordBotOrigin(origin, true, stored.ID)
	task, err := dispatchIssue(h.deps, dispatchRequest{
		IssueID: stored.ID, WorkflowID: workflowID, TriggerUserID: user.ID, ChatOrigin: &origin,
	})
	label := h.botIssueTitle(locale.English, stored)
	if err != nil {
		return "Created requirement " + label + ", but failed to start SOP: " + truncateRunes(err.Error(), 200) + ". You can start it manually on the platform.", true
	}
	runURL, issueURL := imTaskLinks(h, stored, task)
	steps := []string{"Created requirement " + label, "Started SOP " + botRunLabel(task.RunID)}
	format := ch.Format
	if format == nil {
		format = FormatDiscordTaskProgress
	}
	return format(steps, runURL, issueURL, ""), true
}

func imTaskDescription(cmd string) (desc string, ok bool) {
	switch {
	case cmd == "/task":
		return "", true
	case strings.HasPrefix(cmd, "/task "):
		return strings.TrimSpace(strings.TrimPrefix(cmd, "/task ")), true
	default:
		return "", false
	}
}

// imTaskWorkflowID resolves the SOP of a /task: the channel map, then the
// Bot default. Empty falls back to the project SOP.
func imTaskWorkflowID(bot domain.NotificationBot, chatID string) string {
	chatID = strings.TrimSpace(chatID)
	if chatID != "" && bot.ChannelWorkflowIDs != nil {
		if wf := strings.TrimSpace(bot.ChannelWorkflowIDs[chatID]); wf != "" {
			return wf
		}
	}
	return strings.TrimSpace(bot.DefaultWorkflowID)
}

func imTaskLinks(h *assistantHandlers, issue domain.Issue, task domain.Task) (runURL, issueURL string) {
	base := ""
	if h.notifications != nil && h.notifications.service != nil {
		base = h.notifications.service.PublicAddress()
	}
	if !domain.UsablePublicURL(base) {
		return "", ""
	}
	base = strings.TrimRight(base, "/")
	if issue.ID != "" {
		issueURL = base + "/?view=issues&issue=" + issue.ID
	}
	if task.RunID != "" {
		runURL = base + "/?view=runs&run=" + task.RunID
	} else if task.ID != "" {
		runURL = base + "/?view=runs&task=" + task.ID
	}
	return runURL, issueURL
}

// formatIMTaskProgress builds the bullet list reply of /task, cut to limit.
func formatIMTaskProgress(steps []string, runURL, linkURL, errMsg string, chunk func(string) []string) string {
	var b strings.Builder
	line := func(s string) {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(s)
	}
	for _, step := range steps {
		if step = strings.TrimSpace(step); step != "" {
			line("• " + step)
		}
	}
	if u := strings.TrimSpace(runURL); u != "" {
		line("Run: " + u)
	}
	if u := strings.TrimSpace(linkURL); u != "" {
		line("Link: " + u)
	}
	if msg := strings.TrimSpace(errMsg); msg != "" {
		line("Error: " + msg)
	}
	out := b.String()
	if out == "" {
		out = "The task has been accepted."
	}
	chunks := chunk(out)
	if len(chunks) == 0 {
		return ""
	}
	return chunks[0]
}

// slackTaskChannel is the Slack side of /task: progress goes to a thread
// under a starter message the bot posts in the channel (or DM) the command
// came from; the thread is addressed as "<channel>:<thread_ts>".
func (h *assistantHandlers) slackTaskChannel() imTaskChannel {
	return imTaskChannel{Name: "Slack", OpenThread: h.slackOpenTaskThread, Format: FormatSlackTaskProgress}
}

func (h *assistantHandlers) slackOpenTaskThread(ctx context.Context, bot domain.NotificationBot, channelID, _ string, title string) string {
	if h == nil || h.repo == nil || h.notifications == nil || h.notifications.service == nil || h.notifications.service.Interactions == nil || strings.TrimSpace(channelID) == "" {
		return ""
	}
	adapter, err := h.notifications.service.Interactions.Channel(bot)
	if err != nil {
		return ""
	}
	starter, ok := adapter.(botinteraction.SlackTaskThreadStarter)
	if !ok {
		return ""
	}
	secret, err := h.repo.BotCredential(bot.ID)
	if err != nil || strings.TrimSpace(secret) == "" {
		return ""
	}
	thread, err := starter.StartTaskThread(ctx, botinteraction.Credential{Secret: secret}, channelID, "LoopForge `/task`: "+title+"\nProgress updates follow in this thread.")
	if err != nil {
		return ""
	}
	return thread
}

// FormatSlackTaskProgress builds the Slack /task reply (one Slack message).
func FormatSlackTaskProgress(steps []string, runURL, issueURL, errMsg string) string {
	return formatIMTaskProgress(steps, runURL, issueURL, errMsg, botinteraction.ChunkSlackMessage)
}
