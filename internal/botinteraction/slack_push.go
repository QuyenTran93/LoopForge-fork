package botinteraction

import (
	"agentflow/internal/domain"
	"context"
	"errors"
	"strings"
)

// Push sends a proactive Slack message (run notification, reminder, progress
// or action card) with chat.postMessage.
//
// msg.ChatID is the target:
//   - a channel or DM channel id (C…, G…, D…) posts top-level;
//   - "<channel>:<thread_ts>" posts into that thread (the /task progress
//     thread of a chat origin);
//   - a user id (U…, W…) of a bound member opens the bot DM with
//     conversations.open first.
//
// msg.Route.MessageID, when set, is a thread_ts that overrides the thread of
// ChatID (reminders and progress go under the first message of the run).
// A card is one Block Kit message with the plain text as fallback; plain
// text is split into Slack-sized chunks. PlatformMessageID is
// "<channel>:<ts>" of the first message, the one chat.update edits.
func (s *slackChannel) Push(ctx context.Context, bot domain.NotificationBot, cred Credential, msg OutboundMessage) SendResult {
	channel, thread := slackSplitRef(msg.ChatID)
	if channel == "" {
		return SendResult{Outcome: Rejected, Code: "target_missing", SafeDetail: "missing Slack channel or member"}
	}
	creds, err := ParseSlackCredential(cred.Secret)
	if err != nil {
		return SendResult{Outcome: Rejected, Code: "credential_missing", SafeDetail: "Slack tokens are not configured"}
	}
	if ts := strings.TrimSpace(msg.Route.MessageID); ts != "" {
		thread = ts
	}
	if slackUserID(channel) {
		dm, err := s.api.openConversation(ctx, creds.BotToken, channel)
		if res := slackSendResult(err); res.Outcome != Delivered {
			if res.Outcome == Unknown {
				// Opening a DM posts nothing: safe to retry.
				res.Outcome, res.Retryable = NotDelivered, true
			}
			return res
		}
		channel = dm
	}
	if msg.Card != nil {
		blocks := slackCardBlocks(msg.Card)
		text := "\u200b"
		if chunks := ChunkSlackMessage(slackCardText(msg.Card)); len(chunks) > 0 {
			text = chunks[0]
		}
		ts, err := s.api.postMessageBlocks(ctx, creds.BotToken, channel, thread, slackEscape(text), blocks)
		if res := slackSendResult(err); res.Outcome != Delivered {
			return res
		}
		return SendResult{Outcome: Delivered, PlatformMessageID: truncate(slackJoinRef(channel, ts), 191)}
	}
	chunks := ChunkSlackMessage(msg.Text)
	if len(chunks) == 0 {
		chunks = []string{"\u200b"}
	}
	out := SendResult{Outcome: Delivered}
	for i, chunk := range chunks {
		ts, err := s.api.postMessage(ctx, creds.BotToken, channel, thread, slackEscape(chunk))
		if res := slackSendResult(err); res.Outcome != Delivered {
			return slackPartialResult(i, res)
		}
		if i == 0 {
			out.PlatformMessageID = truncate(slackJoinRef(channel, ts), 191)
		}
	}
	return out
}

// slackUserID reports whether id is a Slack user (U…) or Enterprise user
// (W…) id rather than a conversation id.
func slackUserID(id string) bool {
	return strings.HasPrefix(id, "U") || strings.HasPrefix(id, "W")
}

// slackConversationID reports whether id looks like a Slack conversation id
// a notification Target may name directly: a public (C…) or private (G…)
// channel. DMs are reached through a bound member instead.
func slackConversationID(id string) bool {
	id = strings.TrimSpace(id)
	if len(id) < 9 || len(id) > 32 || !(strings.HasPrefix(id, "C") || strings.HasPrefix(id, "G")) {
		return false
	}
	for _, r := range id {
		if (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// SlackChannelTarget reports whether id is a Slack channel id usable as a
// notification Target (entered by the administrator).
func SlackChannelTarget(id string) bool { return slackConversationID(id) }

// SlackTaskThreadStarter opens the progress thread of a Slack /task.
type SlackTaskThreadStarter interface {
	StartTaskThread(ctx context.Context, cred Credential, channelID, text string) (string, error)
}

// StartTaskThread posts the starter message of a /task progress thread in
// channelID and returns the thread target "<channel>:<ts>" that origin
// notifications are pushed to.
func (s *slackChannel) StartTaskThread(ctx context.Context, cred Credential, channelID, text string) (string, error) {
	channelID = strings.TrimSpace(channelID)
	if channelID == "" {
		return "", errors.New("missing Slack channel")
	}
	creds, err := ParseSlackCredential(cred.Secret)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	ts, err := s.api.postMessage(ctx, creds.BotToken, channelID, "", slackEscape(text))
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(ts) == "" {
		return "", errors.New("Slack starter message has no ts")
	}
	return slackJoinRef(channelID, ts), nil
}
