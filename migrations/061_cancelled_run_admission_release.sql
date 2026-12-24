-- A cancelled run holds no run slot: its slot is released at the cancel write,
-- like a succeeded run's, and workspace cleanup no longer gates it
-- (docs/plans/2026-12-19-urgent-issue-priority.md, Cập nhật 2026-12-24).
-- Release the slots of runs cancelled before that rule, which admission still
-- counted as occupied. Safe to repeat.
UPDATE runs
SET admission_state = 'released', revision = revision + 1
WHERE status = 'cancelled' AND (admission_state IS NULL OR admission_state IN ('', 'held'));
