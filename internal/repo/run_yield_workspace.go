package repo

import (
	"time"

	"agentflow/internal/domain"

	"gorm.io/gorm"
)

// A run that yielded its slot to an urgent run waits queued with its
// workspace on disk. Once it has waited as long as a stopped LOOP may keep
// its workspace (ConversationWorkspaceIdleTTL), the engine archives the
// workspace to a checkpoint and removes it, and the run keeps its queue place;
// promotion restores the checkpoint before the next step starts
// (docs/plans/2026-12-19-urgent-issue-priority.md, section 5).

// yieldedQueuedRow reports a top-level LOOP waiting in the queue after it
// yielded its slot; only such a queued run may have its workspace reclaimed.
func yieldedQueuedRow(row runRow) bool {
	return row.Status == "queued" && row.YieldCount > 0 && row.AdmissionState == "queued" && isTopLevelSOP(runFromRow(row))
}

// yieldedQueuedSQL is yieldedQueuedRow's status test in SQL; the top-level
// LOOP test is left to topLevelSOPCleanupRuns.
const yieldedQueuedSQL = "(status = 'queued' AND yield_count > 0 AND admission_state = 'queued')"

// CleanedYieldedSOPRuns lists yielded LOOPs waiting in the queue whose
// workspace was reclaimed, so the cleanup sweep can retry a failed Runner
// cleanup of them (CleanedSOPRunsHoldingAdmission covers runs holding a slot).
func (r *RunsRepo) CleanedYieldedSOPRuns() []domain.Run {
	return r.topLevelSOPCleanupRuns(r.DB.Where(yieldedQueuedSQL + " AND workspace_cleaned_at IS NOT NULL"))
}

// IdleYieldedSOPRuns lists yielded LOOPs that have waited in the queue since
// before idleBefore and still hold their workspace.
func (r *RunsRepo) IdleYieldedSOPRuns(idleBefore time.Time) []domain.Run {
	return r.topLevelSOPCleanupRuns(r.DB.Where("status = ? AND yield_count > 0 AND admission_state = ? AND workspace_cleaned_at IS NULL AND updated_at <= ? AND (workspace_cleanup_not_before IS NULL OR workspace_cleanup_not_before <= ?)",
		"queued", "queued", idleBefore, time.Now().UTC()))
}

// NoteYieldedWorkspaceReclaimed records that a yielded run's workspace was
// archived while it waits. Unlike ReleaseCleanedRunAdmission it keeps the
// run's queue place: the run holds no slot to release.
func (r *RunsRepo) NoteYieldedWorkspaceReclaimed(runID, message string) (bool, error) {
	noted := false
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		row, err := r.takeRunForUpdate(tx, runID)
		if err != nil {
			return err
		}
		if row.WorkspaceCleaned == nil || !yieldedQueuedRow(row) {
			return nil
		}
		if err := tx.Model(&runRow{}).Where("id = ?", runID).Update("revision", gorm.Expr("revision + 1")).Error; err != nil {
			return err
		}
		noted = true
		return appendAdmissionRunEvent(tx, runID, "workspace.reclaimed", message, time.Now().UTC())
	})
	return noted && err == nil, err
}

// ResumedAfterYieldWait returns how long the run waited between giving up its
// slot (run.yielded or run.slot_released) and getting one back
// (run.resumed_after_yield), when the latest of those events is the resume.
func (r *RunsRepo) ResumedAfterYieldWait(runID string) (time.Duration, bool) {
	var rows []runEventRow
	if err := r.DB.Select("type", "ts").Where("run_id = ? AND type IN ?", runID,
		[]string{domain.RunEventYielded, domain.RunEventSlotReleased, domain.RunEventResumedAfterYield}).
		Order("seq DESC").Limit(2).Find(&rows).Error; err != nil || len(rows) < 2 {
		return 0, false
	}
	resumed, gave := rows[0], rows[1]
	if resumed.Type != domain.RunEventResumedAfterYield || gave.Type == domain.RunEventResumedAfterYield || resumed.Ts == nil || gave.Ts == nil {
		return 0, false
	}
	wait := resumed.Ts.Sub(*gave.Ts)
	if wait < 0 {
		wait = 0
	}
	return wait, true
}
