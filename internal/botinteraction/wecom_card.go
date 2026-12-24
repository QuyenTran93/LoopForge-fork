package botinteraction

import (
	"agentflow/internal/domain"
	"agentflow/internal/locale"
	"agentflow/internal/repo"
	"context"
	"log"
	"strings"
	"time"
)

// WeCom versions of the write-confirmation and clarification cards. WeCom
// template cards cannot mix drop-downs with several buttons: a card with
// drop-downs is a multiple_interaction card (at most three drop-downs of
// at most ten options, one submit button), so the repository, the LOOP and
// what to do ("Confirm / Confirm and start LOOP / Cancel") are three drop-downs sent
// together; other cards are button_interaction cards. Clicks arrive as
// template_card_event callbacks on the long connection: the task ID starts
// with the draft or clarification session (and, for clarification cards,
// the button reference), the selections come in selected_items.

const (
	// DraftActionSubmit is the submit key of a WeCom confirmation card
	// with drop-downs; the operation comes from the draftOpKey selection.
	DraftActionSubmit = "draft_submit"
	draftOpKey        = "draft_op"
	// wecomSelectLimit is the option limit of a WeCom drop-down.
	wecomSelectLimit = 10
)

// wecomCardTaskID builds a unique task ID that routes the click back:
// "<draft>_<nonce>" or "<session>_<ref>_<nonce>".
func wecomCardTaskID(c *PushCard) string {
	nonce := randomID()[:12]
	if c.ClarifyID != "" {
		ref := ""
		if len(c.Actions) > 0 {
			ref = c.Actions[0].Ref
		}
		return c.ClarifyID + "_" + ref + "_" + nonce
	}
	return c.DraftID + "_" + nonce
}

// wecomSelectOptions keeps a drop-down within the WeCom option limit: the
// first option (the project default) and the selected one always stay.
func wecomSelectOptions(sel *PushCardSelect) ([]map[string]string, bool) {
	out := []map[string]string{}
	seen := map[string]bool{}
	add := func(o PushCardOption) {
		if seen[o.Value] || len(out) == wecomSelectLimit {
			return
		}
		seen[o.Value] = true
		out = append(out, map[string]string{"id": o.Value, "text": cardText(o.Text, 30)})
	}
	if len(sel.Options) > 0 {
		add(sel.Options[0])
	}
	for _, o := range sel.Options {
		if o.Value == sel.Initial {
			add(o)
		}
	}
	for _, o := range sel.Options {
		add(o)
	}
	return out, len(sel.Options) > len(out)
}

// wecomCard renders a confirmation or clarification card as a WeCom
// template card with the given task ID.
func wecomCard(c *PushCard, taskID string) map[string]any {
	title := cardText(c.headerTitle(), 26)
	choices := c.Selects
	if len(choices) == 0 {
		choices = c.lockedSelects
	}
	if len(choices) > 0 && c.DraftID != "" {
		selects := []map[string]any{}
		truncated := false
		for _, sel := range choices {
			options, cut := wecomSelectOptions(sel)
			truncated = truncated || cut
			item := map[string]any{"question_key": sel.Key, "title": sel.Label, "option_list": options}
			if sel.Initial != "" {
				item["selected_id"] = sel.Initial
			}
			selects = append(selects, item)
		}
		if len(c.Actions) > 0 {
			// What to do on submit, as the last drop-down.
			op := map[string]any{"question_key": draftOpKey, "title": "After submit", "selected_id": c.Actions[0].Key}
			options := []map[string]string{}
			for _, a := range c.Actions {
				text := a.Text
				if a.Key == DraftActionCancel {
					text = "Cancel; do not run"
				}
				options = append(options, map[string]string{"id": a.Key, "text": text})
			}
			op["option_list"] = options
			selects = append(selects, op)
		}
		desc := "Choose options, then tap Submit"
		if truncated {
			desc = "If options are incomplete, use the link above to confirm on the platform"
		}
		card := map[string]any{"card_type": "multiple_interaction", "task_id": taskID, "main_title": map[string]string{"title": title, "desc": desc}, "submit_button": map[string]string{"text": "Submit", "key": DraftActionSubmit}}
		if c.Status != "" {
			// Handled: the drop-downs are locked and the button greyed.
			card["main_title"] = map[string]string{"title": title, "desc": cardText(c.Status, 44)}
			card["replace_text"] = cardText(c.Status, 20)
			for _, s := range selects {
				s["disable"] = true
			}
		}
		card["select_list"] = selects
		return card
	}
	body := strings.TrimSpace(c.Body)
	if c.Reason != "" {
		body = strings.TrimSpace(body + "\nReason: " + c.Reason)
	}
	if c.Required != "" {
		body = strings.TrimSpace(body + "\n" + c.Required)
	}
	card := map[string]any{"card_type": "button_interaction", "task_id": taskID, "main_title": map[string]string{"title": title, "desc": cardText(c.Tag, 26)}}
	if body != "" {
		card["sub_title_text"] = cardText(body, 112)
	}
	rows := []map[string]string{}
	for _, row := range c.Rows {
		if len(rows) == 6 {
			break
		}
		rows = append(rows, map[string]string{"keyname": cardText(row[0], 5), "value": cardText(row[1], 26)})
	}
	if len(rows) > 0 {
		card["horizontal_content_list"] = rows
	}
	buttons := []map[string]any{}
	for _, a := range c.Actions {
		style := 1
		if a.Danger {
			style = 4
		}
		buttons = append(buttons, map[string]any{"text": cardText(a.Text, 10), "key": a.Key, "style": style})
	}
	if c.Status != "" {
		card["sub_title_text"] = cardText(c.Status, 112)
		buttons = []map[string]any{{"text": cardText(c.Status, 10), "key": "handled", "style": 3}}
	}
	if len(buttons) > 6 {
		buttons = buttons[:6]
	}
	card["button_list"] = buttons
	if c.DetailsURL != "" {
		label := c.DetailsLabel
		if label == "" {
			label = "View details"
		}
		card["jump_list"] = []map[string]any{{"type": 1, "title": label, "url": c.DetailsURL}}
	}
	return card
}

// sendWeComCard sends a card after its message went out; best effort (the
// message itself names the platform confirmation link or the commands).
func sendWeComCard(ctx context.Context, conn Conn, chatID string, card *PushCard) {
	cards, ok := conn.(cardConn)
	if !ok || card == nil {
		return
	}
	if res := cards.sendCard(ctx, chatID, wecomCard(card, wecomCardTaskID(card))); res.Outcome != Delivered {
		log.Printf("wecom card not sent outcome=%s code=%s", res.Outcome, res.Code)
	}
}

// wecomCardAnswer answers a WeCom card click inside the callback window:
// the updated card when there is one; a refusal goes to the chat as text,
// since WeCom has no toast.
func (s *socket) wecomCardAnswer(ctx context.Context, ev InboundEvent, ack InboundAck) {
	if s == nil || s.conn == nil || ev.Route.RequestID == "" {
		return
	}
	if ack.Card != nil && ack.Card.Status != "" && (ack.Card.DraftID != "" || ack.Card.ClarifyID != "") {
		if ack.InteractionID != "" {
			// Take the click's response slot first: the queued click must
			// not update the card a second time with the same callback.
			state := s.streamState(ack.InteractionID)
			state.mu.Lock()
			taken := state.finished
			state.finished = true
			state.mu.Unlock()
			if taken {
				return
			}
		}
		card := wecomCard(ack.Card, ev.CardTaskID)
		// The reader delivers the acknowledgement: never wait on it here.
		go func() {
			if err := s.request(ctx, "aibot_respond_update_msg", ev.Route.RequestID, map[string]any{"response_type": "update_template_card", "template_card": card}); err != nil {
				log.Printf("wecom card update failed action=%s", ev.Action)
			}
		}()
		return
	}
	if ack.Ignored != "" && ack.Toast != "" && ev.ChatID != "" {
		go func() {
			if err := s.send(ctx, ev.ChatID, ack.Toast); err != nil {
				log.Printf("wecom card refusal not sent action=%s", ev.Action)
			}
		}()
	}
}

// wecomCardSelections reads the drop-downs of a submitted card.
func wecomCardSelections(items []wecomSelectedItem) map[string]string {
	out := map[string]string{}
	for _, item := range items {
		if len(item.OptionIDs.OptionID) > 0 && item.QuestionKey != "" {
			out[item.QuestionKey] = strings.TrimSpace(item.OptionIDs.OptionID[0])
		}
	}
	return out
}

type wecomSelectedItem struct {
	QuestionKey string `json:"question_key"`
	OptionIDs   struct {
		OptionID []string `json:"option_id"`
	} `json:"option_ids"`
}

// Gate follow-up messages (docs/plans/2026-12-21-slack-bot-gate-card-sync.md,
// D5). WeCom cannot edit a sent card proactively: aibot_respond_update_msg
// only works with the req_id of a click callback (plan Q4). With the bot's
// GateFollowUp flag on, its action cards are recorded open and the sync
// worker "updates" one by sending a single short text message to the same
// chat instead, naming the outcome and who decided it. With the flag off
// the cards stay unsupported and nothing is sent.

var (
	_ CardUpdater         = (*wecomChannel)(nil)
	_ CardUpdateChecker   = (*wecomChannel)(nil)
	_ CardUpdateCanceller = (*wecomChannel)(nil)
)

// CanUpdateCard reports whether bot sends gate follow-up messages: the flag
// is on and the bot is enabled (a disabled bot sends nothing).
func (w *wecomChannel) CanUpdateCard(bot domain.NotificationBot) bool {
	return bot.GateFollowUp && bot.Enabled
}

// ActionGateFollowUp is the bot interaction of a gate follow-up message sent
// over the live connection into the WeCom conversation a run was started
// from. Its ID is derived from the delivery, so a retried or reclaimed sync
// reuses the same queued message instead of posting a second one.
const ActionGateFollowUp = "gate_follow_up"

// UpdateCard sends the gate follow-up message of a closed WeCom card. It
// sends nothing when the card itself was clicked on WeCom (the click
// callback already updated it). The worker claims a card under a lease and
// finishes it as synced, so a card gets at most one message: a send that
// certainly did not go out is retried, a send whose result is unknown is not.
// Cards of a run started in a WeCom chat were sent over the bot's live
// connection, so their follow-up goes the same way; other cards use the
// proactive (wecom-cli) path they were sent through.
func (w *wecomChannel) UpdateCard(ctx context.Context, bot domain.NotificationBot, cred Credential, delivery domain.NotificationDelivery, card *PushCard, res domain.GateCardResolution) CardUpdateResult {
	if !bot.GateFollowUp {
		return CardUpdateResult{Outcome: CardUpdateUnsupported, SafeDetail: "WeCom cards cannot be edited; gate follow-up messages are off for this bot"}
	}
	if !bot.Enabled {
		return CardUpdateResult{Outcome: CardUpdateUnsupported, SafeDetail: "the WeCom bot is disabled; no gate follow-up was sent"}
	}
	clicked, err := w.decidedOnCard(bot, delivery, res)
	if err != nil {
		return CardUpdateResult{Outcome: CardUpdateRetryable, SafeDetail: "could not check the card's clicks; will retry"}
	}
	if clicked {
		// The click callback already showed the result on this card.
		return CardUpdateResult{Outcome: CardUpdated}
	}
	target := strings.TrimSpace(delivery.TargetID)
	if target == "" {
		return CardUpdateResult{Outcome: CardUpdatePermanent, SafeDetail: "the card has no WeCom chat to send the follow-up to"}
	}
	text := WeComGateFollowUpText(delivery, res)
	if delivery.Origin == domain.NotificationOriginChat {
		return w.followUpOverConnection(bot, delivery, text)
	}
	if delivery.CardSyncReclaimed {
		// A previous worker's lease expired mid-send: the message may
		// already be in the chat, and wecom-cli has no idempotency key.
		return CardUpdateResult{Outcome: CardUpdatePermanent, SafeDetail: "an earlier WeCom follow-up attempt was interrupted; not resent to avoid a duplicate"}
	}
	if w.push == nil {
		return CardUpdateResult{Outcome: CardUpdatePermanent, SafeDetail: "WeCom proactive send is not configured"}
	}
	sent := w.push(ctx, bot.BotID, cred.Secret, target, text)
	switch sent.Outcome {
	case Delivered:
		return CardUpdateResult{Outcome: CardUpdated}
	case NotDelivered:
		// Certainly not posted: a retry cannot duplicate it.
		return CardUpdateResult{Outcome: CardUpdateRetryable, SafeDetail: "WeCom follow-up was not sent; will retry: " + sent.SafeDetail}
	case Rejected:
		return CardUpdateResult{Outcome: CardUpdatePermanent, SafeDetail: "WeCom refused the follow-up message: " + sent.SafeDetail}
	}
	// Unknown: it may have been posted; retrying could post it twice.
	return CardUpdateResult{Outcome: CardUpdatePermanent, SafeDetail: "WeCom follow-up result unknown; not retried to avoid a duplicate: " + sent.SafeDetail}
}

// decidedOnCard reports whether the gate was decided by a click on this very
// card: the deciding actor is a WeCom user whose bound platform account is
// one of the card's clickers. A refused click (unlinked sender, no
// permission) does not match the actor, so it does not silence the
// follow-up for a decision made elsewhere.
func (w *wecomChannel) decidedOnCard(bot domain.NotificationBot, delivery domain.NotificationDelivery, res domain.GateCardResolution) (bool, error) {
	if res.Actor.Kind != domain.RunActorUser || res.Actor.Channel != domain.BotChannelWeCom || res.Actor.UserID == 0 || w.svc == nil || w.svc.Store == nil {
		return false, nil
	}
	senders, err := w.svc.Store.BotCardActionSenders(bot.ID, delivery.ID, PushCardKeys)
	if err != nil {
		return false, err
	}
	for _, sender := range senders {
		binding, err := w.svc.Store.BotUserBinding(bot.IdentityScope(), sender)
		if err == nil && binding.UserID == res.Actor.UserID {
			return true, nil
		}
	}
	return false, nil
}

// followUpOverConnection queues the follow-up of a chat-origin card on the
// bot's live connection and reports its current send status without waiting:
// the card sync worker handles cards one at a time, so a message waiting
// behind an assistant turn must not hold up other cards. A still-queued
// message returns CardUpdateWaiting and the card is checked again later. The
// interaction ID is fixed per delivery, so every check looks at the same
// message and it is posted once; a failed send is requeued as a new attempt
// while sync attempts remain.
func (w *wecomChannel) followUpOverConnection(bot domain.NotificationBot, delivery domain.NotificationDelivery, text string) CardUpdateResult {
	if !bot.InteractionEnabled || w.svc == nil || w.svc.Store == nil {
		return CardUpdateResult{Outcome: CardUpdateUnsupported, SafeDetail: "WeCom bot chat is not enabled; cannot send the follow-up to the originating chat"}
	}
	text = domain.NotificationText(text, 16000)
	item := domain.BotInteraction{ID: notificationInteractionID(bot.ID, ActionGateFollowUp, delivery), BotID: bot.ID, ProjectID: bot.ProjectID, SenderID: delivery.TargetID, Action: ActionGateFollowUp, DeliveryID: delivery.ID, Content: text, ContentLength: len([]rune(text)), MsgType: "text", SendRoute: repo.BotSendRoutePushChat}
	inserted, err := w.svc.Store.EnqueueBotInteraction(item, delivery.TargetType, delivery.TargetID)
	if err != nil {
		return CardUpdateResult{Outcome: CardUpdateRetryable, SafeDetail: "could not queue the WeCom follow-up; will retry"}
	}
	if inserted {
		return CardUpdateResult{Outcome: CardUpdateWaiting, SafeDetail: "WeCom follow-up is queued on the bot connection; will check again"}
	}
	record, err := w.svc.Store.BotInteraction(item.ID)
	if err != nil {
		return CardUpdateResult{Outcome: CardUpdateRetryable, SafeDetail: "could not read the WeCom follow-up; will retry"}
	}
	switch record.Status {
	case domain.BotReplied:
		return CardUpdateResult{Outcome: CardUpdated}
	case domain.BotReplyUnknown:
		return CardUpdateResult{Outcome: CardUpdatePermanent, SafeDetail: "WeCom follow-up result unknown; not retried to avoid a duplicate"}
	case domain.BotCancelled:
		return CardUpdateResult{Outcome: CardUpdatePermanent, SafeDetail: "WeCom follow-up was cancelled; not sent"}
	case domain.BotReplyFailed:
		switch record.TerminalReason {
		case domain.BotTerminalTargetUnavailable:
			return CardUpdateResult{Outcome: CardUpdatePermanent, SafeDetail: "WeCom follow-up was not sent: " + ErrWeComOriginUnavailable.Error()}
		case domain.BotTerminalNotificationExpired:
			return CardUpdateResult{Outcome: CardUpdatePermanent, SafeDetail: "WeCom follow-up was not sent: " + ErrCardExpired.Error()}
		}
		if delivery.CardAttempts >= CardUpdateMaxAttempts {
			// Last attempt: leave it failed so it cannot go out after
			// the card is given up.
			return CardUpdateResult{Outcome: CardUpdateRetryable, SafeDetail: "WeCom follow-up was not sent"}
		}
		// Not posted: send it again as a new attempt.
		if err := w.svc.Store.RequeueBotCard(item.ID); err != nil {
			return CardUpdateResult{Outcome: CardUpdateRetryable, SafeDetail: "could not requeue the WeCom follow-up; will retry"}
		}
		return CardUpdateResult{Outcome: CardUpdateRetryable, SafeDetail: "WeCom follow-up was not sent; requeued"}
	}
	return w.followUpStillQueued(record)
}

// CancelCardUpdate cancels the gate follow-up of delivery that is still
// queued on the live connection, so a card that stops being synced (the
// bot's gateFollowUp flag turned off, bot chat disabled, sync retries run
// out or a permanent failure) does not get its message afterwards. A
// message already being sent is left to finish.
func (w *wecomChannel) CancelCardUpdate(bot domain.NotificationBot, delivery domain.NotificationDelivery) {
	if w.svc == nil || w.svc.Store == nil || delivery.Origin != domain.NotificationOriginChat {
		return
	}
	id := notificationInteractionID(bot.ID, ActionGateFollowUp, delivery)
	if _, err := w.svc.Store.CancelQueuedBotInteraction(id, ActionGateFollowUp, "the card is no longer synced; gate follow-up not sent"); err != nil {
		log.Printf("wecom gate follow-up cancel failed delivery=%s", delivery.ID)
	}
}

// wecomFollowUpTimeout bounds one gate follow-up attempt: wecom-cli takes up
// to 50s (token and send), more than the default send timeout. It stays
// below the card sync lease (repo.CardSyncLease, 2 minutes).
const wecomFollowUpTimeout = 60 * time.Second

// wecomFollowUpMaxQueued is how long a follow-up may stay queued on the live
// connection before it is cancelled and the card is given up.
const wecomFollowUpMaxQueued = 30 * time.Minute

// CardUpdateTimeout gives the WeCom gate follow-up room for wecom-cli.
func (w *wecomChannel) CardUpdateTimeout() time.Duration { return wecomFollowUpTimeout }

// followUpStillQueued handles a follow-up the live connection has not sent
// yet (queued, ready or being sent). It does not use up a sync attempt (the card would end sync_failed
// while the message still goes out later): the card waits until the message
// reaches a final status. A follow-up queued longer than
// wecomFollowUpMaxQueued is cancelled before the card is given up, so a
// given-up card never gets its message afterwards.
func (w *wecomChannel) followUpStillQueued(record domain.BotInteraction) CardUpdateResult {
	waiting := CardUpdateResult{Outcome: CardUpdateWaiting, SafeDetail: "WeCom follow-up is queued on the bot connection; will check again"}
	if record.CreatedAt.IsZero() || time.Since(record.CreatedAt) < wecomFollowUpMaxQueued {
		return waiting
	}
	cancelled, err := w.svc.Store.CancelQueuedBotInteraction(record.ID, ActionGateFollowUp, "the gate follow-up was not sent in time")
	if err != nil || !cancelled {
		// Already being sent (or the cancel failed): its result decides.
		return waiting
	}
	return CardUpdateResult{Outcome: CardUpdatePermanent, SafeDetail: "WeCom follow-up was not sent within 30 minutes; cancelled"}
}

// WeComGateFollowUpText is the follow-up message of a gate closed outside
// its WeCom card: the node, the outcome and the actor, in the run language.
func WeComGateFollowUpText(delivery domain.NotificationDelivery, res domain.GateCardResolution) string {
	lang := locale.Language(strings.TrimSpace(res.Language))
	node := cardText(delivery.SourceName, 40)
	if node == "" {
		node = lang.Text("节点", "node")
	}
	return lang.Text("关卡「"+node+"」"+CardStatusText(res)+"。此前卡片上的按钮已不再需要。",
		"Gate \""+node+"\" — "+CardStatusText(res)+". The buttons on the earlier card are no longer needed.")
}
