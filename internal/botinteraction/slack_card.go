package botinteraction

import (
	"agentflow/internal/domain"
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
)

// Slack action cards (docs/plans/2026-12-21-slack-bot-gate-card-sync.md, D4).
// A waiting or failed node card is a Block Kit message: header, body,
// details link and one actions block. Every button carries
// lf1:<action>:<deliveryID> in both action_id and value, the same encoding
// as Discord custom_ids, so a click maps back to the delivery. Retry (and an
// answer to a node question) opens a modal for the note; submitting it
// comes back as view_submission with the same encoding in callback_id.

const (
	// SlackModalNoteBlock and SlackModalNoteAction identify the note input
	// of the retry/answer modal.
	SlackModalNoteBlock  = "lf_note"
	SlackModalNoteAction = "note"

	slackHeaderMax      = 150
	slackSectionMax     = 3000
	slackButtonLabelMax = 75
	slackContextMax     = 3000
	slackNoteMax        = 1000
)

// EncodeSlackCardActionID is the action_id/value of a card button and the
// callback_id of its modal (lf1:<action>:<deliveryID>).
func EncodeSlackCardActionID(action, deliveryID string) string {
	return EncodeDiscordCardCustomID(action, deliveryID)
}

// ParseSlackCardActionID reads lf1:<action>:<deliveryID>.
func ParseSlackCardActionID(id string) (action, deliveryID string, ok bool) {
	return ParseDiscordCardCustomID(id)
}

// slackModalAction reports whether a button opens the note modal instead of
// acting at once.
func slackModalAction(action string) bool {
	return action == "retry" || action == "answer"
}

// slackPlain is a plain_text object capped to n runes.
func slackPlain(text string, n int) map[string]any {
	text = strings.TrimSpace(text)
	if text == "" {
		text = "\u200b"
	}
	return map[string]any{"type": "plain_text", "text": truncateRunes(text, n), "emoji": true}
}

func slackMrkdwn(text string, n int) map[string]any {
	return map[string]any{"type": "mrkdwn", "text": truncateRunes(text, n)}
}

// slackCardText is the plain-text fallback of a card: notifications, screen
// readers and clients without Block Kit show it.
func slackCardText(card *PushCard) string {
	return discordApprovalContent(card)
}

// slackCardBlocks builds the Block Kit blocks of a push card. A card with
// Status set (handled or resolved) has no actions block; the status is shown
// as a context line instead.
func slackCardBlocks(card *PushCard) []map[string]any {
	if card == nil {
		return nil
	}
	blocks := []map[string]any{}
	head := strings.TrimSpace(card.Tag)
	if card.Status != "" {
		head = "Handled"
	}
	if card.Title != "" {
		if head != "" {
			head += ": " + card.Title
		} else {
			head = card.Title
		}
	}
	if head != "" {
		blocks = append(blocks, map[string]any{"type": "header", "text": slackPlain(head, slackHeaderMax)})
	}
	lines := []string{}
	if card.Body != "" {
		lines = append(lines, slackEscape(card.Body))
	}
	if card.Reason != "" {
		lines = append(lines, "*Reason:* "+slackEscape(card.Reason))
	}
	if card.Required != "" {
		lines = append(lines, "*"+slackEscape(card.requiredLabel())+":* "+slackEscape(card.Required))
	}
	for _, row := range card.Rows {
		lines = append(lines, "*"+slackEscape(row[0])+":* "+slackEscape(row[1]))
	}
	if card.Hint != "" {
		lines = append(lines, "_"+slackEscape(card.Hint)+"_")
	}
	if link := slackLink(card.DetailsURL, "View details"); link != "" {
		lines = append(lines, link)
	}
	if len(lines) > 0 {
		blocks = append(blocks, map[string]any{"type": "section", "text": slackMrkdwn(strings.Join(lines, "\n"), slackSectionMax)})
	}
	if card.Status != "" {
		blocks = append(blocks, map[string]any{"type": "context", "elements": []map[string]any{slackMrkdwn(slackEscape(card.Status), slackContextMax)}})
		return blocks
	}
	if buttons := slackCardButtons(card); len(buttons) > 0 {
		blocks = append(blocks, map[string]any{"type": "actions", "block_id": "lf_actions", "elements": buttons})
	}
	return blocks
}

func slackCardButtons(card *PushCard) []map[string]any {
	buttons := []map[string]any{}
	for _, a := range card.Actions {
		if !pushCardKey(a.Key) || card.DeliveryID == "" {
			continue
		}
		label := strings.TrimSpace(a.Text)
		if label == "" {
			label = pushCardActionLabel(a.Key)
		}
		id := EncodeSlackCardActionID(a.Key, card.DeliveryID)
		button := map[string]any{"type": "button", "text": slackPlain(label, slackButtonLabelMax), "action_id": id, "value": id}
		switch {
		case a.Key == "approve":
			button["style"] = "primary"
		case a.Key == "cancel" || a.Key == "decline":
			button["style"] = "danger"
		}
		buttons = append(buttons, button)
		if len(buttons) == 25 {
			// Slack's limit per actions block.
			break
		}
	}
	return buttons
}

// slackLink is a mrkdwn link to an http(s) URL, or empty for anything that
// could break out of the <url|label> syntax.
func slackLink(raw, label string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, "<>| \n") || !(strings.HasPrefix(raw, "https://") || strings.HasPrefix(raw, "http://")) {
		return ""
	}
	return "<" + raw + "|" + label + ">"
}

// slackNoteModal is the views.open payload asking for the note of a retry
// (optional) or the answer to a node question (required).
func slackNoteModal(action, deliveryID string) map[string]any {
	title, label, placeholder, optional := "Retry with note", "Note", "Why retry? (optional)", true
	if action == "answer" {
		title, label, placeholder, optional = "Answer", "Answer", "Your answer to the node question", false
	}
	return map[string]any{
		"type":        "modal",
		"callback_id": EncodeSlackCardActionID(action, deliveryID),
		"title":       slackPlain(title, 24),
		"submit":      slackPlain("Submit", 24),
		"close":       slackPlain("Cancel", 24),
		"blocks": []map[string]any{{
			"type":     "input",
			"block_id": SlackModalNoteBlock,
			"optional": optional,
			"label":    slackPlain(label, 2000),
			"element": map[string]any{
				"type":        "plain_text_input",
				"action_id":   SlackModalNoteAction,
				"multiline":   true,
				"max_length":  slackNoteMax,
				"placeholder": slackPlain(placeholder, 150),
			},
		}},
	}
}

// slackSplitRef splits "<channel>:<ts>" (a stored PlatformMessageID or a
// thread target). A bare channel returns an empty ts.
func slackSplitRef(ref string) (channel, ts string) {
	channel, ts, _ = strings.Cut(strings.TrimSpace(ref), ":")
	return strings.TrimSpace(channel), strings.TrimSpace(ts)
}

// slackJoinRef is the stored form of a Slack message: "<channel>:<ts>".
func slackJoinRef(channel, ts string) string {
	if ts == "" {
		return channel
	}
	return channel + ":" + ts
}

// UpdateCard edits a sent Slack card to its resolved state with chat.update:
// the blocks without actions plus a context line naming the outcome and the
// actor. Rate limits, 5xx and transport failures are retryable (the sync
// worker backs off; Retry-After is reported in the detail); a deleted or
// uneditable message, a missing channel or a bad token are permanent.
func (s *slackChannel) UpdateCard(ctx context.Context, bot domain.NotificationBot, cred Credential, delivery domain.NotificationDelivery, card *PushCard, res domain.GateCardResolution) CardUpdateResult {
	channel, ts := slackSplitRef(delivery.PlatformMessageID)
	if channel == "" || ts == "" {
		return CardUpdateResult{Outcome: CardUpdatePermanent, SafeDetail: "the card has no Slack message to edit"}
	}
	creds, err := ParseSlackCredential(cred.Secret)
	if err != nil {
		return CardUpdateResult{Outcome: CardUpdatePermanent, SafeDetail: "Slack Bot token is not configured"}
	}
	if card == nil {
		card = &PushCard{DeliveryID: delivery.ID}
		card.Resolve(res)
	}
	if card.Status == "" {
		card.Resolve(res)
	}
	text := "\u200b"
	if chunks := ChunkSlackMessage(slackCardText(card)); len(chunks) > 0 {
		text = slackEscape(chunks[0])
	}
	return slackCardUpdateResult(s.api.updateMessage(ctx, creds.BotToken, channel, ts, text, slackCardBlocks(card)))
}

func slackCardUpdateResult(err error) CardUpdateResult {
	if err == nil {
		return CardUpdateResult{Outcome: CardUpdated}
	}
	var transport *slackTransportError
	if errors.As(err, &transport) {
		return CardUpdateResult{Outcome: CardUpdateRetryable, SafeDetail: "Slack edit request failed; will retry"}
	}
	var apiErr *slackAPIError
	if !errors.As(err, &apiErr) {
		return CardUpdateResult{Outcome: CardUpdateRetryable, SafeDetail: "Slack edit request failed; will retry"}
	}
	code := apiErr.Code
	if code == "" {
		code = "HTTP " + strconv.Itoa(apiErr.Status)
	}
	switch {
	case apiErr.Code == "ratelimited" || apiErr.Status == http.StatusTooManyRequests:
		detail := "Slack rate limited the card edit; will retry"
		if apiErr.RetryAfter > 0 {
			detail += " (Retry-After " + strconv.Itoa(int(apiErr.RetryAfter.Seconds())) + "s)"
		}
		return CardUpdateResult{Outcome: CardUpdateRetryable, SafeDetail: detail}
	case apiErr.Status >= 500 || apiErr.Code == "internal_error" || apiErr.Code == "fatal_error" || apiErr.Code == "service_unavailable" || apiErr.Code == "request_timeout":
		return CardUpdateResult{Outcome: CardUpdateRetryable, SafeDetail: "Slack returned " + code + "; will retry"}
	}
	return CardUpdateResult{Outcome: CardUpdatePermanent, SafeDetail: "Slack refused the card edit (" + code + ")"}
}
