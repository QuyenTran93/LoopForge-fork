package botinteraction

import (
	"agentflow/internal/domain"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
)

var _ CardUpdater = (*dingtalkChannel)(nil)

// UpdateCard rewrites the variables of a sent interactive card
// (PUT /v1.0/card/instances) with the resolved state: buttons hidden, the
// status line set. The instance is addressed by the outTrackId it was
// created with (delivery ID + send key). An expired token is dropped and
// fetched again once.
func (d *dingtalkChannel) UpdateCard(ctx context.Context, bot domain.NotificationBot, cred Credential, delivery domain.NotificationDelivery, card *PushCard, res domain.GateCardResolution) CardUpdateResult {
	if strings.TrimSpace(bot.CardTemplateID) == "" {
		// Without a card template the notification went out as text.
		return CardUpdateResult{Outcome: CardUpdateUnsupported, SafeDetail: "DingTalk text notifications cannot be edited; configure an interactive card template"}
	}
	if strings.TrimSpace(delivery.ID) == "" || strings.TrimSpace(delivery.SendKey) == "" {
		return CardUpdateResult{Outcome: CardUpdatePermanent, SafeDetail: "the card has no DingTalk card instance to edit"}
	}
	if card == nil {
		card = &PushCard{DeliveryID: delivery.ID}
	}
	if card.Status == "" {
		card.Resolve(res)
	}
	body, _ := json.Marshal(map[string]any{
		"outTrackId":        dingtalkDeliveryTrack(delivery.ID, delivery.SendKey),
		"cardData":          map[string]any{"cardParamMap": dingtalkResolvedParams(card)},
		"cardUpdateOptions": map[string]bool{"updateCardDataByKey": true},
	})
	out := CardUpdateResult{}
	for attempt := 0; attempt < 2; attempt++ {
		token, failed := d.accessToken(ctx, bot, cred)
		if failed != nil {
			if failed.Outcome == Rejected {
				return CardUpdateResult{Outcome: CardUpdatePermanent, SafeDetail: failed.SafeDetail}
			}
			return CardUpdateResult{Outcome: CardUpdateRetryable, SafeDetail: failed.SafeDetail}
		}
		var tokenInvalid bool
		out, tokenInvalid = d.putCardInstance(ctx, token, body)
		if !tokenInvalid {
			return out
		}
		forgetDingTalkToken(bot)
	}
	return out
}

// putCardInstance sends one update and reports whether the token was refused.
func (d *dingtalkChannel) putCardInstance(ctx context.Context, token string, body []byte) (CardUpdateResult, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, d.api+"/v1.0/card/instances", bytes.NewReader(body))
	if err != nil {
		return CardUpdateResult{Outcome: CardUpdatePermanent, SafeDetail: "could not build DingTalk request"}, false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", dingtalkUserAgent)
	req.Header.Set("x-acs-dingtalk-access-token", token)
	resp, err := d.http.Do(req)
	if err != nil {
		return CardUpdateResult{Outcome: CardUpdateRetryable, SafeDetail: "DingTalk card edit request failed; will retry"}, false
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, dingtalkMaxResponse))
	return classifyDingTalkCardUpdate(resp.StatusCode, data)
}

// classifyDingTalkCardUpdate maps the answer of a card update; the second
// value reports an invalid or expired access token.
func classifyDingTalkCardUpdate(status int, data []byte) (CardUpdateResult, bool) {
	var out struct {
		Success *bool  `json:"success"`
		Code    string `json:"code"`
	}
	_ = json.Unmarshal(data, &out)
	code := strings.ToLower(out.Code)
	switch {
	case status == http.StatusUnauthorized || (status >= 400 && status < 500 && (strings.Contains(code, "accesstoken") || strings.Contains(code, "invalidauthentication"))):
		return CardUpdateResult{Outcome: CardUpdateRetryable, SafeDetail: "DingTalk access token expired; will retry"}, true
	case status == http.StatusTooManyRequests || status >= 500:
		return CardUpdateResult{Outcome: CardUpdateRetryable, SafeDetail: "DingTalk card edit returned HTTP " + strconv.Itoa(status) + "; will retry"}, false
	case status != http.StatusOK:
		reason := out.Code
		if reason == "" {
			reason = "HTTP " + strconv.Itoa(status)
		}
		return CardUpdateResult{Outcome: CardUpdatePermanent, SafeDetail: "DingTalk refused the card edit (" + truncate(reason, 64) + ")"}, false
	case out.Success != nil && !*out.Success:
		return CardUpdateResult{Outcome: CardUpdatePermanent, SafeDetail: "DingTalk refused the card edit"}, false
	}
	return CardUpdateResult{Outcome: CardUpdated}, false
}
