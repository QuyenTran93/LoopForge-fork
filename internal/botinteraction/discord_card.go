package botinteraction

import (
	"agentflow/internal/domain"
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// discordCardComponents builds Discord message components for a push card.
// Waiting cards get action-row buttons; a Done card (Status set) clears them.
func discordCardComponents(card *PushCard) []map[string]any {
	if card == nil || card.Status != "" || len(card.Actions) == 0 {
		return nil
	}
	buttons := make([]map[string]any, 0, len(card.Actions))
	for _, a := range card.Actions {
		label := discordCardButtonLabel(a)
		if label == "" {
			continue
		}
		buttons = append(buttons, map[string]any{
			"type":      2,
			"style":     discordCardButtonStyle(a),
			"label":     truncateRunes(label, 80),
			"custom_id": EncodeDiscordCardCustomID(a.Key, card.DeliveryID),
		})
	}
	if len(buttons) == 0 {
		return nil
	}
	rows := make([]map[string]any, 0, (len(buttons)+4)/5)
	for i := 0; i < len(buttons); i += 5 {
		end := i + 5
		if end > len(buttons) {
			end = len(buttons)
		}
		rows = append(rows, map[string]any{"type": 1, "components": buttons[i:end]})
	}
	return rows
}

func discordCardButtonLabel(a PushCardAction) string {
	switch a.Key {
	case "approve":
		return "✅ Tiếp tục"
	case "retry":
		return "🔁 Thử lại kèm ghi chú"
	case "cancel":
		return "❌ Hủy chạy"
	}
	if strings.TrimSpace(a.Text) != "" {
		return a.Text
	}
	return pushCardActionLabel(a.Key)
}

func discordCardButtonStyle(a PushCardAction) int {
	switch {
	case a.Key == "approve":
		return 3 // success
	case a.Key == "retry":
		return 1 // primary
	case a.Key == "cancel" || a.Danger:
		return 4 // danger
	default:
		return 2 // secondary
	}
}

// discordApprovalContent is the plain-text body of a Discord approval message.
func discordApprovalContent(card *PushCard) string {
	if card == nil {
		return ""
	}
	lines := []string{}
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
		lines = append(lines, head)
	}
	if card.Status != "" {
		lines = append(lines, card.Status)
	}
	if card.Body != "" {
		lines = append(lines, card.Body)
	}
	if card.Reason != "" {
		lines = append(lines, "Reason: "+card.Reason)
	}
	if card.Required != "" {
		lines = append(lines, card.requiredLabel()+": "+card.Required)
	}
	for _, row := range card.Rows {
		lines = append(lines, row[0]+": "+row[1])
	}
	if card.Hint != "" {
		lines = append(lines, card.Hint)
	}
	if card.DetailsURL != "" {
		lines = append(lines, "View details:", card.DetailsURL)
	}
	return strings.Join(lines, "\n")
}

// UpdateCard edits a sent Discord action card (the first chunk, which carries
// the components) to its resolved state: the status line is part of the
// content and the buttons are removed. 5xx, 429 and transport errors are
// retryable; any other 4xx (Unknown Message, missing access) is permanent.
func (d *discordChannel) UpdateCard(ctx context.Context, bot domain.NotificationBot, cred Credential, delivery domain.NotificationDelivery, card *PushCard, res domain.GateCardResolution) CardUpdateResult {
	channelID := strings.TrimSpace(delivery.TargetID)
	messageID := strings.TrimSpace(delivery.PlatformMessageID)
	token := strings.TrimSpace(cred.Secret)
	if channelID == "" || messageID == "" {
		return CardUpdateResult{Outcome: CardUpdatePermanent, SafeDetail: "the card has no Discord message to edit"}
	}
	if token == "" {
		return CardUpdateResult{Outcome: CardUpdatePermanent, SafeDetail: "Discord Bot Token is not configured"}
	}
	if card == nil {
		card = &PushCard{}
		card.Resolve(res)
	}
	content := "\u200b"
	if chunks := ChunkDiscordMessage(discordApprovalContent(card), discordTextLimit()); len(chunks) > 0 {
		content = chunks[0]
	}
	target := d.apiBase() + "/channels/" + url.PathEscape(channelID) + "/messages/" + url.PathEscape(messageID)
	status, data, err := d.doJSON(ctx, http.MethodPatch, target, token, map[string]any{"content": content, "components": []map[string]any{}})
	if err != nil {
		return CardUpdateResult{Outcome: CardUpdateRetryable, SafeDetail: "Discord edit request failed; will retry"}
	}
	switch {
	case status >= 200 && status < 300:
		return CardUpdateResult{Outcome: CardUpdated}
	case status == http.StatusTooManyRequests || status >= 500:
		return CardUpdateResult{Outcome: CardUpdateRetryable, SafeDetail: "Discord edit returned " + strconv.Itoa(status) + "; will retry"}
	}
	return CardUpdateResult{Outcome: CardUpdatePermanent, SafeDetail: "Discord refused the card edit (" + redactDiscordHTTPDetail(status, data, token) + ")"}
}

// DiscordRetryModal is the type-9 modal payload for a retry-with-note flow.
func DiscordRetryModal(deliveryID string) map[string]any {
	return map[string]any{
		"custom_id": EncodeDiscordCardCustomID("retry", deliveryID),
		"title":     "Thử lại kèm ghi chú",
		"components": []map[string]any{
			{
				"type": 1,
				"components": []map[string]any{
					{
						"type":        4,
						"custom_id":   DiscordModalNoteField,
						"label":       "Ghi chú",
						"style":       2,
						"required":    false,
						"max_length":  1000,
						"placeholder": "Lý do thử lại (tuỳ chọn)",
					},
				},
			},
		},
	}
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
