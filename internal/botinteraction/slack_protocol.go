package botinteraction

import (
	"agentflow/internal/domain"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
)

// Slack Socket Mode protocol: envelopes, event and slash-command parsing,
// credential format and text limits.
const (
	SlackEnvelopeHello         = "hello"
	SlackEnvelopeDisconnect    = "disconnect"
	SlackEnvelopeEventsAPI     = "events_api"
	SlackEnvelopeSlashCommands = "slash_commands"
	SlackEnvelopeInteractive   = "interactive"

	// SlackMaxTextLength is the chunk size for one Slack message. Slack
	// accepts more but truncates above 40k and recommends at most 4000.
	SlackMaxTextLength = 4000

	slackAppTokenPrefix = "xapp-"
	slackBotTokenPrefix = "xoxb-"
	// response_url accepts five posts within 30 minutes.
	slackResponseURLTTL  = 30 * time.Minute
	slackResponseURLUses = 5
)

// SlackCredential is the secret of a Slack bot: an app-level token for
// Socket Mode and a bot token for the Web API. Stored as one JSON secret.
type SlackCredential struct {
	AppToken string `json:"appToken"`
	BotToken string `json:"botToken"`
}

// ErrSlackCredentialFormat is returned for a secret that is not
// {"appToken":"xapp-…","botToken":"xoxb-…"}. It never echoes the secret.
var ErrSlackCredentialFormat = errors.New("Slack credential must be JSON with an App-level token (starts with xapp) and a Bot token (starts with xoxb)")

// ParseSlackCredential decodes and validates a Slack secret.
func ParseSlackCredential(secret string) (SlackCredential, error) {
	var c SlackCredential
	if json.Unmarshal([]byte(strings.TrimSpace(secret)), &c) != nil {
		return SlackCredential{}, ErrSlackCredentialFormat
	}
	c.AppToken, c.BotToken = strings.TrimSpace(c.AppToken), strings.TrimSpace(c.BotToken)
	if !slackTokenValid(c.AppToken, slackAppTokenPrefix) || !slackTokenValid(c.BotToken, slackBotTokenPrefix) {
		return SlackCredential{}, ErrSlackCredentialFormat
	}
	return c, nil
}

func slackTokenValid(token, prefix string) bool {
	if !strings.HasPrefix(token, prefix) || len(token) <= len(prefix)+8 || len(token) > 255 {
		return false
	}
	return !strings.ContainsAny(token, " \t\r\n\"\\")
}

// Encode returns the canonical stored form of the credential.
func (c SlackCredential) Encode() string {
	raw, _ := json.Marshal(c)
	return string(raw)
}

// SlackSecretHint is the masked API hint of a Slack secret; it never
// contains a token or a token prefix.
func SlackSecretHint(c SlackCredential) string {
	return "App " + MaskIMSecret(c.AppToken) + " · Bot " + MaskIMSecret(c.BotToken)
}

// RedactSlackSecrets masks both tokens in s.
func RedactSlackSecrets(s string, c SlackCredential) string {
	return RedactIMSecrets(s, c.AppToken, c.BotToken)
}

// ChunkSlackMessage splits s into Slack-sized chunks.
func ChunkSlackMessage(s string) []string {
	return ChunkIMText(s, imTextLimit(SlackMaxTextLength))
}

// slackEscape escapes the three control characters of Slack mrkdwn text.
func slackEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

func slackUnescape(s string) string {
	return strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&").Replace(s)
}

// SlackEnvelope is one Socket Mode frame.
type SlackEnvelope struct {
	Type                   string          `json:"type"`
	EnvelopeID             string          `json:"envelope_id"`
	Payload                json.RawMessage `json:"payload"`
	AcceptsResponsePayload bool            `json:"accepts_response_payload"`
	RetryAttempt           int             `json:"retry_attempt"`
	// disconnect
	Reason string `json:"reason"`
	// hello
	ConnectionInfo *struct {
		AppID string `json:"app_id"`
	} `json:"connection_info"`
}

// SlackEventCallback is the events_api payload subset used by the adapter.
type SlackEventCallback struct {
	TeamID   string     `json:"team_id"`
	APIAppID string     `json:"api_app_id"`
	EventID  string     `json:"event_id"`
	Event    SlackEvent `json:"event"`
}

// SlackEvent is a message or app_mention event.
type SlackEvent struct {
	Type        string `json:"type"`
	Subtype     string `json:"subtype"`
	User        string `json:"user"`
	BotID       string `json:"bot_id"`
	Text        string `json:"text"`
	TS          string `json:"ts"`
	ThreadTS    string `json:"thread_ts"`
	Channel     string `json:"channel"`
	ChannelType string `json:"channel_type"`
	Team        string `json:"team"`
}

// SlackSlashCommand is the slash_commands payload.
type SlackSlashCommand struct {
	TeamID      string `json:"team_id"`
	APIAppID    string `json:"api_app_id"`
	ChannelID   string `json:"channel_id"`
	UserID      string `json:"user_id"`
	UserName    string `json:"user_name"`
	Command     string `json:"command"`
	Text        string `json:"text"`
	ResponseURL string `json:"response_url"`
	TriggerID   string `json:"trigger_id"`
}

var slackMentionRE = regexp.MustCompile(`<@([A-Z0-9]+)(?:\|[^>]*)?>`)

// stripSlackMention removes mentions of the bot user; when the bot user is
// unknown, a leading mention is removed.
func stripSlackMention(text, botUserID string) string {
	if botUserID != "" {
		text = slackMentionRE.ReplaceAllStringFunc(text, func(m string) string {
			if sub := slackMentionRE.FindStringSubmatch(m); len(sub) > 1 && sub[1] == botUserID {
				return ""
			}
			return m
		})
	} else if loc := slackMentionRE.FindStringIndex(strings.TrimSpace(text)); loc != nil && loc[0] == 0 {
		text = strings.TrimSpace(text)[loc[1]:]
	}
	return strings.TrimSpace(text)
}

// slackDirectCommand maps the plain-text DM commands to identity commands:
// "link", "link CODE" and "unbind".
func slackDirectCommand(text string) string {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return text
	}
	switch strings.ToLower(fields[0]) {
	case "link", "/link":
		if len(fields) == 2 {
			return "/link " + fields[1]
		}
		if len(fields) == 1 {
			return "/link"
		}
	case "unbind", "/unbind":
		if len(fields) == 1 {
			return "/unbind"
		}
	}
	return text
}

// slackChatType: DM channel ids start with D; everything else is a group.
func slackChatType(channelID, channelType string) string {
	if channelType == "im" || (channelType == "" && strings.HasPrefix(channelID, "D")) {
		return "single"
	}
	return "group"
}

// slackEventInbound maps an events_api payload to an InboundEvent. ok is
// false for events the bot must not answer (its own messages, edits, other
// event types, empty text).
func slackEventInbound(bot domain.NotificationBot, botUserID, envelopeID string, cb SlackEventCallback) (InboundEvent, bool) {
	ev := cb.Event
	if ev.Subtype != "" || ev.BotID != "" || ev.User == "" || ev.Channel == "" || ev.TS == "" {
		return InboundEvent{}, false
	}
	if botUserID != "" && ev.User == botUserID {
		return InboundEvent{}, false
	}
	chatType := slackChatType(ev.Channel, ev.ChannelType)
	text := slackUnescape(ev.Text)
	switch {
	case ev.Type == "app_mention":
		if chatType == "single" {
			// A mention in a DM also arrives as message.im; handle that one.
			return InboundEvent{}, false
		}
		text = stripSlackMention(text, botUserID)
	case ev.Type == "message" && chatType == "single":
		text = slackDirectCommand(stripSlackMention(text, botUserID))
	default:
		return InboundEvent{}, false
	}
	eventID := cb.EventID
	if eventID == "" {
		eventID = envelopeID
	}
	team := cb.TeamID
	if team == "" {
		team = ev.Team
	}
	// Answer in the thread of the original message in channels; DMs stay
	// flat unless the user wrote inside a thread.
	thread := ev.ThreadTS
	if thread == "" && chatType == "group" {
		thread = ev.TS
	}
	return InboundEvent{
		Channel:   ChannelSlack,
		AppID:     slackAppID(cb.APIAppID, bot),
		TenantKey: team,
		EventID:   eventID,
		// One id for the message, whichever event reported it.
		MessageID: "msg:" + ev.Channel + ":" + ev.TS,
		SenderID:  ev.User,
		ChatID:    ev.Channel,
		ChatType:  chatType,
		MsgType:   "text",
		Text:      text,
		Mentioned: true,
		Route:     ReplyRoute{RequestID: ev.TS, MessageID: thread},
	}, true
}

// slackCommandInbound maps /ask and /link to an InboundEvent; ok is false
// for unknown commands and an empty /ask.
func slackCommandInbound(bot domain.NotificationBot, envelopeID string, cmd SlackSlashCommand) (InboundEvent, bool) {
	if cmd.UserID == "" || cmd.ChannelID == "" || cmd.ResponseURL == "" {
		return InboundEvent{}, false
	}
	arg := strings.TrimSpace(slackUnescape(cmd.Text))
	text := ""
	switch strings.ToLower(strings.TrimSpace(cmd.Command)) {
	case "/ask":
		if arg == "" {
			return InboundEvent{}, false
		}
		text = arg
	case "/link":
		text = "/link"
		if code := strings.Fields(arg); len(code) == 1 {
			text = "/link " + code[0]
		} else if len(code) > 1 {
			return InboundEvent{}, false
		}
	default:
		return InboundEvent{}, false
	}
	id := cmd.TriggerID
	if id == "" {
		id = envelopeID
	}
	if id == "" {
		return InboundEvent{}, false
	}
	name := []rune(strings.TrimSpace(cmd.UserName))
	if len(name) > domain.BotSenderNameMaxRunes {
		name = name[:domain.BotSenderNameMaxRunes]
	}
	return InboundEvent{
		Channel:    ChannelSlack,
		AppID:      slackAppID(cmd.APIAppID, bot),
		TenantKey:  cmd.TeamID,
		EventID:    envelopeID,
		MessageID:  "cmd:" + id,
		SenderID:   cmd.UserID,
		SenderName: string(name),
		ChatID:     cmd.ChannelID,
		ChatType:   slackChatType(cmd.ChannelID, ""),
		MsgType:    "text",
		Text:       text,
		Mentioned:  true,
		// Slash-command answers go through response_url, which is
		// ephemeral: a bind link is never shown to the channel.
		Route: ReplyRoute{RequestID: id, Webhook: cmd.ResponseURL, ExpiresAt: time.Now().UTC().Add(slackResponseURLTTL), Ephemeral: true},
	}, true
}

func slackAppID(eventAppID string, bot domain.NotificationBot) string {
	if id := strings.TrimSpace(eventAppID); id != "" {
		return id
	}
	return bot.BotID
}
