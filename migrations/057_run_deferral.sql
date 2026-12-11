-- Optional additive DDL. Startup adds the column if it is missing.
-- runs.deferral holds domain.Run.Deferral (JSON) for a LOOP run a node ended
-- with a "defer" gate decision; NULL for every other run.
SET @runs_deferral_ddl = IF(
 (SELECT COUNT(*) FROM information_schema.tables
  WHERE table_schema=DATABASE() AND table_name='runs') > 0
 AND (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema=DATABASE() AND table_name='runs' AND column_name='deferral') = 0,
 'ALTER TABLE runs ADD COLUMN deferral JSON NULL',
 'SELECT 1');
PREPARE runs_deferral_stmt FROM @runs_deferral_ddl;
EXECUTE runs_deferral_stmt;
DEALLOCATE PREPARE runs_deferral_stmt;
