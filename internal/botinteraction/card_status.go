package botinteraction

import (
	"agentflow/internal/domain"
	"agentflow/internal/locale"
	"context"
	"strings"
)

// CardStatusText is the status line of a resolved action card: the outcome
// and who decided it, in the run language (zh or en).
func CardStatusText(res domain.GateCardResolution) string {
	lang := locale.Language(strings.TrimSpace(res.Language))
	outcome := cardOutcomeText(lang, res.Outcome)
	return lang.Text("已处理：", "Handled: ") + outcome + cardActorText(lang, res.Actor)
}

func cardOutcomeText(lang locale.Language, outcome string) string {
	switch outcome {
	case domain.CardOutcomeApproved:
		return lang.Text("已确认通过，流程继续", "approved; the flow continues")
	case domain.CardOutcomeReworked:
		return lang.Text("已退回上游返工", "sent back upstream for rework")
	case domain.CardOutcomeRetried:
		return lang.Text("已重试当前节点", "the node is being retried")
	case domain.CardOutcomePassed:
		return lang.Text("已手动通过节点", "the node was passed manually")
	case domain.CardOutcomeDeclined:
		return lang.Text("已选择不再重试", "retry was declined")
	case domain.CardOutcomeCancelled:
		return lang.Text("运行已取消", "the run was cancelled")
	case domain.CardOutcomeRewound:
		return lang.Text("LOOP 已更新并回退重做", "the LOOP was refreshed and rewound")
	case domain.CardOutcomeFinished:
		return lang.Text("运行已结束", "the run has finished")
	case domain.CardOutcomePaused:
		return lang.Text("运行已暂停", "the run was paused")
	case domain.CardOutcomeResumed:
		return lang.Text("运行已继续", "the run was resumed")
	}
	return lang.Text("此操作已不再需要", "this action is no longer needed")
}

// cardActorText names the decider: a person with the channel they used, an
// automation (with the job name when known), or LoopForge itself.
func cardActorText(lang locale.Language, actor domain.RunActor) string {
	switch actor.Kind {
	case domain.RunActorUser:
		name := strings.TrimSpace(actor.Name)
		if name == "" {
			name = lang.Text("用户", "a user")
		}
		if ch := cardChannelLabel(actor.Channel); ch != "" {
			name += lang.Text("（"+ch+"）", " ("+ch+")")
		}
		return lang.Text(" · 操作人：", " by ") + name
	case domain.RunActorAutomation:
		text := lang.Text(" · 操作人：自动化", " by automation")
		if name := strings.TrimSpace(actor.Name); name != "" {
			text += lang.Text("（"+name+"）", " ("+name+")")
		}
		return text
	}
	return lang.Text(" · 操作人：LoopForge", " by LoopForge")
}

func cardChannelLabel(channel string) string {
	switch channel {
	case "web":
		return "Web"
	case "api":
		return "API"
	case "mcp":
		return "MCP"
	case domain.BotChannelDiscord:
		return "Discord"
	case domain.BotChannelSlack:
		return "Slack"
	case domain.BotChannelFeishu:
		return "Feishu"
	case domain.BotChannelDingTalk:
		return "DingTalk"
	case domain.BotChannelWeCom:
		return "WeCom"
	}
	return strings.TrimSpace(channel)
}

// Resolve turns an action card into its resolved state: the status line
// (outcome + actor) replaces the buttons. It replaces Done for gate cards.
func (c *PushCard) Resolve(res domain.GateCardResolution) {
	c.Done(CardStatusText(res))
}

// ResolvedCardFor rebuilds the card of a delivery for its resolved state.
// Unlike PushCardFor it does not require the node to still offer actions,
// and falls back to a minimal card when the run is gone.
func (s *Service) ResolvedCardFor(item domain.NotificationDelivery, content, detailsURL string, res domain.GateCardResolution) *PushCard {
	var card *PushCard
	if run, ok := s.Store.RunState(item.RunID); ok {
		card = s.pushCardBase(run, item, content, detailsURL)
	} else {
		card = &PushCard{DeliveryID: item.ID, Title: cardText(item.SourceName, 60), Tag: pushCardTag(item.EventType), DetailsURL: detailsURL}
	}
	card.Resolve(res)
	return card
}

// SupportsCardUpdate reports whether the channel of bot can edit sent cards.
func (s *Service) SupportsCardUpdate(bot domain.NotificationBot) bool {
	channel, err := s.Channel(bot)
	if err != nil {
		return false
	}
	if _, ok := channel.(CardUpdater); !ok {
		return false
	}
	if checker, ok := channel.(CardUpdateChecker); ok {
		return checker.CanUpdateCard(bot)
	}
	return true
}

// CancelCardUpdate drops any update of delivery still pending in the channel
// (CardUpdateCanceller), for a card the sync worker stops syncing.
func (s *Service) CancelCardUpdate(bot domain.NotificationBot, delivery domain.NotificationDelivery) {
	channel, err := s.Channel(bot)
	if err != nil {
		return
	}
	if canceller, ok := channel.(CardUpdateCanceller); ok {
		canceller.CancelCardUpdate(bot, delivery)
	}
}

// UpdateCard edits a sent action card through the channel's CardUpdater.
func (s *Service) UpdateCard(ctx context.Context, bot domain.NotificationBot, delivery domain.NotificationDelivery, card *PushCard, res domain.GateCardResolution) CardUpdateResult {
	channel, err := s.Channel(bot)
	if err != nil {
		return CardUpdateResult{Outcome: CardUpdateUnsupported, SafeDetail: "channel is not available"}
	}
	updater, ok := channel.(CardUpdater)
	if !ok {
		return CardUpdateResult{Outcome: CardUpdateUnsupported, SafeDetail: "this channel cannot edit sent cards"}
	}
	secret, err := s.Store.BotCredential(bot.ID)
	if err != nil || strings.TrimSpace(secret) == "" {
		return CardUpdateResult{Outcome: CardUpdatePermanent, SafeDetail: "bot credentials unavailable"}
	}
	timeout := sendTimeout
	if t, ok := channel.(CardUpdateTimeouter); ok {
		timeout = t.CardUpdateTimeout()
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return updater.UpdateCard(ctx, bot, Credential{Secret: secret}, delivery, card, res)
}
