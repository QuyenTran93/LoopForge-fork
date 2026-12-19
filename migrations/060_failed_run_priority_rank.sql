-- Failed runs that still hold their slot follow their requirement's priority
-- like live runs (docs/plans/2026-12-19-urgent-issue-priority.md). 058 only
-- backfilled running/queued/waiting runs. Rows without an admission state
-- (before 010) hold their slot too. Safe to repeat.
UPDATE runs r
JOIN issues i ON i.id = JSON_UNQUOTE(JSON_EXTRACT(r.execution_context, '$.issueId'))
SET r.priority_rank = CASE i.priority
    WHEN 'urgent' THEN 3 WHEN 'high' THEN 2 WHEN 'medium' THEN 1 ELSE 0 END
WHERE r.status = 'failed' AND (r.admission_state IS NULL OR r.admission_state IN ('', 'held'))
  AND r.priority_rank = 0;
