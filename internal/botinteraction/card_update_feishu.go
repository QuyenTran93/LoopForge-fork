package botinteraction

import (
	"agentflow/internal/domain"
	"context"
	"net/http"
	"strconv"
	"strings"

	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

var _ CardUpdater = (*feishuChannel)(nil)

// feishuCardUpdateRetryable lists Feishu codes of a card edit that mean
// "not applied, try again": rate limits and token problems (the SDK fetches a
// new tenant token on the next attempt).
var feishuCardUpdateRetryable = map[int]bool{
	230020: true, // message operation frequency limit
}

// UpdateCard edits a sent action card in place
// (PATCH /open-apis/im/v1/messages/{message_id}) with its resolved state:
// no action element, the status line in a note. Feishu only accepts the edit
// for shared cards (config.update_multi, set since card sync existed) within
// its update window; any non-transient refusal is permanent.
func (f *feishuChannel) UpdateCard(ctx context.Context, bot domain.NotificationBot, cred Credential, delivery domain.NotificationDelivery, card *PushCard, res domain.GateCardResolution) CardUpdateResult {
	messageID := strings.TrimSpace(delivery.PlatformMessageID)
	if messageID == "" {
		return CardUpdateResult{Outcome: CardUpdatePermanent, SafeDetail: "the card has no Feishu message to edit"}
	}
	if card == nil {
		card = &PushCard{DeliveryID: delivery.ID}
	}
	if card.Status == "" {
		card.Resolve(res)
	}
	if card.DeliveryID == "" {
		card.DeliveryID = delivery.ID
	}
	content := string(feishuCardJSON(card))
	req := larkim.NewPatchMessageReqBuilder().MessageId(messageID).
		Body(larkim.NewPatchMessageReqBodyBuilder().Content(content).Build()).Build()
	resp, err := f.client(bot, cred).Im.V1.Message.Patch(ctx, req)
	if err != nil || resp == nil {
		return CardUpdateResult{Outcome: CardUpdateRetryable, SafeDetail: "Feishu card edit request failed; will retry"}
	}
	status := 0
	if resp.ApiResp != nil {
		status = resp.StatusCode
	}
	return classifyFeishuCardUpdate(status, resp.Code)
}

// classifyFeishuCardUpdate maps the answer of a card edit.
func classifyFeishuCardUpdate(status, code int) CardUpdateResult {
	if code == 0 && (status == 0 || status < 300) {
		return CardUpdateResult{Outcome: CardUpdated}
	}
	if status == http.StatusTooManyRequests || status >= 500 || feishuRetryable[code] || feishuCardUpdateRetryable[code] {
		detail := "Feishu card edit failed (code " + strconv.Itoa(code) + "); will retry"
		if code == 0 {
			detail = "Feishu card edit returned HTTP " + strconv.Itoa(status) + "; will retry"
		}
		return CardUpdateResult{Outcome: CardUpdateRetryable, SafeDetail: detail}
	}
	detail := "Feishu refused the card edit (code " + strconv.Itoa(code) + ")"
	if code == 0 {
		detail = "Feishu refused the card edit (HTTP " + strconv.Itoa(status) + ")"
	}
	return CardUpdateResult{Outcome: CardUpdatePermanent, SafeDetail: detail + ": cards sent before card sync, or past Feishu's update window, cannot be edited"}
}
