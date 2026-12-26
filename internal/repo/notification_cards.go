package repo

import (
	"agentflow/internal/domain"
	"encoding/json"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Action card sync outbox (docs/plans/2026-12-21-slack-bot-gate-card-sync.md,
// Q1/Q2). A sent waiting/failed card is "open"; the run write that closes its
// gate moves it to "sync_pending" in the same transaction; the notification
// worker claims it with a lease, edits the card outside any transaction and
// finishes it as synced or sync_failed.

// CardSyncLease is how long a worker holds a claimed card.
const CardSyncLease = 2 * time.Minute

// markStaleActionCards is the outbox hook of persistRun. It only reads the
// card table when this write appended events or changed the run status, so
// telemetry and log writes stay free of card queries.
func (r *NotificationsRepo) markStaleActionCards(tx *gorm.DB, run domain.Run, newEvents []domain.RunEvent, statusChanged bool) error {
	if len(newEvents) == 0 && !statusChanged {
		return nil
	}
	var cards []domain.NotificationDelivery
	if err := tx.Model(&domain.NotificationDelivery{}).Select("id", "node_id", "event_type", "attempt", "rework_count").
		Where("run_id = ? AND card_state = ?", run.ID, domain.CardStateOpen).Find(&cards).Error; err != nil {
		return err
	}
	for _, card := range cards {
		if !domain.ActionCardStale(run, card) {
			continue
		}
		if err := markCardSyncPending(tx, card.ID, domain.ResolveActionCard(run, card, newEvents)); err != nil {
			return err
		}
	}
	return nil
}

// markCardSyncPending queues one open card for sync with its resolution.
func markCardSyncPending(tx *gorm.DB, id string, res domain.GateCardResolution) error {
	raw, err := json.Marshal(res)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	return tx.Model(&domain.NotificationDelivery{}).Where("id = ? AND card_state = ?", id, domain.CardStateOpen).
		Updates(map[string]any{"card_state": domain.CardStateSyncPending, "card_resolution": string(raw), "card_attempts": 0, "card_next_at": now, "card_error": ""}).Error
}

// MarkActionCardSyncPending queues an open card found stale by the
// reconcile sweep. It is a no-op when another writer already moved the card.
func (r *NotificationsRepo) MarkActionCardSyncPending(id string, res domain.GateCardResolution) error {
	return markCardSyncPending(r.DB, id, res)
}

// OpenActionCardsForReconcile pages through open cards created since a time,
// oldest first, after the (createdAt, id) cursor. The sweep catches gates
// closed by direct UPDATEs that bypass persistRun.
func (r *NotificationsRepo) OpenActionCardsForReconcile(since time.Time, afterCreated time.Time, afterID string, limit int) ([]domain.NotificationDelivery, error) {
	var items []domain.NotificationDelivery
	q := r.DB.Where("card_state = ? AND created_at >= ?", domain.CardStateOpen, since)
	if !afterCreated.IsZero() || afterID != "" {
		q = q.Where("(created_at > ? OR (created_at = ? AND id > ?))", afterCreated, afterCreated, afterID)
	}
	err := q.Order("created_at, id").Limit(limit).Find(&items).Error
	return items, err
}

// ClaimCardSync takes one due card (sync_pending whose backoff passed, or a
// syncing card whose lease expired) with a conditional update, so two
// replicas never edit the same card at once.
func (r *NotificationsRepo) ClaimCardSync(now time.Time, token string) (*domain.NotificationDelivery, error) {
	var row domain.NotificationDelivery
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		q := tx.Where("(card_state = ? AND (card_next_at IS NULL OR card_next_at <= ?)) OR (card_state = ? AND card_lease_until < ?)",
			domain.CardStateSyncPending, now, domain.CardStateSyncing, now).Order("card_next_at, id").Limit(1)
		if r.isMySQL() {
			q = q.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"})
		}
		if err := q.First(&row).Error; err != nil {
			return err
		}
		until := now.Add(CardSyncLease)
		result := tx.Model(&domain.NotificationDelivery{}).Where("id = ? AND card_state = ? AND card_attempts = ?", row.ID, row.CardState, row.CardAttempts).
			Updates(map[string]any{"card_state": domain.CardStateSyncing, "card_lease_until": until, "card_lease_token": token, "card_attempts": row.CardAttempts + 1})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		row.CardSyncReclaimed = row.CardState == domain.CardStateSyncing
		row.CardState = domain.CardStateSyncing
		row.CardLeaseToken = token
		row.CardLeaseUntil = &until
		row.CardAttempts++
		return nil
	})
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	return &row, err
}

// FinishCardSync records the outcome of a claimed card. It only applies while
// the caller still holds the lease. state is synced, sync_failed,
// unsupported, or sync_pending with the next attempt time.
func (r *NotificationsRepo) FinishCardSync(item domain.NotificationDelivery, state, detail string, next time.Time) (bool, error) {
	updates := map[string]any{"card_state": state, "card_error": truncateBotDetail(detail), "card_lease_token": "", "card_lease_until": nil}
	if state == domain.CardStateSyncPending {
		updates["card_next_at"] = next
	}
	result := r.DB.Model(&domain.NotificationDelivery{}).Where("id = ? AND card_state = ? AND card_lease_token = ?", item.ID, domain.CardStateSyncing, item.CardLeaseToken).Updates(updates)
	return result.RowsAffected == 1, result.Error
}

// WaitCardSync puts a claimed card back to sync_pending until next without
// using up the attempt its claim counted: the channel's update is still in
// progress elsewhere (a queued WeCom follow-up). It only applies while the
// caller still holds the lease.
func (r *NotificationsRepo) WaitCardSync(item domain.NotificationDelivery, detail string, next time.Time) (bool, error) {
	updates := map[string]any{"card_state": domain.CardStateSyncPending, "card_error": truncateBotDetail(detail), "card_lease_token": "", "card_lease_until": nil, "card_next_at": next, "card_attempts": max(item.CardAttempts-1, 0)}
	result := r.DB.Model(&domain.NotificationDelivery{}).Where("id = ? AND card_state = ? AND card_lease_token = ?", item.ID, domain.CardStateSyncing, item.CardLeaseToken).Updates(updates)
	return result.RowsAffected == 1, result.Error
}
