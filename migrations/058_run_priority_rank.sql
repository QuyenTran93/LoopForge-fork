-- Requirement priority for run admission and the cooperative yield protocol
-- (docs/plans/2026-12-19-urgent-issue-priority.md). Startup GORM DDL adds the
-- columns and indexes first; these guards only cover pipelines that run the
-- script before the new platform starts. Safe to repeat.
SET @runs_priority_rank_ddl = IF(
 (SELECT COUNT(*) FROM information_schema.tables
  WHERE table_schema=DATABASE() AND table_name='runs') > 0
 AND (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema=DATABASE() AND table_name='runs' AND column_name='priority_rank') = 0,
 'ALTER TABLE runs ADD COLUMN priority_rank BIGINT NOT NULL DEFAULT 0, ADD COLUMN yield_requested_by VARCHAR(64) NOT NULL DEFAULT '''', ADD COLUMN yield_count BIGINT NOT NULL DEFAULT 0',
 'SELECT 1');
PREPARE runs_priority_rank_stmt FROM @runs_priority_rank_ddl;
EXECUTE runs_priority_rank_stmt;
DEALLOCATE PREPARE runs_priority_rank_stmt;

SET @runs_queue_order_idx = IF(
 (SELECT COUNT(*) FROM information_schema.tables
  WHERE table_schema=DATABASE() AND table_name='runs') > 0
 AND (SELECT COUNT(*) FROM information_schema.statistics
  WHERE table_schema=DATABASE() AND table_name='runs' AND index_name='idx_runs_queue_order') = 0,
 'CREATE INDEX idx_runs_queue_order ON runs (quota_bucket, status, priority_rank, queue_entered_at)',
 'SELECT 1');
PREPARE runs_queue_order_stmt FROM @runs_queue_order_idx;
EXECUTE runs_queue_order_stmt;
DEALLOCATE PREPARE runs_queue_order_stmt;

SET @runner_tasks_run_id_ddl = IF(
 (SELECT COUNT(*) FROM information_schema.tables
  WHERE table_schema=DATABASE() AND table_name='runner_tasks') > 0
 AND (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema=DATABASE() AND table_name='runner_tasks' AND column_name='run_id') = 0,
 'ALTER TABLE runner_tasks ADD COLUMN run_id VARCHAR(64) NOT NULL DEFAULT '''', ADD INDEX idx_runner_tasks_run (run_id)',
 'SELECT 1');
PREPARE runner_tasks_run_id_stmt FROM @runner_tasks_run_id_ddl;
EXECUTE runner_tasks_run_id_stmt;
DEALLOCATE PREPARE runner_tasks_run_id_stmt;

-- Backfill only what still waits or runs: settled rows never re-enter a queue.
UPDATE runner_tasks
SET run_id = COALESCE(JSON_UNQUOTE(JSON_EXTRACT(payload, '$.runId')), '')
WHERE run_id = '' AND status IN ('queued', 'leased', 'running')
  AND JSON_EXTRACT(payload, '$.runId') IS NOT NULL;

UPDATE runs r
JOIN issues i ON i.id = JSON_UNQUOTE(JSON_EXTRACT(r.execution_context, '$.issueId'))
SET r.priority_rank = CASE LOWER(TRIM(JSON_UNQUOTE(JSON_EXTRACT(i.payload, '$.priority'))))
    WHEN 'urgent' THEN 3 WHEN 'high' THEN 2 WHEN 'medium' THEN 1 ELSE 0 END
WHERE r.status IN ('running', 'queued', 'waiting') AND r.priority_rank = 0;
