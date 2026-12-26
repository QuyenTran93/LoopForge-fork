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

// rankedRunStatuses are the statuses whose rank follows the requirement's
// priority: runs that run, wait in a queue, or hold a slot while stopped
// (waiting, failed). A stopped run that holds no slot takes the current rank
// when it re-enters admission (prepareRunAdmission).
var rankedRunStatuses = []string{"running", "queued", "waiting", "failed"}

// rankedRunsScope narrows to rankedRunStatuses, keeping only failed runs that
// still hold their slot, so the 2-second reconciliation does not walk every
// failed run in history.
func rankedRunsScope(db *gorm.DB) *gorm.DB {
	return db.Where("status IN ? AND (status <> ? OR "+heldAdmissionSQL+")", rankedRunStatuses, "failed")
}

// heldAdmissionSQL matches runs holding their slot. Rows from before
// admission states (migration 010 added the column without a backfill) have
// none, and admission counts them as occupying their bucket, so they are
// treated as held everywhere yielding is decided.
const heldAdmissionSQL = "(admission_state IS NULL OR admission_state IN ('', 'held'))"

// heldAdmission is heldAdmissionSQL for a loaded row.
func heldAdmission(state string) bool { return state == "" || state == "held" }

// yieldRequestStatuses are the statuses in which a yield request still
// matters: live runs, and failed runs that hold their slot until retried or
// released (a request left on one is withdrawn). Requests on succeeded or
// cancelled runs are inert, so every request query filters by these statuses
// and stays on the status index.
var yieldRequestStatuses = []string{"running", "queued", "waiting", "failed"}

// SetIssueRunsPriority moves every ranked run of the issue (child runs
// included, for runner task order) to rank and returns the changed run IDs.
// It neither bumps revisions nor takes admission locks: rank only orders
// queues, and the next promotion pass reads it. A yield request a run of the
// issue can no longer owe (its rank reached the requester's) is withdrawn by
// the next planning pass and by YieldRunAdmission.
func (r *RunsRepo) SetIssueRunsPriority(issueID string, rank int) ([]string, error) {
	issueID = strings.TrimSpace(issueID)
	if issueID == "" {
		return nil, nil
	}
	expr := r.sqlExecutionContextJSONText("issueId")
	var ids []string
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		if err := rankedRunsScope(tx.Model(&runRow{})).Where(expr+" = ?", issueID).
			Where("priority_rank <> ?", rank).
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
	return isTopLevelSOP(run) && heldAdmission(row.AdmissionState) &&
		row.QuotaBucket != nil && *row.QuotaBucket != "" && !strings.HasPrefix(*row.QuotaBucket, projectAutoBucketPrefix) &&
		row.PriorityRank < preemptorRank && row.YieldRequestedBy == "" && row.YieldCount < domain.MaxRunYields &&
		!row.CancelRequested
}

// withFullVictimBucket runs fn under the victim's bucket lock, after checking
// the preemptor is still queued and the bucket is exactly full, so that the
// one slot the victim gives up admits the preemptor. An over-full bucket
// (slots pinned by rows no candidate can free, or a release racing the
// count) would only waste the yield. Bucket lock first, then row locks, as
// run_admission.go requires.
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
		if occupied != limit {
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
		if err := r.claimWaiterForYield(tx, byRunID, victim); err != nil {
			return err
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

// claimWaiterForYield checks, under the requester's row lock, that byRunID
// still waits above the victim's rank and has no slot already being freed
// for it. A project-auto waiter is planned against several buckets, so the
// victim's bucket lock alone does not keep two workers from each freeing a
// slot for it. Order: bucket, then rows, as everywhere in admission.
func (r *RunsRepo) claimWaiterForYield(tx *gorm.DB, byRunID string, victim runRow) error {
	waiter, err := r.takeRunForUpdate(tx, byRunID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrYieldNotAllowed
	}
	if err != nil {
		return err
	}
	if waiter.Status != "queued" || waiter.PriorityRank <= victim.PriorityRank {
		return ErrYieldNotAllowed
	}
	var pending int64
	if err := tx.Model(&runRow{}).Where("status IN ? AND yield_requested_by = ?", yieldRequestStatuses, byRunID).Count(&pending).Error; err != nil {
		return err
	}
	if pending > 0 {
		return ErrYieldNotAllowed
	}
	return nil
}

// ReleaseParkedRunSlot frees the slot of a stopped run (parked at a human
// decision, paused, or failed and awaiting a retry) for queued byRunID. The
// workspace stays; approving, resuming or retrying the run goes through
// admission again and queues it while the bucket is full. The released run
// keeps yield_requested_by = byRunID until the next planning pass, after
// promotion had its chance to admit byRunID: meanwhile it marks the slot as
// freed for byRunID, so no other worker frees a second one for it.
func (r *RunsRepo) ReleaseParkedRunSlot(victimID, byRunID string) (bool, error) {
	err := r.withFullVictimBucket(victimID, byRunID, func(tx *gorm.DB, victim runRow, rank int) error {
		if victim.Status != "waiting" && victim.Status != "failed" || !yieldVictimEligible(victim, rank) {
			return ErrYieldNotAllowed
		}
		active, err := r.hasActiveSOPTree(tx, runFromRow(victim))
		if err != nil {
			return err
		}
		if active {
			return ErrYieldNotAllowed
		}
		if err := r.claimWaiterForYield(tx, byRunID, victim); err != nil {
			return err
		}
		now := time.Now().UTC()
		if err := tx.Model(&runRow{}).Where("id = ?", victim.ID).Updates(map[string]any{
			"admission_state": "released", "yield_count": gorm.Expr("yield_count + 1"),
			"yield_requested_by": byRunID, "revision": gorm.Expr("revision + 1"),
		}).Error; err != nil {
			return err
		}
		return appendAdmissionRunEvent(tx, victim.ID, domain.RunEventSlotReleased,
			fmt.Sprintf("Gave its run slot to a higher-priority run (%s); continuing or retrying will wait for a free slot", byRunID), now)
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
		// An open human gate also blocks the yield: a queued run cannot be
		// approved. The engine parks such a run instead.
		var active int64
		if err := tx.Model(&runNodeRow{}).Where("run_id = ? AND status IN ?", runID, []string{"running", "pending_input", "waiting_approval"}).Count(&active).Error; err != nil {
			return err
		}
		if active > 0 {
			return nil
		}
		now := time.Now().UTC()
		by := row.YieldRequestedBy
		// The request is withdrawn when the requester stopped waiting or this
		// run's rank rose to the requester's meanwhile.
		if waiter, err := preemptor(tx, by); err != nil || row.PriorityRank >= waiter.PriorityRank {
			if err != nil && !errors.Is(err, ErrYieldNotAllowed) {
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

// QueuedPreemptor is a queued run allowed to ask others to yield.
type QueuedPreemptor struct {
	ID     string
	Bucket string
	Rank   int
}

// QueuedPreemptors lists queued preempting runs in admission order.
func (r *RunsRepo) QueuedPreemptors() ([]QueuedPreemptor, error) {
	var rows []runRow
	if err := r.DB.Select("id", "quota_bucket", "priority_rank").
		Where("status = ? AND priority_rank >= ?", "queued", domain.PreemptingPriorityRank).
		Order(queueOrder).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]QueuedPreemptor, 0, len(rows))
	for _, row := range rows {
		if row.QuotaBucket == nil || *row.QuotaBucket == "" {
			continue
		}
		out = append(out, QueuedPreemptor{ID: row.ID, Bucket: canonicalAdmissionBucketKey(*row.QuotaBucket), Rank: row.PriorityRank})
	}
	return out, nil
}

// YieldRequest is a pending request: RunID yields to By. Status is RunID's.
type YieldRequest struct {
	RunID  string
	By     string
	Status string
	// Rank is the requested run's own rank; a request is stale once it
	// reaches the requester's.
	Rank int
}

// PendingYieldRequests lists every run with a pending yield request that still
// matters (yieldRequestStatuses), so the 2-second claim pass stays on the
// status index instead of scanning run history.
func (r *RunsRepo) PendingYieldRequests() ([]YieldRequest, error) {
	var rows []runRow
	if err := pendingYieldRequestsScope(r.DB).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]YieldRequest, 0, len(rows))
	for _, row := range rows {
		out = append(out, YieldRequest{RunID: row.ID, By: row.YieldRequestedBy, Status: row.Status, Rank: row.PriorityRank})
	}
	return out, nil
}

// pendingYieldRequestsScope is PendingYieldRequests' query, shared with the
// MySQL test that checks it stays on the status index.
func pendingYieldRequestsScope(db *gorm.DB) *gorm.DB {
	return db.Model(&runRow{}).Select("id", "status", "yield_requested_by", "priority_rank").
		Where("status IN ? AND yield_requested_by <> ''", yieldRequestStatuses)
}

// YieldCandidate is a slot holder that may give its slot to a preemptor.
type YieldCandidate struct {
	ID     string
	Status string
	Rank   int
	Bucket string
}

// yieldCandidateLimit bounds one planning pass; the engine stops at the
// first candidate that accepts.
const yieldCandidateLimit = 20

// YieldCandidates lists slot holders of the given buckets below rank, best
// first: stopped runs (parked at a human decision, paused or failed; they give
// the slot at once), then the lowest rank, then the most recent queue entry. RequestRunYield and
// ReleaseParkedRunSlot re-check every condition under the bucket lock.
func (r *RunsRepo) YieldCandidates(buckets []string, belowRank int) ([]YieldCandidate, error) {
	keys := make([]string, 0, len(buckets))
	for _, key := range buckets {
		if key = canonicalAdmissionBucketKey(strings.TrimSpace(key)); key != "" && !strings.HasPrefix(key, projectAutoBucketPrefix) {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return nil, nil
	}
	where, args := admissionBuckets(keys)
	var rows []runRow
	if err := r.DB.Select("id", "status", "priority_rank", "quota_bucket").
		Where(where, args...).
		Where("status IN ? AND "+heldAdmissionSQL+" AND priority_rank < ? AND yield_requested_by = '' AND yield_count < ? AND cancel_requested = ?",
			[]string{"running", "waiting", "failed"}, belowRank, domain.MaxRunYields, false).
		Where("(quota_parent_run_id IS NULL OR quota_parent_run_id = '')").
		Where("(kind IS NULL OR kind <> ?) AND (workflow_id IS NULL OR workflow_id <> ?)", domain.RunKindWorkspace, domain.FreeCollaborationWorkflowID).
		Order("CASE WHEN status = 'running' THEN 1 ELSE 0 END, priority_rank, COALESCE(queue_entered_at, created_at) DESC, id").
		Limit(yieldCandidateLimit).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]YieldCandidate, 0, len(rows))
	for _, row := range rows {
		bucket := ""
		if row.QuotaBucket != nil {
			bucket = canonicalAdmissionBucketKey(*row.QuotaBucket)
		}
		out = append(out, YieldCandidate{ID: row.ID, Status: row.Status, Rank: row.PriorityRank, Bucket: bucket})
	}
	return out, nil
}

// RunnerAdmissionBucket is the admission bucket of a shared machine.
func RunnerAdmissionBucket(runnerID string) string { return runnerAdmissionBucketKey(runnerID) }

// ProjectAutoBucketProject reports the project of an elastic project queue.
func ProjectAutoBucketProject(key string) (string, bool) {
	return strings.CutPrefix(key, projectAutoBucketPrefix)
}

// ReconcileLiveRunPriorities brings the rank of every live run in line with
// its issue's current priority and returns the changed run IDs. Whatever path
// changed the priority (API, MCP, tracker sync), the next claim pass applies
// it, so no write path has to remember to.
func (r *RunsRepo) ReconcileLiveRunPriorities() ([]string, error) {
	expr := r.sqlExecutionContextJSONText("issueId")
	var rows []struct {
		ID           string
		IssueID      string
		PriorityRank int
	}
	if err := rankedRunsScope(r.DB.Model(&runRow{})).Select("id", expr+" AS issue_id", "priority_rank").
		Where(expr + " IS NOT NULL AND " + expr + " <> ''").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	seen := map[string]bool{}
	var issueIDs []string
	for _, row := range rows {
		if !seen[row.IssueID] {
			seen[row.IssueID] = true
			issueIDs = append(issueIDs, row.IssueID)
		}
	}
	ranks, err := r.issues.IssuePriorityRanks(issueIDs)
	if err != nil {
		return nil, err
	}
	byRank := map[int][]string{}
	for _, row := range rows {
		if rank, ok := ranks[row.IssueID]; ok && rank != row.PriorityRank {
			byRank[rank] = append(byRank[rank], row.ID)
		}
	}
	var changed []string
	for rank, ids := range byRank {
		if err := rankedRunsScope(r.DB.Model(&runRow{})).Where("id IN ?", ids).Update("priority_rank", rank).Error; err != nil {
			return changed, err
		}
		changed = append(changed, ids...)
	}
	return changed, nil
}
