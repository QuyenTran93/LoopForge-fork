package engine

import (
	"log"
	"slices"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

// Cooperative preemption for urgent requirements
// (docs/plans/2026-12-19-urgent-issue-priority.md).
//
// A queued run of a preempting rank waits for a full bucket. planPreemptions,
// run by the worker's claim loop, finds it one slot: a stopped run (human
// gate, paused, failed) releases its slot at once; otherwise one running run
// is asked to yield. That run starts no further node, lets its active nodes
// finish and goes back to the queue (yieldAtNodeBoundary). Promotion and
// interrupted-run recovery then continue it from the next node, on the same
// machine and workspace. Every decision is re-checked in the repository
// under the bucket lock, so several workers may plan concurrently.

// planPreemptions withdraws stale yield requests and serves each queued
// preempting run that has none yet.
func (e *Engine) planPreemptions() {
	// Apply priority changes from any write path before ordering anything.
	if changed, err := e.repo.ReconcileLiveRunPriorities(); err != nil {
		log.Printf("reconcile run priorities: %v", err)
	} else if len(changed) > 0 {
		for _, id := range changed {
			e.publish(id)
		}
		e.promoteQueuedRuns()
	}
	waiters, err := e.repo.QueuedPreemptors()
	if err != nil {
		log.Printf("plan preemptions: %v", err)
		return
	}
	pending, err := e.repo.PendingYieldRequests()
	if err != nil {
		log.Printf("plan preemptions: %v", err)
		return
	}
	waiting := make(map[string]int, len(waiters))
	for _, w := range waiters {
		waiting[w.ID] = w.Rank
	}
	served := map[string]bool{}
	for _, req := range pending {
		// A request stays only while its run still executes, its preemptor
		// still waits, and the run still ranks below it; a run that parked or
		// settled meanwhile is served below as a stopped run instead.
		if rank, ok := waiting[req.By]; ok && req.Status == "running" && req.Rank < rank {
			served[req.By] = true
			continue
		}
		if cleared, err := e.repo.ClearRunYieldRequest(req.RunID, req.By); err != nil {
			log.Printf("withdraw yield request of %s: %v", req.RunID, err)
		} else if cleared {
			e.publish(req.RunID)
		}
	}
	released := false
	for _, w := range waiters {
		if served[w.ID] {
			continue
		}
		candidates, err := e.repo.YieldCandidates(e.preemptionBuckets(w), w.Rank)
		if err != nil {
			log.Printf("plan preemption for %s: %v", w.ID, err)
			continue
		}
		for _, c := range candidates {
			ok, err := e.offerSlot(c, w.ID)
			if err != nil {
				log.Printf("preempt %s for %s: %v", c.ID, w.ID, err)
				continue
			}
			if ok {
				released = released || c.Status != "running"
				break
			}
		}
	}
	if released {
		e.promoteQueuedRuns()
	}
}

// scheduledIntegrateUnderway reports a scheduled run whose graph succeeded and
// which now merges its work branch. scheduledIntegratePending alone is true for
// a scheduled run's whole life, so it is combined with the completed graph as
// at every other call site.
func (e *Engine) scheduledIntegrateUnderway(r domain.Run) bool {
	if !scheduledIntegratePending(r) {
		return false
	}
	status, _, _, done := settleStatusForCompletedGraph(workflowForRun(e.repo, r), r)
	return done && status == "succeeded"
}

// offerSlot asks candidate c to give its slot to preemptor by.
func (e *Engine) offerSlot(c repo.YieldCandidate, by string) (bool, error) {
	if c.Status != "running" {
		ok, err := e.repo.ReleaseParkedRunSlot(c.ID, by)
		if ok {
			e.publish(c.ID)
		}
		return ok, err
	}
	run, found := e.repo.RunProgress(c.ID)
	// A scheduled run that finished its graph is pushing into the
	// integration branch; let it settle instead.
	if !found || e.scheduledIntegrateUnderway(run) {
		return false, nil
	}
	ok, err := e.repo.RequestRunYield(c.ID, by)
	if ok {
		e.publish(c.ID)
		e.observe(c.ID, "", domain.TelemetryEvent{Category: "orchestration", Name: domain.RunEventYieldRequested, Phase: "start",
			Message: "Asked to yield its slot at the next node boundary", Attributes: map[string]any{"preemptor": by}})
	}
	return ok, err
}

// preemptionBuckets lists the buckets whose slot would admit waiter w: its
// own fixed bucket, or for an elastic project queue every bucket promotion
// could bind it to.
func (e *Engine) preemptionBuckets(w repo.QueuedPreemptor) []string {
	projectID, elastic := repo.ProjectAutoBucketProject(w.Bucket)
	if !elastic {
		return []string{w.Bucket}
	}
	run, ok := e.repo.RunState(w.ID)
	if !ok {
		return nil
	}
	var keys []string
	if _, compatible := e.autoAssignPlan(run, repo.PlatformAdmissionBucketKey, nil); compatible {
		keys = append(keys, repo.PlatformAdmissionBucketKey)
	}
	for _, runner := range e.repo.Runners() {
		if runner.OwnerUserID <= 0 || runner.Status != domain.RunnerStatusOnline || !slices.Contains(runner.SharedProjectIDs, projectID) {
			continue
		}
		key := repo.RunnerAdmissionBucket(runner.ID)
		if _, compatible := e.autoAssignPlan(run, key, &runner); compatible {
			keys = append(keys, key)
		}
	}
	return keys
}

// yieldAtNodeBoundary puts the run back in the queue once no node is active.
// It reports whether the scheduler must stop; when the request was withdrawn
// the run keeps its slot and continues.
func (e *Engine) yieldAtNodeBoundary(runID string, generation int) bool {
	yielded, err := e.repo.YieldRunAdmission(runID, e.instanceID, generation)
	if err != nil {
		log.Printf("yield run %s: %v", runID, err)
		return false
	}
	if !yielded {
		return false
	}
	e.observe(runID, "", domain.TelemetryEvent{Category: "orchestration", Name: domain.RunEventYielded, Phase: "end",
		Message: "Went back to the queue for a higher-priority run"})
	e.publish(runID)
	e.PromoteQueuedRunsAsync()
	return true
}

// ReprioritizeIssue applies an issue's current priority to its live runs and
// wakes admission, which also plans preemptions for a newly urgent run.
func (e *Engine) ReprioritizeIssue(issue domain.Issue) ([]string, error) {
	ids, err := e.repo.SetIssueRunsPriority(issue.ID, issue.PriorityRank())
	if err != nil || len(ids) == 0 {
		return ids, err
	}
	for _, id := range ids {
		e.publish(id)
	}
	e.PromoteQueuedRunsAsync()
	return ids, nil
}
