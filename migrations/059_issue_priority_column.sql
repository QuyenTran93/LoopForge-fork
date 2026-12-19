-- Indexed copy of issues.payload.priority for the urgent scheduler pass and
-- run-rank reconciliation (docs/plans/2026-12-19-urgent-issue-priority.md).
-- Startup GORM DDL adds the column and index first; these guards only cover
-- pipelines that run the script before the new platform starts. Safe to repeat.
SET @issues_priority_ddl = IF(
 (SELECT COUNT(*) FROM information_schema.tables
  WHERE table_schema=DATABASE() AND table_name='issues') > 0
 AND (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema=DATABASE() AND table_name='issues' AND column_name='priority') = 0,
 'ALTER TABLE issues ADD COLUMN priority VARCHAR(32) NOT NULL DEFAULT ''''',
 'SELECT 1');
PREPARE issues_priority_stmt FROM @issues_priority_ddl;
EXECUTE issues_priority_stmt;
DEALLOCATE PREPARE issues_priority_stmt;

SET @issues_priority_idx = IF(
 (SELECT COUNT(*) FROM information_schema.tables
  WHERE table_schema=DATABASE() AND table_name='issues') > 0
 AND (SELECT COUNT(*) FROM information_schema.statistics
  WHERE table_schema=DATABASE() AND table_name='issues' AND index_name='idx_issues_priority_status') = 0,
 'CREATE INDEX idx_issues_priority_status ON issues (priority, status)',
 'SELECT 1');
PREPARE issues_priority_idx_stmt FROM @issues_priority_idx;
EXECUTE issues_priority_idx_stmt;
DEALLOCATE PREPARE issues_priority_idx_stmt;

-- Issue writes keep the column in step from now on; copy what is stored.
UPDATE issues
SET priority = LEFT(LOWER(TRIM(JSON_UNQUOTE(JSON_EXTRACT(payload, '$.priority')))), 32)
WHERE priority = ''
  AND JSON_TYPE(JSON_EXTRACT(payload, '$.priority')) = 'STRING'
  AND TRIM(JSON_UNQUOTE(JSON_EXTRACT(payload, '$.priority'))) <> '';
