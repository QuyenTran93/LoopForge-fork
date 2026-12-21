-- Action card sync (docs/plans/2026-12-21-slack-bot-gate-card-sync.md, D1).
-- Startup adds the card_* columns and indexes of notification_deliveries from
-- the gorm model before this script runs. This backfill opens the Discord
-- waiting/failed cards sent in the last 7 days, so a gate closed after the
-- upgrade still edits them; other channels cannot edit sent cards yet and
-- stay empty (treated as no card). Only rows without a card state change,
-- so it is safe to repeat.
-- Rollback: the columns are additive; an older binary ignores them.
UPDATE notification_deliveries d
JOIN notification_bots b ON b.id = d.bot_id
SET d.card_state = 'open'
WHERE (d.card_state IS NULL OR d.card_state = '')
  AND d.status = 'sent'
  AND d.event_type IN ('waiting', 'failed')
  AND d.node_id IS NOT NULL AND d.node_id <> ''
  AND d.platform_message_id IS NOT NULL AND d.platform_message_id <> ''
  AND d.created_at >= (UTC_TIMESTAMP() - INTERVAL 7 DAY)
  AND b.channel = 'discord';
