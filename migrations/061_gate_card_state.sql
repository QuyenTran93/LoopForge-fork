-- Action card sync (docs/plans/2026-12-21-slack-bot-gate-card-sync.md, D1).
-- Startup adds the card_* columns and indexes of notification_deliveries from
-- the gorm model before this script runs. This backfill opens the Discord
-- waiting/failed cards sent in the last 7 days whose gate is still open, so a
-- gate closed after the upgrade still edits them. A card whose gate already
-- closed before the upgrade stays empty (treated as no card): the old handler
-- sync may already have edited it with the real decider, and the reconcile
-- sweep must not overwrite that text as decided by LoopForge. Other channels
-- cannot edit sent cards yet and stay empty too. Only rows without a card
-- state change, so it is safe to repeat.
-- Rollback: the columns are additive; an older binary ignores them.
UPDATE notification_deliveries d
JOIN notification_bots b ON b.id = d.bot_id
JOIN runs r ON r.id = d.run_id
JOIN run_nodes n ON n.run_id = d.run_id AND n.node_id = d.node_id
SET d.card_state = 'open'
WHERE (d.card_state IS NULL OR d.card_state = '')
  AND d.status = 'sent'
  AND d.event_type IN ('waiting', 'failed')
  AND d.node_id IS NOT NULL AND d.node_id <> ''
  AND d.platform_message_id IS NOT NULL AND d.platform_message_id <> ''
  AND d.created_at >= (UTC_TIMESTAMP() - INTERVAL 7 DAY)
  AND b.channel = 'discord'
  AND n.attempt = d.attempt
  AND (
    (d.event_type = 'waiting' AND r.status = 'waiting' AND n.status = 'waiting_approval')
    OR (d.event_type = 'failed' AND r.status <> 'cancelled' AND n.status = 'failed')
  );
