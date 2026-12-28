package schedule

import (
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"agentflow/internal/cronexpr"
	"agentflow/internal/domain"
	"agentflow/internal/locale"
	"agentflow/internal/repo"
	"agentflow/internal/tracker"
)

// ErrAlreadyRunning is returned when a job is started while that same job is
// still executing on this instance. Different jobs run concurrently.
var ErrAlreadyRunning = errors.New("This scheduled job is already running")

var errNotDue = errors.New("schedule job is not due")

type Dispatcher func(domain.ScheduleJob, domain.Issue, string) error

// RunDispatcher is a Dispatcher that also reports the started run ID, so the
// execution record can link to the run.
type RunDispatcher func(domain.ScheduleJob, domain.Issue, string) (runID string, err error)

const interruptedReason = "Previous run interrupted (service restart)"

// BaselineGuard inspects eligible issues before dispatch. blocked[repoID]
// carries the structured blocker (repository, conflict files, alignment run)
// that skips every issue bound to that repository.
type BaselineGuard func(job domain.ScheduleJob, issues []domain.Issue) (blocked map[string]domain.ScheduleJobBlocker, err error)

// AssistantPrep resolves a pinned shared version or runs an independent AI prompt.
// TAPD/Gongfeng pull stays on the project sync job.
type AssistantPrep func(job domain.ScheduleJob) (message string, err error)

// AssistantSessionPrep is an AssistantPrep that also reports the Studio
// conversation the prompt ran in (empty when none was opened) and what the
// prompt consumed. It calls opened as soon as the conversation exists,
// before the prompt finishes.
type AssistantSessionPrep func(job domain.ScheduleJob, opened func(sessionID string)) (AssistantRunResult, error)

// AssistantRunResult is the outcome of one AI prompt run. Usage sums the
// replies the run added (nil when it reached no model); Model is the model
// that produced them.
type AssistantRunResult struct {
	Message   string
	SessionID string
	Model     string
	Usage     *domain.TokenUsage
}

type Service struct {
	repo           *repo.Store
	sync           *tracker.Service
	dispatch       Dispatcher
	runDispatch    RunDispatcher
	guard          BaselineGuard
	baselineExempt func([]domain.Issue) map[string]bool
	assistant      AssistantPrep
	assistantRun   AssistantSessionPrep
	mu             sync.Mutex
	stopCh         chan struct{}
	stopped        bool
	startedAt      time.Time
	running        map[string]bool
	lastFinishedAt map[string]time.Time
	// urgentRetryAt backs off the urgent pass of a job whose urgent issues
	// were all blocked, so baseline checks do not repeat every tick.
	urgentRetryAt map[string]time.Time
	// dispatchMu serializes issue scanning and LOOP dispatch across jobs so two
	// trigger jobs cannot both claim the same issue; AI prompts run outside it.
	dispatchMu sync.Mutex
}

func New(st *repo.Store, sy *tracker.Service, d Dispatcher) *Service {
	return &Service{repo: st, sync: sy, dispatch: d, running: map[string]bool{}, lastFinishedAt: map[string]time.Time{}, urgentRetryAt: map[string]time.Time{}}
}

func (s *Service) SetBaselineGuard(g BaselineGuard) {
	s.guard = g
}

// SetBaselineExempt sets the hook that returns, for the issues of one
// execution, the IDs of those that do not run on the repository's integration
// baseline (epic children run on their parent's epic branch), so a baseline
// blocker never holds them back. It is called once per execution.
func (s *Service) SetBaselineExempt(fn func([]domain.Issue) map[string]bool) {
	s.baselineExempt = fn
}

func (s *Service) SetAssistantPrep(fn AssistantPrep) {
	s.assistant = fn
}

// SetAssistantSessionPrep replaces the AssistantPrep with one that reports
// the conversation, so executions link to it and fixed jobs stay pinned.
func (s *Service) SetAssistantSessionPrep(fn AssistantSessionPrep) {
	s.assistantRun = fn
}

// SetRunDispatcher replaces the Dispatcher with one that reports run IDs.
func (s *Service) SetRunDispatcher(d RunDispatcher) {
	s.runDispatch = d
}
func (s *Service) Start() {
	s.StartAfter(nil)
}

// StartAfter starts the ticker now but defers marking interrupted jobs as
// failed until recoveryGate closes (nil: immediately). A successor process
// uses it while its predecessor may still be executing a job.
func (s *Service) StartAfter(recoveryGate <-chan struct{}) {
	s.mu.Lock()
	if s.stopCh != nil {
		s.mu.Unlock()
		return
	}
	s.stopCh = make(chan struct{})
	s.startedAt = time.Now().UTC()
	stop := s.stopCh
	s.mu.Unlock()
	if recoveryGate == nil {
		s.recoverInterruptedJobs()
	} else {
		go func() {
			select {
			case <-recoveryGate:
				s.recoverInterruptedJobs()
			case <-stop:
			}
		}()
	}
	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				s.runDueJobs()
				s.dispatchUrgentIssues()
			}
		}
	}()
}

// Stop ends the ticker; a job already executing runs to completion.
func (s *Service) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopCh == nil || s.stopped {
		return
	}
	s.stopped = true
	close(s.stopCh)
}

func (s *Service) recoverInterruptedJobs() {
	for _, job := range s.repo.ScheduleJobs() {
		if job.LastStatus != "running" {
			continue
		}
		job.LastStatus = "failed"
		job.LastError = interruptedReason
		log.Printf("schedule job %s trace=%s: %s", job.ID, job.LastTraceID, interruptedReason)
		s.saveResult(job)
	}
	// Executions started before this process cannot still be running here;
	// executions this process already started are left alone.
	s.mu.Lock()
	cutoff := s.startedAt
	s.mu.Unlock()
	if cutoff.IsZero() {
		cutoff = time.Now().UTC()
	}
	if err := s.repo.FailRunningScheduleJobExecutions(cutoff, interruptedReason); err != nil {
		log.Printf("schedule executions recover: %v", err)
	}
}
func (s *Service) runDueJobs() {
	s.runDueJobsAt(time.Now().UTC())
}

func (s *Service) runDueJobsAt(now time.Time) {
	for _, job := range s.repo.ScheduleJobs() {
		claimed, err := s.claimJob(job.ID, now)
		if errors.Is(err, ErrAlreadyRunning) || errors.Is(err, errNotDue) {
			continue
		}
		if err != nil {
			log.Printf("schedule job %s: %v", job.ID, err)
			continue
		}
		s.executeAsync(claimed, "timer")
	}
}

func jobDue(job domain.ScheduleJob, now time.Time) bool {
	if job.LastStatus == "running" {
		return false
	}
	next, ok := NextRunAt(job)
	return ok && !next.After(now)
}

// NextRunAt reports when the timer next starts job. The period is counted
// from the later of the last run and when the job was switched on (its
// creation for jobs saved before EnabledAt existed), so saving a new job or
// re-enabling a stopped one waits a full period instead of running on the
// next poll; use RunNow / Save and run now to run at once. A restart does not
// change the anchor, so it starts nothing early. ok is false for a disabled
// job or an invalid cron.
func NextRunAt(job domain.ScheduleJob) (next time.Time, ok bool) {
	if !job.Enabled {
		return time.Time{}, false
	}
	anchor := job.LastRunAt
	if job.EnabledAt.After(anchor) {
		anchor = job.EnabledAt
	}
	if anchor.IsZero() {
		anchor = job.CreatedAt
	}
	if anchor.IsZero() {
		// No timestamps at all (never stored): due now, as before.
		return time.Time{}, true
	}
	if cron := strings.TrimSpace(job.Cron); cron != "" {
		// A cron job that has never run first fires at its first scheduled
		// occurrence after creation, not on the next 15s tick.
		next, err := cronexpr.Next(cron, anchor)
		return next, err == nil
	}
	interval := time.Duration(job.IntervalSec) * time.Second
	if interval < 30*time.Second {
		interval = 30 * time.Second
	}
	return anchor.Add(interval), true
}

func (s *Service) RunJob(id string) (domain.ScheduleJob, error) {
	return s.runJob(id, "timer")
}
func (s *Service) RunNow(id string) (domain.ScheduleJob, error) {
	return s.runJob(id, "manual_run")
}

// StartNow claims the job, persists lastStatus=running, and continues in the
// background. Closing the HTTP client does not cancel the run. For AI jobs it
// waits briefly for the new conversation to be recorded so the caller can jump
// straight to the live session without polling.
func (s *Service) StartNow(id string) (domain.ScheduleJob, error) {
	job, err := s.claim(id)
	if err != nil {
		return job, err
	}
	var opened chan string
	var done chan struct{}
	if job.SkipDispatch && s.assistantRun != nil {
		opened = make(chan string, 1)
		done = make(chan struct{})
	}
	s.executeAsyncWithNotify(job, "manual_run", opened, done)
	if opened != nil {
		timer := time.NewTimer(1500 * time.Millisecond)
		defer timer.Stop()
		select {
		case sessionID := <-opened:
			if sessionID != "" {
				job.LastSessionID = sessionID
				if job.UsesFixedSession() {
					job.FixedSessionID = sessionID
				}
			}
		case <-done:
			if stored, ok := s.repo.ScheduleJob(id); ok {
				job = stored
			}
		case <-timer.C:
		}
	}
	return job, nil
}

func (s *Service) executeAsync(job domain.ScheduleJob, triggerOrigin string) {
	s.executeAsyncWithNotify(job, triggerOrigin, nil, nil)
}

func (s *Service) executeAsyncWithNotify(job domain.ScheduleJob, triggerOrigin string, opened chan<- string, done chan struct{}) {
	go func() {
		defer s.release(job.ID)
		if done != nil {
			defer close(done)
		}
		if _, execErr := s.executeWithOpened(job, triggerOrigin, opened); execErr != nil {
			log.Printf("schedule job %s trace=%s: %v", job.ID, job.LastTraceID, execErr)
		}
	}()
}

func (s *Service) runJob(id, triggerOrigin string) (domain.ScheduleJob, error) {
	job, err := s.claim(id)
	if err != nil {
		return job, err
	}
	defer s.release(job.ID)
	return s.execute(job, triggerOrigin)
}

func (s *Service) claim(id string) (domain.ScheduleJob, error) {
	return s.claimJob(id, time.Time{})
}

func (s *Service) claimJob(id string, dueAt time.Time) (domain.ScheduleJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job, ok := s.repo.ScheduleJob(id)
	if !ok {
		return domain.ScheduleJob{}, fmt.Errorf("schedule job not found")
	}
	if s.running[id] || job.LastStatus == "running" {
		return job, ErrAlreadyRunning
	}
	if !dueAt.IsZero() {
		candidate := job
		// Cron occurrences while this job runs are dropped, not queued.
		// Use completion as the lower bound without changing LastRunAt,
		// which continues to describe the actual execution shown in the UI.
		if finished := s.lastFinishedAt[id]; strings.TrimSpace(job.Cron) != "" && finished.After(candidate.LastRunAt) {
			candidate.LastRunAt = finished
		}
		if !jobDue(candidate, dueAt) {
			return job, errNotDue
		}
	}
	s.running[id] = true
	job.LastRunAt = time.Now().UTC()
	job.LastStatus = "running"
	job.LastError = ""
	job.LastDispatched = 0
	job.LastPulled = 0
	job.LastAssistantMessage = ""
	job.NotificationResult = ""
	job.LastSessionID = ""
	job.LastTraceID = domain.NewTraceID()
	return s.saveResult(job), nil
}

func (s *Service) release(id string) {
	s.mu.Lock()
	delete(s.running, id)
	s.lastFinishedAt[id] = time.Now().UTC()
	s.mu.Unlock()
}

// execute runs a claimed job and records it as one ScheduleJobExecution.
func (s *Service) execute(job domain.ScheduleJob, triggerOrigin string) (domain.ScheduleJob, error) {
	return s.executeWithOpened(job, triggerOrigin, nil)
}

func (s *Service) executeWithOpened(job domain.ScheduleJob, triggerOrigin string, opened chan<- string) (domain.ScheduleJob, error) {
	exec := s.beginExecution(job, triggerOrigin)
	return s.executeJob(job, triggerOrigin, exec, opened)
}

func (s *Service) executeJob(job domain.ScheduleJob, triggerOrigin string, exec *domain.ScheduleJobExecution, opened chan<- string) (domain.ScheduleJob, error) {
	// finish records the outcome computed here: saveResult may return a newer
	// stored state when the job was edited or re-run meanwhile.
	finish := func(result domain.ScheduleJob, err error) (domain.ScheduleJob, error) {
		s.finishExecution(exec, result)
		return s.saveResult(result), err
	}
	if (s.assistant != nil || s.assistantRun != nil) && (strings.TrimSpace(job.AssistantPrompt) != "" || job.SharedTaskID != "") {
		run, prepErr := s.runAssistant(job, exec, opened)
		msg, sessionID := run.Message, run.SessionID
		if sessionID == "" && exec != nil {
			sessionID = exec.SessionID
		}
		if exec != nil {
			exec.RecordUsage(run.Model, run.Usage)
		}
		job.LastSessionID = sessionID
		if sessionID != "" && job.UsesFixedSession() {
			job.FixedSessionID = sessionID
		}
		job.NotificationResult = domain.NotificationText(msg, 18000)
		_, plain, _ := domain.ParseNotificationResult(msg)
		job.LastAssistantMessage = domain.NotificationText(plain, 1200)
		if prepErr != nil {
			job.LastStatus = "failed"
			job.LastError = prepErr.Error()
			job.LastPulled = 0
			job.Blockers = nil
			job.DependencyWaitingTotal = 0
			return finish(job, prepErr)
		}
	}
	if !job.DispatchesSOP() {
		job.LastPulled = 0
		job.LastDispatched = 0
		job.LastStatus = "success"
		job.LastError = ""
		job.Blockers = nil
		job.DependencyWaitingTotal = 0
		return finish(job, nil)
	}
	s.dispatchMu.Lock()
	defer s.dispatchMu.Unlock()
	matched := s.matchingIssues(job)
	job.LastPulled = len(matched)
	scan, plan, blocked, dispatched, err := s.dispatchMatched(job, matched, triggerOrigin, exec)
	if err != nil {
		job.LastStatus = "failed"
		job.LastError = err.Error()
		job.LastDispatched = dispatched
		job.Blockers = nil
		job.DependencyWaitingTotal = 0
		return finish(job, err)
	}
	job.LastDispatched = dispatched
	dependencyBlockers := capDependencyBlockers(append(plan.dependencyBlockers(job), plan.epicSkipped...))
	job.DependencyWaitingTotal = len(scan.waiting) + len(plan.epicSkipped)
	// Waiting for unfinished prerequisites is normal: only baseline blockers
	// make the job wait, and only they explain LastError.
	if len(blocked) > 0 {
		job.LastStatus = "waiting"
		job.LastError = joinBlockReasons(blocked)
		job.Blockers = mergeBlockers(job.Blockers, blocked, time.Now().UTC(), dependencyBlockers...)
		return finish(job, nil)
	}
	job.LastStatus = "success"
	job.LastError = ""
	if len(dependencyBlockers) > 0 {
		job.Blockers = mergeBlockers(job.Blockers, nil, time.Now().UTC(), dependencyBlockers...)
	} else {
		job.Blockers = nil
	}
	return finish(job, nil)
}

// dispatchMatched plans and dispatches the matched issues of one execution;
// the caller holds dispatchMu. Urgent items (domain.Preempting) go first and
// are not counted against maxDispatch. err is a guard or dispatch failure
// that fails the execution; dispatched counts every run started before it.
func (s *Service) dispatchMatched(job domain.ScheduleJob, matched []domain.Issue, triggerOrigin string, exec *domain.ScheduleJobExecution) (scan issueScan, plan *dispatchPlan, blocked map[string]domain.ScheduleJobBlocker, dispatched int, err error) {
	scan = s.scanIssues(job, matched)
	plan = s.planDispatchOrder(job, scan)
	blocked = map[string]domain.ScheduleJobBlocker{}
	if s.guard != nil && len(plan.items) > 0 {
		blocked, err = s.guard(job, plan.issues())
		if err != nil {
			return scan, plan, nil, 0, err
		}
	}
	exempt := s.baselineExemptIDs(plan.issues())
	lang := locale.Language(job.Language)
	counted := 0
	limit := job.DispatchLimit()
	for _, item := range plan.items {
		if counted >= limit && !item.preempting() {
			if !item.promoted() {
				break
			}
			plan.markStuck(item, lang.Text("本次执行已达到单次最多触发数（maxDispatch）", "maxDispatch reached in this execution"))
			continue
		}
		if !exempt[item.issue.ID] && issueBlocked(s.repo, item.issue, blocked) {
			if item.promoted() {
				plan.markStuck(item, lang.Text("仓库基线冲突，暂停自动触发", "repository baseline is blocked"))
			}
			continue
		}
		if exempt[item.issue.ID] || issueSelectsTargetBranch(s.repo, item.issue) {
			// The baseline guard skips epic children and repositories the
			// issue selected an MR target branch for, so it no longer turns a
			// missing responsible user into a blocker for them; skip such an
			// issue here instead of letting its dispatch error fail the job.
			if _, responsibleErr := s.repo.ResponsibleUser(item.issue); responsibleErr != nil {
				if item.promoted() {
					plan.markStuck(item, responsibleErr.Error())
				}
				plan.markEpicSkipped(issueSkippedBlocker(item.issue, responsibleErr))
				continue
			}
		}
		runID, dispatchErr := s.dispatchIssue(job, item.issue, triggerOrigin)
		if dispatchErr != nil {
			if skippableDispatchError(dispatchErr) {
				if item.promoted() {
					plan.markStuck(item, dispatchErr.Error())
				}
				if epicDispatchRefusal(dispatchErr) {
					plan.markEpicSkipped(s.epicSkippedBlocker(item.issue, dispatchErr))
				} else if targetBranchDispatchRefusal(dispatchErr) {
					// Only this issue waits for its MR target branch or
					// work branch to change: report why it did not run.
					plan.markEpicSkipped(issueSkippedBlocker(item.issue, dispatchErr))
				}
				continue
			}
			return scan, plan, blocked, dispatched, dispatchErr
		}
		if item.rerun {
			log.Printf("schedule job %s trace=%s: reran deferred LOOP of issue %s run=%s", job.ID, job.LastTraceID, item.issue.ID, runID)
		}
		if item.promoted() {
			log.Printf("schedule job %s trace=%s: promoted prerequisite issue %s run=%s", job.ID, job.LastTraceID, item.issue.ID, runID)
			plan.markPromoted(item, runID)
			s.recordPromotionOperations(job, item, runID)
		}
		if exec != nil {
			exec.Runs = append(exec.Runs, domain.ScheduleJobExecutionRun{IssueID: item.issue.ID, IssueTitle: item.issue.Title, RunID: runID})
		}
		dispatched++
		if !item.preempting() {
			counted++
		}
	}
	return scan, plan, blocked, dispatched, nil
}

func (s *Service) runAssistant(job domain.ScheduleJob, exec *domain.ScheduleJobExecution, opened chan<- string) (AssistantRunResult, error) {
	if s.assistantRun != nil {
		return s.assistantRun(job, func(sessionID string) {
			s.recordOpenedSession(job, exec, sessionID)
			if opened != nil && sessionID != "" {
				select {
				case opened <- sessionID:
				default:
				}
			}
		})
	}
	msg, err := s.assistant(job)
	return AssistantRunResult{Message: msg}, err
}

// recordOpenedSession stores the conversation while the prompt still runs,
// so a run cut short (a restart, a crash) keeps a link to what it did.
func (s *Service) recordOpenedSession(job domain.ScheduleJob, exec *domain.ScheduleJobExecution, sessionID string) {
	if sessionID == "" {
		return
	}
	if exec != nil && exec.SessionID != sessionID {
		exec.SessionID = sessionID
		if err := s.repo.PutScheduleJobExecution(*exec); err != nil {
			log.Printf("schedule job %s trace=%s: record session: %v", job.ID, exec.TraceID, err)
		}
	}
	if err := s.repo.SaveScheduleJobRunSession(job.ID, job.LastRunAt, sessionID); err != nil {
		log.Printf("schedule job %s trace=%s: record session: %v", job.ID, job.LastTraceID, err)
	}
}

func (s *Service) dispatchIssue(job domain.ScheduleJob, issue domain.Issue, triggerOrigin string) (string, error) {
	if s.runDispatch != nil {
		return s.runDispatch(job, issue, triggerOrigin)
	}
	if s.dispatch == nil {
		return "", fmt.Errorf("schedule dispatcher is not configured")
	}
	return "", s.dispatch(job, issue, triggerOrigin)
}

// beginExecution records the claimed job as a running execution. The trace
// comes from the claim; a job executed without one gets a fresh trace.
func (s *Service) beginExecution(job domain.ScheduleJob, triggerOrigin string) *domain.ScheduleJobExecution {
	traceID := job.LastTraceID
	if traceID == "" {
		traceID = domain.NewTraceID()
	}
	started := job.LastRunAt
	if started.IsZero() {
		started = time.Now().UTC()
	}
	exec := &domain.ScheduleJobExecution{
		ID:            domain.ScheduleJobExecutionID(traceID),
		JobID:         job.ID,
		JobName:       job.Name,
		JobKind:       domain.ScheduleJobKind(job),
		ProjectID:     job.ProjectID,
		TraceID:       traceID,
		TriggerOrigin: triggerOrigin,
		Status:        "running",
		StartedAt:     started,
	}
	if err := s.repo.PutScheduleJobExecution(*exec); err != nil {
		log.Printf("schedule job %s trace=%s: record execution: %v", job.ID, traceID, err)
	}
	return exec
}

func (s *Service) finishExecution(exec *domain.ScheduleJobExecution, result domain.ScheduleJob) {
	if exec == nil {
		return
	}
	finished := time.Now().UTC()
	exec.Status = result.LastStatus
	exec.Error = result.LastError
	exec.Pulled = result.LastPulled
	exec.Dispatched = result.LastDispatched
	exec.AssistantMessage = result.LastAssistantMessage
	exec.SessionID = result.LastSessionID
	exec.Blockers = result.Blockers
	exec.DependencyWaitingTotal = result.DependencyWaitingTotal
	exec.FinishedAt = &finished
	if !exec.StartedAt.IsZero() {
		exec.DurationMs = finished.Sub(exec.StartedAt).Milliseconds()
	}
	if err := s.repo.PutScheduleJobExecution(*exec); err != nil {
		log.Printf("schedule job %s trace=%s: record execution: %v", exec.JobID, exec.TraceID, err)
	}
}

// eligibleIssues keeps the matched issues the job may dispatch: a workflow
// resolves for them, they are neither locked, closed, finished nor ignored by
// automation, no prerequisite is still unfinished, and they have no task yet,
// or their LOOP was deferred and repo.DeferredRerunReady accepts the rerun
// now. reruns marks the latter; the dispatcher (dispatchScheduledRun) starts
// them as the rerun of the deferral. An issue whose LOOP was deferred and
// still waits for a prerequisite is skipped like any issue with a task.
func (s *Service) eligibleIssues(job domain.ScheduleJob, matched []domain.Issue) (eligible []domain.Issue, reruns map[string]bool) {
	scan := s.scanIssues(job, matched)
	return scan.eligible, scan.reruns
}

// issueScan is what one execution found among the matched issues.
type issueScan struct {
	eligible []domain.Issue
	reruns   map[string]bool
	// waiting are the issues that passed every other check but still wait
	// for unfinished prerequisites, in matched order: issues without a task,
	// and issues whose newest task is a deferred LOOP (waitingRerun).
	waiting      []waitingIssue
	waitingRerun map[string]bool
	// projects holds every requirement of each project the scan looked at,
	// fetched once per execution and reused by planDispatchOrder.
	projects projectIssues
}

// projectIssues caches repo.ProjectIssues per project for one execution, so
// resolving prerequisites of many issues fetches each project only once.
type projectIssues struct {
	repo *repo.Store
	byID map[string][]domain.Issue
}

func (p *projectIssues) get(projectID string) []domain.Issue {
	if issues, ok := p.byID[projectID]; ok {
		return issues
	}
	if p.byID == nil {
		p.byID = map[string][]domain.Issue{}
	}
	issues := p.repo.ProjectIssues(projectID)
	p.byID[projectID] = issues
	return issues
}

// unmet lists the unfinished prerequisites issue still waits for, resolved
// against the cached requirements of its project.
func (p *projectIssues) unmet(issue domain.Issue) []domain.IssuePrerequisite {
	return domain.UnmetIssuePrerequisites(issue, p.get(issue.ProjectID))
}

type waitingIssue struct {
	issue domain.Issue
	unmet []domain.IssuePrerequisite
}

// scanIssues splits the matched issues into the ones eligibleIssues keeps and
// the ones waiting for prerequisites.
func (s *Service) scanIssues(job domain.ScheduleJob, matched []domain.Issue) issueScan {
	scan := issueScan{reruns: map[string]bool{}, waitingRerun: map[string]bool{}, projects: projectIssues{repo: s.repo, byID: map[string][]domain.Issue{}}}
	for _, issue := range matched {
		if job.ResolveWorkflow(issue) == "" {
			continue
		}
		if issue.DeliveryLocked() || issue.GongfengClosed() || issue.Status == "done" || issue.Status == "closed" || issue.Status == "cancelled" || issue.AutomationState == "ignored" {
			continue
		}
		if s.repo.IssueHasTask(issue.ID) {
			// The scheduler only asks the repository rule; it never reads
			// task statuses itself.
			if _, ok := s.repo.DeferredRerunReady(issue); ok {
				scan.reruns[issue.ID] = true
				scan.eligible = append(scan.eligible, issue)
				continue
			}
			unmet := scan.projects.unmet(issue)
			if len(unmet) == 0 || !s.latestTaskDeferred(issue) {
				continue
			}
			scan.waitingRerun[issue.ID] = true
			scan.waiting = append(scan.waiting, waitingIssue{issue: issue, unmet: unmet})
			continue
		}
		if unmet := scan.projects.unmet(issue); len(unmet) > 0 {
			scan.waiting = append(scan.waiting, waitingIssue{issue: issue, unmet: unmet})
			continue
		}
		scan.eligible = append(scan.eligible, issue)
	}
	return scan
}

// latestTaskDeferred reports whether the newest task of issue is a deferred
// LOOP below the deferral cap, i.e. it reruns once its prerequisites finish.
func (s *Service) latestTaskDeferred(issue domain.Issue) bool {
	tasks := s.repo.IssueTasks(issue.ID)
	_, count := repo.DeferredTaskStreak(tasks, s.repo.SettledTaskStatus(tasks))
	return count > 0 && count < domain.MaxIssueDeferrals
}

func dependencyBlocker(job domain.ScheduleJob, issue domain.Issue, unmet []domain.IssuePrerequisite) domain.ScheduleJobBlocker {
	return domain.ScheduleJobBlocker{
		Kind:          domain.ScheduleBlockerDependency,
		IssueID:       issue.ID,
		IssueNumber:   issue.Number,
		IssueTitle:    issue.Title,
		Prerequisites: unmet,
		Reason:        domain.IssuePrerequisitesBlockedReason(unmet, locale.Language(job.Language)),
	}
}

// capDependencyBlockers orders dependency blockers by issue number and keeps
// at most domain.MaxScheduleDependencyBlockers so the job payload stays small.
func capDependencyBlockers(waiting []domain.ScheduleJobBlocker) []domain.ScheduleJobBlocker {
	out := append([]domain.ScheduleJobBlocker(nil), waiting...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].IssueNumber != out[j].IssueNumber {
			return out[i].IssueNumber < out[j].IssueNumber
		}
		return out[i].IssueID < out[j].IssueID
	})
	if len(out) > domain.MaxScheduleDependencyBlockers {
		out = out[:domain.MaxScheduleDependencyBlockers]
	}
	return out
}

// skippableDispatchError reports a dispatch refusal the job skips instead of
// failing: the issue already ran (e.g. automatic start reran a deferred LOOP
// between eligibleIssues and dispatch), its clarification is not met, or it is
// an epic child whose parent epic branch cannot receive it. The
// dispatcher lives in httpapi, so its conflict messages are matched here.
func skippableDispatchError(err error) bool {
	msg := err.Error()
	for _, marker := range []string{
		"已经跑过", "already ran",
		"has already gone through LOOP", "has already been run", "has already been rerun",
		"澄清未达标", "clarification not met",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return epicDispatchRefusal(err) || targetBranchDispatchRefusal(err)
}

// targetBranchWorkConflictMarker identifies the dispatch refusal of an issue
// whose work branch (selected, or pushed by a deferred run) is its MR target
// branch (internal/httpapi issueTargetBranchWorkConflict): only that issue
// waits for a fix, and the job reports it as skipped.
const targetBranchWorkConflictMarker = "is the issue's MR target branch"

// IsTargetBranchDispatchRefusal reports whether err is the dispatch refusal
// of an issue whose work branch is its MR target branch, which a scheduled job
// skips and reports instead of failing. The dispatcher's tests check its
// refusal against it.
func IsTargetBranchDispatchRefusal(err error) bool { return targetBranchDispatchRefusal(err) }

// targetBranchDispatchRefusal reports a dispatch refused because the issue's
// work branch is its own MR target branch.
func targetBranchDispatchRefusal(err error) bool {
	return err != nil && strings.Contains(err.Error(), targetBranchWorkConflictMarker)
}

// epicDispatchMarkers identify the refusals of an epic child
// (internal/httpapi/dispatch_epic.go): the child waits until its parent epic
// is fixed; other issues still dispatch.
var epicDispatchMarkers = []string{
	"has no epic branch for repository", "as its epic branch for repository",
	"its epic branch no longer receives child merge requests", "is the parent's epic branch",
	// A nested (middle) epic whose parent is finished, or whose parent was
	// deleted while it keeps an epic branch cut from that parent's branch.
	"no longer receives merge requests from this nested epic", "cut from the former parent's epic branch",
	// A nested epic without an epic branch of its own: a save records it.
	"records no epic branch of its own for repository",
	// An issue that gained children while its LOOP was deferred: the rerun
	// would leave its epic branch for the deferred work branch.
	"its deferred rerun would leave out the children's merged work",
}

// IsEpicDispatchRefusal reports whether err is a dispatch refusal of an epic
// child or nested epic that a scheduled job skips instead of failing. The
// dispatcher's tests check every refusal it returns against it.
func IsEpicDispatchRefusal(err error) bool { return err != nil && epicDispatchRefusal(err) }

// epicDispatchRefusal reports a dispatch refused because the issue is an epic
// child its parent's epic branch cannot receive.
func epicDispatchRefusal(err error) bool {
	msg := err.Error()
	for _, marker := range epicDispatchMarkers {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// epicSkippedBlocker reports an epic child the job skipped, so the job shows
// why it did not run: the parent is listed as stuck with the refusal. It is a
// dependency blocker because the child waits for its parent epic to be fixed.
func (s *Service) epicSkippedBlocker(issue domain.Issue, err error) domain.ScheduleJobBlocker {
	blocker := issueSkippedBlocker(issue, err)
	if parentID := strings.TrimSpace(issue.ParentID); parentID != "" {
		stuck := domain.ScheduleBlockerStuck{IssueID: parentID, Reason: err.Error()}
		if parent, ok := s.repo.Issue(parentID); ok {
			stuck.IssueNumber = parent.Number
		}
		blocker.Stuck = []domain.ScheduleBlockerStuck{stuck}
	}
	return blocker
}

// issueSkippedBlocker reports an issue the job skipped because of err.
func issueSkippedBlocker(issue domain.Issue, err error) domain.ScheduleJobBlocker {
	return domain.ScheduleJobBlocker{
		Kind:        domain.ScheduleBlockerDependency,
		IssueID:     issue.ID,
		IssueNumber: issue.Number,
		IssueTitle:  issue.Title,
		Reason:      err.Error(),
	}
}

// baselineExemptIDs asks the exempt hook once for the issues of an execution.
func (s *Service) baselineExemptIDs(issues []domain.Issue) map[string]bool {
	if s.baselineExempt == nil || len(issues) == 0 {
		return nil
	}
	return s.baselineExempt(issues)
}

// issueSelectsTargetBranch reports whether the issue selected an MR target
// branch for one of its repositories; the baseline guard skips those
// repositories, so it does not check the issue's responsible user there.
func issueSelectsTargetBranch(st *repo.Store, issue domain.Issue) bool {
	for _, repoID := range issueRepositoryIDs(st, issue) {
		if issue.TargetBranchForRepository(repoID) != "" {
			return true
		}
	}
	return false
}

// issueBlocked reports whether the issue must wait: a multi-repository issue
// waits when any of its repositories has an integration blocker.
func issueBlocked(st *repo.Store, issue domain.Issue, blocked map[string]domain.ScheduleJobBlocker) bool {
	for _, repoID := range issueRepositoryIDs(st, issue) {
		// A repository the issue selected an MR target branch for does not
		// run on its integration baseline, so that baseline cannot block it.
		if issue.TargetBranchForRepository(repoID) != "" {
			continue
		}
		if _, ok := blocked[repoID]; ok {
			return true
		}
	}
	return false
}

// issueRepositoryIDs lists every repository a scheduled issue touches:
// the bound repositories first, then the project default as fallback.
func issueRepositoryIDs(st *repo.Store, issue domain.Issue) []string {
	if ids := issue.EffectiveRepositoryIDs(); len(ids) > 0 {
		return ids
	}
	if p, ok := st.Project(issue.ProjectID); ok {
		if id := strings.TrimSpace(p.DefaultRepositoryID); id != "" {
			return []string{id}
		}
	}
	return nil
}

func joinBlockReasons(blocked map[string]domain.ScheduleJobBlocker) string {
	seen := map[string]bool{}
	var parts []string
	for _, blocker := range blocked {
		reason := strings.TrimSpace(blocker.Reason)
		if reason == "" || seen[reason] {
			continue
		}
		seen[reason] = true
		parts = append(parts, reason)
	}
	return strings.Join(parts, "; ")
}

// mergeBlockers merges freshly reported blockers into the job's blocker list:
// baseline blockers keyed by repository, sorted by repository, then the
// dependency blockers in the given order keyed by issue. Blockers that were
// already reported keep their original Since timestamp so the UI can show how
// long automatic dispatch has been paused.
func mergeBlockers(prev []domain.ScheduleJobBlocker, blocked map[string]domain.ScheduleJobBlocker, now time.Time, dependencies ...domain.ScheduleJobBlocker) []domain.ScheduleJobBlocker {
	since := map[string]time.Time{}
	for _, b := range prev {
		if key := blockerKey(b); key != "" && !b.Since.IsZero() {
			since[key] = b.Since
		}
	}
	stamp := func(b domain.ScheduleJobBlocker) domain.ScheduleJobBlocker {
		if t, ok := since[blockerKey(b)]; ok {
			b.Since = t
		} else {
			b.Since = now
		}
		return b
	}
	out := make([]domain.ScheduleJobBlocker, 0, len(blocked)+len(dependencies))
	for repoID, b := range blocked {
		if b.RepositoryID == "" {
			b.RepositoryID = repoID
		}
		out = append(out, stamp(b))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RepositoryID < out[j].RepositoryID })
	for _, b := range dependencies {
		b.Kind = domain.ScheduleBlockerDependency
		out = append(out, stamp(b))
	}
	return out
}

// blockerKey identifies a blocker across executions: kind plus repository for
// baseline blockers (an empty kind is baseline), kind plus issue for
// dependency blockers.
func blockerKey(b domain.ScheduleJobBlocker) string {
	if b.IsDependency() {
		if b.IssueID == "" {
			return ""
		}
		return domain.ScheduleBlockerDependency + ":" + b.IssueID
	}
	if b.RepositoryID == "" {
		return ""
	}
	return domain.ScheduleBlockerBaseline + ":" + b.RepositoryID
}

func (s *Service) matchingIssues(job domain.ScheduleJob) []domain.Issue {
	var out []domain.Issue
	for _, issue := range s.repo.Issues() {
		if job.ProjectID != "" && issue.ProjectID != job.ProjectID {
			continue
		}
		if !job.MatchesIssueStatus(issue.Status) {
			continue
		}
		if !job.MatchesIssueSource(issue.Source) {
			continue
		}
		out = append(out, issue)
	}
	return out
}
func (s *Service) saveResult(result domain.ScheduleJob) domain.ScheduleJob {
	var err error
	if result.LastStatus == "running" {
		err = s.repo.PutScheduleJob(result)
	} else {
		err = s.repo.SaveScheduleJobResult(result)
	}
	if err != nil {
		log.Printf("schedule job %s trace=%s: save %s result: %v", result.ID, result.LastTraceID, result.LastStatus, err)
	}
	stored, ok := s.repo.ScheduleJob(result.ID)
	if ok {
		return stored
	}
	return result
}
