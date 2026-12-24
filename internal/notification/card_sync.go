package notification

import (
	"agentflow/internal/botinteraction"
	"agentflow/internal/domain"
	"context"
	"log"
	"time"
)

// Action card sync worker (docs/plans/2026-12-21-slack-bot-gate-card-sync.md,
// Q1/Q2). persistRun queues cards whose gate closed (sync_pending); this
// worker claims them with a lease and edits them through the channel's
// CardUpdater outside any transaction. A periodic reconcile sweep queues open
// cards whose gate was closed by a direct UPDATE that bypassed persistRun.
// Sync is best effort: it never blocks or rolls back an engine decision.

const (
	// cardSyncMaxAttempts bounds edits of one card; retryable failures
	// after the last attempt end as sync_failed.
	cardSyncMaxAttempts = botinteraction.CardUpdateMaxAttempts
	// cardReconcileBatch is the page size of the reconcile sweep.
	cardReconcileBatch = 100
	// cardReconcileMaxPages caps one sweep (cardReconcileBatch each).
	cardReconcileMaxPages = 20
	// cardReconcileWindow is how far back open cards are reconciled.
	cardReconcileWindow = 7 * 24 * time.Hour
)

// cardSyncBackoff is the wait before attempt n+1 after a retryable failure.
var cardSyncBackoff = []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute}

// cardSyncWaitInterval is the wait before checking again a card whose
// update is still in progress elsewhere (CardUpdateWaiting).
var cardSyncWaitInterval = 15 * time.Second

// CardReconcileInterval is the reconcile sweep period (tests shorten it).
var CardReconcileInterval = 60 * time.Second

// sentCardState is the card_state recorded with a sent delivery: open when an
// action card went out on a channel that can edit it later, unsupported for
// other cards, empty for plain messages.
func (s *Service) sentCardState(bot domain.NotificationBot, card *botinteraction.PushCard, platformMessageID string) string {
	if card == nil {
		return ""
	}
	if platformMessageID != "" && s.Interactions.SupportsCardUpdate(bot) {
		return domain.CardStateOpen
	}
	return domain.CardStateUnsupported
}

// wecomSentCardState is the card_state of a sent WeCom action card: open
// when the bot sends gate follow-up messages (plan D5), so the gate closing
// elsewhere queues it for the sync worker; empty keeps the default
// (unsupported). Only an action card with gate buttons qualifies: a waiting
// or failed delivery sent as plain text (node question, interaction off) has
// no buttons a follow-up could retire. WeCom cards have no platform message
// ID to record.
func (s *Service) wecomSentCardState(bot domain.NotificationBot, sentCard bool) string {
	if sentCard && s.Interactions != nil && s.Interactions.SupportsCardUpdate(bot) {
		return domain.CardStateOpen
	}
	return ""
}

func (s *Service) startCardSync(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		reconcile := time.NewTicker(CardReconcileInterval)
		defer reconcile.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-reconcile.C:
				if _, err := s.ReconcileOpenCards(ctx); err != nil {
					log.Printf("card sync: reconcile failed: %v", err)
				}
			case <-ticker.C:
				for i := 0; i < 10; i++ {
					processed, err := s.SyncOneCard(ctx)
					if err != nil {
						log.Printf("card sync: %v", err)
					}
					if err != nil || !processed {
						break
					}
				}
			}
		}
	}()
}

// SyncOneCard claims one due card and edits it. It reports whether a card
// was claimed.
func (s *Service) SyncOneCard(ctx context.Context) (bool, error) {
	now := time.Now().UTC()
	item, err := s.Store.ClaimCardSync(now, randomToken())
	if err != nil || item == nil {
		return false, err
	}
	finish := func(state, detail string, next time.Time) (bool, error) {
		_, err := s.Store.FinishCardSync(*item, state, detail, next)
		return true, err
	}
	res := domain.GateCardResolution{Outcome: domain.CardOutcomeSuperseded, Actor: domain.EngineActor(), At: now}
	if item.CardResolution != nil {
		res = *item.CardResolution
	}
	bot, err := s.Store.NotificationBot(item.BotID)
	if err != nil {
		return finish(domain.CardStateSyncFailed, "bot was deleted", now)
	}
	if !s.Interactions.SupportsCardUpdate(bot) {
		// For example WeCom gate follow-ups turned off: drop a follow-up
		// still queued from an earlier attempt.
		s.Interactions.CancelCardUpdate(bot, *item)
		return finish(domain.CardStateUnsupported, "this channel cannot edit sent cards", now)
	}
	card := s.Interactions.ResolvedCardFor(*item, s.renderedContent(*item), s.runURL(item.RunID), res)
	out := s.Interactions.UpdateCard(ctx, bot, *item, card, res)
	switch out.Outcome {
	case botinteraction.CardUpdated:
		return finish(domain.CardStateSynced, "", now)
	case botinteraction.CardUpdateUnsupported:
		s.Interactions.CancelCardUpdate(bot, *item)
		return finish(domain.CardStateUnsupported, out.SafeDetail, now)
	case botinteraction.CardUpdateWaiting:
		// Still in progress elsewhere; the channel bounds the wait.
		_, err := s.Store.WaitCardSync(*item, out.SafeDetail, now.Add(cardSyncWaitInterval))
		return true, err
	case botinteraction.CardUpdateRetryable:
		if item.CardAttempts >= cardSyncMaxAttempts {
			// Given up: drop an update still queued in the channel (a
			// WeCom follow-up waiting on the bot connection), so it is
			// not posted after the card ends sync_failed.
			s.Interactions.CancelCardUpdate(bot, *item)
			return finish(domain.CardStateSyncFailed, "retries exhausted: "+out.SafeDetail, now)
		}
		return finish(domain.CardStateSyncPending, out.SafeDetail, now.Add(cardSyncBackoff[min(item.CardAttempts, len(cardSyncBackoff))-1]))
	}
	s.Interactions.CancelCardUpdate(bot, *item)
	return finish(domain.CardStateSyncFailed, out.SafeDetail, now)
}

// ReconcileOpenCards checks every open card of the last week against the
// current run state and queues stale ones. It reports how many were queued.
func (s *Service) ReconcileOpenCards(ctx context.Context) (int, error) {
	since := time.Now().UTC().Add(-cardReconcileWindow)
	var afterCreated time.Time
	afterID := ""
	queued := 0
	runs := map[string]*domain.Run{}
	for page := 0; page < cardReconcileMaxPages; page++ {
		if ctx.Err() != nil {
			return queued, ctx.Err()
		}
		items, err := s.Store.OpenActionCardsForReconcile(since, afterCreated, afterID, cardReconcileBatch)
		if err != nil {
			return queued, err
		}
		for _, item := range items {
			afterCreated, afterID = item.CreatedAt, item.ID
			run, ok := runs[item.RunID]
			if !ok {
				if state, found := s.Store.RunState(item.RunID); found {
					run = &state
				}
				runs[item.RunID] = run
			}
			res := domain.GateCardResolution{Outcome: domain.CardOutcomeSuperseded, Actor: domain.EngineActor(), At: time.Now().UTC()}
			if run != nil {
				if !domain.ActionCardStale(*run, item) {
					continue
				}
				res = domain.ResolveActionCard(*run, item, lastRunEvents(*run, 5))
			}
			if err := s.Store.MarkActionCardSyncPending(item.ID, res); err != nil {
				return queued, err
			}
			queued++
		}
		if len(items) < cardReconcileBatch {
			break
		}
	}
	return queued, nil
}

// lastRunEvents is the tail of a run's events, used to name what closed a
// gate when the reconcile sweep finds it.
func lastRunEvents(run domain.Run, n int) []domain.RunEvent {
	if len(run.Events) <= n {
		return run.Events
	}
	return run.Events[len(run.Events)-n:]
}
