package schedule

import (
	"log"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

// TriggerOriginUrgent marks LOOPs a trigger job started for urgent
// requirements between its periodic executions.
const TriggerOriginUrgent = "urgent"

// urgentBlockedBackoff spaces urgent passes of a job whose urgent issues
// could all not start (baseline blocked, clarification unmet, ...).
const urgentBlockedBackoff = time.Minute

// dispatchUrgentIssues starts LOOPs for open urgent requirements as soon as an
// enabled trigger job matches them, instead of waiting for the job's period
// (docs/plans/2026-12-19-urgent-issue-priority.md). The job is not claimed:
// its schedule, last-run state and blockers stay as the periodic execution
// left them. A pass that starts nothing records nothing.
func (s *Service) dispatchUrgentIssues() {
	urgent := s.repo.OpenUrgentIssues()
	if len(urgent) == 0 {
		return
	}
	startable := map[string]bool{}
	for _, job := range s.repo.ScheduleJobs() {
		if !job.Enabled || !job.DispatchesSOP() {
			continue
		}
		s.mu.Lock()
		busy := s.running[job.ID] || job.LastStatus == "running" || time.Now().Before(s.urgentRetryAt[job.ID])
		s.mu.Unlock()
		if busy {
			// The running execution already dispatches urgent issues first.
			continue
		}
		var matched []domain.Issue
		for _, issue := range urgent {
			if (job.ProjectID == "" || issue.ProjectID == job.ProjectID) && job.MatchesIssueStatus(issue.Status) && job.MatchesIssueSource(issue.Source) &&
				s.urgentMayStart(issue, startable) {
				matched = append(matched, issue)
			}
		}
		if len(matched) > 0 {
			s.dispatchUrgentForJob(job, matched)
		}
	}
}

// urgentMayStart is the urgent pass's cheap pre-check: a requirement that
// already has a LOOP whose newest task is not deferred cannot start another
// one, so the pass skips it before scanIssues, which would load the whole
// project to check prerequisites every tick while that LOOP runs. It reads
// only the issue's own tasks (indexed by issue). scanIssues still decides
// for the issues kept. memo caches the answer within one pass.
func (s *Service) urgentMayStart(issue domain.Issue, memo map[string]bool) bool {
	if ok, seen := memo[issue.ID]; seen {
		return ok
	}
	tasks := s.repo.IssueTasks(issue.ID)
	ok := len(tasks) == 0 && strings.TrimSpace(issue.LatestTaskID) == ""
	if len(tasks) > 0 {
		_, count := repo.DeferredTaskStreak(tasks, s.repo.SettledTaskStatus(tasks))
		ok = count > 0 && count < domain.MaxIssueDeferrals
	}
	memo[issue.ID] = ok
	return ok
}

func (s *Service) dispatchUrgentForJob(job domain.ScheduleJob, matched []domain.Issue) {
	s.dispatchMu.Lock()
	defer s.dispatchMu.Unlock()
	job.LastTraceID = domain.NewTraceID()
	started := time.Now().UTC()
	runs := &domain.ScheduleJobExecution{}
	_, plan, _, dispatched, err := s.dispatchMatched(job, matched, TriggerOriginUrgent, runs)
	if dispatched == 0 && (err != nil || len(plan.items) > 0) {
		s.mu.Lock()
		if s.urgentRetryAt == nil {
			s.urgentRetryAt = map[string]time.Time{}
		}
		s.urgentRetryAt[job.ID] = time.Now().Add(urgentBlockedBackoff)
		s.mu.Unlock()
	}
	if dispatched == 0 && err == nil {
		return
	}
	result := job
	result.LastRunAt = started
	result.LastPulled, result.LastDispatched = len(matched), dispatched
	result.LastStatus, result.LastError, result.Blockers, result.LastAssistantMessage, result.LastSessionID = "success", "", nil, "", ""
	if err != nil {
		result.LastStatus, result.LastError = "failed", err.Error()
		log.Printf("schedule job %s trace=%s: urgent dispatch: %v", job.ID, job.LastTraceID, err)
	}
	exec := s.beginExecution(result, TriggerOriginUrgent)
	exec.Runs = runs.Runs
	s.finishExecution(exec, result)
}

// DispatchUrgentNow runs the urgent pass at once in the background, when this
// process runs the scheduler; otherwise that process's next tick does. A
// stopped scheduler starts nothing: Stop closes stopCh but leaves it set.
func (s *Service) DispatchUrgentNow() {
	s.mu.Lock()
	stop := s.stopCh
	live := stop != nil && !s.stopped
	s.mu.Unlock()
	if !live {
		return
	}
	go func() {
		select {
		case <-stop:
			return
		default:
		}
		s.dispatchUrgentIssues()
	}()
}
