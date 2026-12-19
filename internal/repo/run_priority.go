package repo

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"agentflow/internal/domain"

	"gorm.io/gorm"
)

// Requirement priority and the cooperative yield protocol.
//
// priority_rank orders every admission queue (queueOrder) and runner task
// claims (runnerTaskPriorityOrder). A queued run of a preempting rank may ask
// one lower-ranked run of a full bucket to give up its slot:
//
//   - a running run gets yield_requested_by; the engine starts no further node
//     and, once no node is active, calls YieldRunAdmission, which puts the run
//     back in the queue with its workspace and machine binding intact;
//   - a run parked at a human decision releases its slot at once
//     (ReleaseParkedRunSlot); approving it queues it for a slot again.
//
// The columns are owned here: persistRun never updates them on conflict, so a
// whole-run write from a stale snapshot cannot undo a request.

// ErrYieldNotAllowed reports a yield request the current state no longer
// supports; callers skip the candidate.
var ErrYieldNotAllowed = errors.New("yield not allowed")

var liveRunStatuses = []string{"running", "queued", "waiting"}

// SetIssueRunsPriority moves every live run of the issue (child runs
// included, for runner task order) to rank and returns the changed run IDs.
// It neither bumps revisions nor takes admission locks: rank only orders
// queues, and the next promotion pass reads it.
func (r *RunsRepo) SetIssueRunsPriority(issueID string, rank int) ([]string, error) {
	issueID = strings.TrimSpace(issueID)
	if issueID == "" {
		return nil, nil
	}
	expr := r.sqlExecutionContextJSONText("issueId")
	var ids []string
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&runRow{}).Where(expr+" = ?", issueID).
			Where("status IN ? AND priority_rank <> ?", liveRunStatuses, rank).
			Pluck("id", &ids).Error; err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		return tx.Model(&runRow{}).Where("id IN ?", ids).Update("priority_rank", rank).Error
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// preemptor reads a queued run allowed to ask others to yield.
func preemptor(tx *gorm.DB, id string) (runRow, error) {
	var row runRow
	if err := tx.Select("id", "status", "priority_rank").Where("id = ?", id).Take(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return row, ErrYieldNotAllowed
		}
		return row, err
	}
	if row.Status != "queued" || !domain.Preempting(row.PriorityRank) {
		return row, ErrYieldNotAllowed
	}
	return row, nil
}

// yieldVictimEligible holds for a top-level LOOP holding a slot in a fixed
// bucket, of lower rank than the preemptor, without a pending request, under
// its yield budget.
func yieldVictimEligible(row runRow, preemptorRank int) bool {
	run := runFromRow(row)
	return isTopLevelSOP(run) && row.AdmissionState == "held" &&
		row.QuotaBucket != nil && *row.QuotaBucket != "" && !strings.HasPrefix(*row.QuotaBucket, projectAutoBucketPrefix) &&
		row.PriorityRank < preemptorRank && row.YieldRequestedBy == "" && row.YieldCount < domain.MaxRunYields &&
		!row.CancelRequested
}

// withFullVictimBucket runs fn under the victim's bucket lock, after checking
// the preemptor is still queued and the bucket is still full. Bucket lock
// first, then row locks, as run_admission.go requires.
func (r *RunsRepo) withFullVictimBucket(victimID, byRunID string, fn func(tx *gorm.DB, victim runRow, rank int) error) error {
	var probe runRow
	if err := r.DB.Select("id", "quota_bucket").Where("id = ?", victimID).Take(&probe).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrYieldNotAllowed
		}
		return err
	}
	if probe.QuotaBucket == nil || *probe.QuotaBucket == "" {
		return ErrYieldNotAllowed
	}
	key := canonicalAdmissionBucketKey(*probe.QuotaBucket)
	return r.DB.Transaction(func(tx *gorm.DB) error {
		if err := lockAdmissionGate(r.deps, tx, key); err != nil {
			return err
		}
		by, err := preemptor(tx, byRunID)
		if err != nil {
			return err
		}
		victim, err := r.takeRunForUpdate(tx, victimID)
		if err != nil {
			return err
		}
		if victim.QuotaBucket == nil || canonicalAdmissionBucketKey(*victim.QuotaBucket) != key {
			return ErrYieldNotAllowed
		}
		s := newAdmissionScope(tx)
		limit, err := s.limit(key)
		if err != nil {
			return err
		}
		if limit <= 0 {
			return ErrYieldNotAllowed
		}
		occupied, err := s.occupied(key, "")
		if err != nil {
			return err
		}
		if occupied < limit {
			return ErrYieldNotAllowed
		}
		return fn(tx, victim, by.PriorityRank)
	}, r.admissionTxOptions()...)
}

// RequestRunYield asks running victim to give its slot to queued byRunID at
// its next node boundary. A preemptor gets at most one pending request.
func (r *RunsRepo) RequestRunYield(victimID, byRunID string) (bool, error) {
	err := r.withFullVictimBucket(victimID, byRunID, func(tx *gorm.DB, victim runRow, rank int) error {
		if victim.Status != "running" || victim.PauseRequested || !yieldVictimEligible(victim, rank) {
			return ErrYieldNotAllowed
		}
		var pending int64
		if err := tx.Model(&runRow{}).Where("yield_requested_by = ?", byRunID).Count(&pending).Error; err != nil {
			return err
		}
		if pending > 0 {
			return ErrYieldNotAllowed
		}
		now := time.Now().UTC()
		if err := tx.Model(&runRow{}).Where("id = ?", victim.ID).Updates(map[string]any{
			"yield_requested_by": byRunID, "revision": gorm.Expr("revision + 1"), "updated_at": now,
		}).Error; err != nil {
			return err
		}
		return appendAdmissionRunEvent(tx, victim.ID, domain.RunEventYieldRequested,
			fmt.Sprintf("A higher-priority run (%s) is waiting for a slot; this run will yield after its current step finishes", byRunID), now)
	})
	return yieldOutcome(err)
}

// ReleaseParkedRunSlot frees the slot of a run parked at a human decision
// for queued byRunID. The workspace stays; approving or resuming the run
// goes through admission again and queues it while the bucket is full.
func (r *RunsRepo) ReleaseParkedRunSlot(victimID, byRunID string) (bool, error) {
	err := r.withFullVictimBucket(victimID, byRunID, func(tx *gorm.DB, victim runRow, rank int) error {
		if victim.Status != "waiting" || !yieldVictimEligible(victim, rank) {
			return ErrYieldNotAllowed
		}
		active, err := r.hasActiveSOPTree(tx, runFromRow(victim))
		if err != nil {
			return err
		}
		if active {
			return ErrYieldNotAllowed
		}
		now := time.Now().UTC()
		if err := tx.Model(&runRow{}).Where("id = ?", victim.ID).Updates(map[string]any{
			"admission_state": "released", "yield_count": gorm.Expr("yield_count + 1"), "revision": gorm.Expr("revision + 1"),
		}).Error; err != nil {
			return err
		}
		return appendAdmissionRunEvent(tx, victim.ID, domain.RunEventSlotReleased,
			fmt.Sprintf("Gave its run slot to a higher-priority run (%s); continuing will wait for a free slot", byRunID), now)
	})
	return yieldOutcome(err)
}

// YieldRunAdmission puts a running run with a yield request back in the
// queue once no node is active. Only the lease owner at that generation may
// yield. If the preemptor no longer waits, the request is withdrawn instead
// and the run keeps its slot. The run keeps its original queue entry, so it
// heads its rank when slots free up.
func (r *RunsRepo) YieldRunAdmission(runID, ownerInstanceID string, generation int) (bool, error) {
	yielded := false
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		yielded = false
		row, err := r.takeRunForUpdate(tx, runID)
		if err != nil {
			return err
		}
		if row.Status != "running" || row.YieldRequestedBy == "" || row.CancelRequested || row.PauseRequested ||
			row.OwnerInstanceID != ownerInstanceID || row.Generation != generation {
			return nil
		}
		var active int64
		if err := tx.Model(&runNodeRow{}).Where("run_id = ? AND status IN ?", runID, []string{"running", "pending_input"}).Count(&active).Error; err != nil {
			return err
		}
		if active > 0 {
			return nil
		}
		now := time.Now().UTC()
		by := row.YieldRequestedBy
		if _, err := preemptor(tx, by); err != nil {
			if !errors.Is(err, ErrYieldNotAllowed) {
				return err
			}
			return tx.Model(&runRow{}).Where("id = ?", runID).Updates(map[string]any{
				"yield_requested_by": "", "revision": gorm.Expr("revision + 1"),
			}).Error
		}
		if err := tx.Model(&runRow{}).Where("id = ?", runID).Updates(map[string]any{
			"status": "queued", "admission_state": "queued",
			"queue_entered_at":  gorm.Expr("COALESCE(queue_entered_at, created_at, ?)", now),
			"owner_instance_id": "", "lease_until": nil,
			"yield_requested_by": "", "yield_count": gorm.Expr("yield_count + 1"),
			"revision": gorm.Expr("revision + 1"), "updated_at": now,
		}).Error; err != nil {
			return err
		}
		yielded = true
		return appendAdmissionRunEvent(tx, runID, domain.RunEventYielded,
			fmt.Sprintf("Yielded its run slot to a higher-priority run (%s); it continues from the next step when a slot frees up", by), now)
	})
	return yielded && err == nil, err
}

// ClearRunYieldRequest withdraws a pending request, for example when its
// preemptor was admitted elsewhere, cancelled or lowered in priority.
func (r *RunsRepo) ClearRunYieldRequest(runID, byRunID string) (bool, error) {
	res := r.DB.Model(&runRow{}).Where("id = ? AND yield_requested_by = ? AND yield_requested_by <> ''", runID, byRunID).
		Updates(map[string]any{"yield_requested_by": "", "revision": gorm.Expr("revision + 1")})
	return res.RowsAffected > 0, res.Error
}

func yieldOutcome(err error) (bool, error) {
	if errors.Is(err, ErrYieldNotAllowed) {
		return false, nil
	}
	return err == nil, err
}
