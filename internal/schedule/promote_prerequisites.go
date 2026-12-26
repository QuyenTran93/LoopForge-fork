package schedule

import (
	"fmt"
	"log"
	"sort"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/locale"
)

// plannedDispatch is one issue an execution tries to dispatch, in order.
type plannedDispatch struct {
	issue domain.Issue
	// rerun marks the rerun of a deferred LOOP.
	rerun bool
	// waiters are the waiting issues this prerequisite is promoted for, in
	// the order they were planned. Empty for an issue the job matched.
	waiters []issueRef
	// rank is the highest priority rank of the issue and its waiters: a
	// prerequisite of an urgent requirement is urgent too.
	rank int
}

// preempting reports whether the item is urgent; urgent items are ordered
// first and are not counted against maxDispatch.
func (p plannedDispatch) preempting() bool { return domain.Preempting(p.rank) }

type issueRef struct {
	id     string
	number int
}

// promoted reports whether the issue is dispatched as a prerequisite of
// waiting issues rather than because the job matched it.
func (p plannedDispatch) promoted() bool {
	return len(p.waiters) > 0
}

// dispatchPlan is the dispatch order of one execution and what it reports on
// the dependency blockers of the waiting issues.
type dispatchPlan struct {
	items        []plannedDispatch
	waiting      []waitingIssue
	waitingRerun map[string]bool
	promoted     map[string][]domain.ScheduleBlockerPromotion
	stuck        map[string][]domain.ScheduleBlockerStuck
	// epicSkipped are the dependency blockers of epic children the dispatcher
	// refused in this execution (see epicSkippedBlocker).
	epicSkipped []domain.ScheduleJobBlocker
}

// markEpicSkipped records an epic child the job skipped, once per issue.
func (p *dispatchPlan) markEpicSkipped(blocker domain.ScheduleJobBlocker) {
	for _, b := range p.epicSkipped {
		if b.IssueID == blocker.IssueID {
			return
		}
	}
	p.epicSkipped = append(p.epicSkipped, blocker)
}

func (p *dispatchPlan) issues() []domain.Issue {
	out := make([]domain.Issue, 0, len(p.items))
	for _, item := range p.items {
		out = append(out, item.issue)
	}
	return out
}

// markPromoted records that the prerequisite was dispatched as runID on every
// issue waiting for it.
func (p *dispatchPlan) markPromoted(item plannedDispatch, runID string) {
	for _, waiter := range item.waiters {
		p.promoted[waiter.id] = append(p.promoted[waiter.id], domain.ScheduleBlockerPromotion{IssueID: item.issue.ID, IssueNumber: item.issue.Number, RunID: runID})
	}
}

// markStuck records that the prerequisite could not be dispatched, and why,
// on every issue waiting for it.
func (p *dispatchPlan) markStuck(item plannedDispatch, reason string) {
	for _, waiter := range item.waiters {
		p.stuck[waiter.id] = append(p.stuck[waiter.id], domain.ScheduleBlockerStuck{IssueID: item.issue.ID, IssueNumber: item.issue.Number, Reason: reason})
	}
}

// dependencyBlockers builds one dependency blocker per waiting issue, with
// the prerequisites promoted or stuck in this execution.
func (p *dispatchPlan) dependencyBlockers(job domain.ScheduleJob) []domain.ScheduleJobBlocker {
	out := make([]domain.ScheduleJobBlocker, 0, len(p.waiting))
	for _, w := range p.waiting {
		b := dependencyBlocker(job, w.issue, w.unmet)
		b.Promoted = p.promoted[w.issue.ID]
		b.Stuck = p.stuck[w.issue.ID]
		b.Rerun = p.waitingRerun[w.issue.ID]
		out = append(out, b)
	}
	return out
}

// planDispatchOrder orders what one execution dispatches. Without
// job.PromotePrerequisites it is the eligible issues in matched order, as
// before. With it, the prerequisites the waiting issues can start next come
// first: waiting issues by ascending number, the frontier of each
// (domain.PrerequisiteFrontier) deepest first; then the eligible issues. Every
// issue appears once, an eligible issue that is also a prerequisite in the
// first group. The order is then sorted, stably, by priority rank (highest
// first). maxDispatch is applied by the caller to the non-urgent items.
func (s *Service) planDispatchOrder(job domain.ScheduleJob, scan issueScan) *dispatchPlan {
	plan := &dispatchPlan{
		waiting:      scan.waiting,
		waitingRerun: scan.waitingRerun,
		promoted:     map[string][]domain.ScheduleBlockerPromotion{},
		stuck:        map[string][]domain.ScheduleBlockerStuck{},
	}
	index := map[string]int{}
	if job.PromotePrerequisites && len(scan.waiting) > 0 {
		waiting := append([]waitingIssue(nil), scan.waiting...)
		sort.SliceStable(waiting, func(i, j int) bool {
			if waiting[i].issue.Number != waiting[j].issue.Number {
				return waiting[i].issue.Number < waiting[j].issue.Number
			}
			return waiting[i].issue.ID < waiting[j].issue.ID
		})
		checked := map[string]promotability{}
		promotable := func(b domain.Issue) (bool, string) {
			c, ok := checked[b.ID]
			if !ok {
				c = s.promotability(job, b)
				checked[b.ID] = c
			}
			return c.ok, c.reason
		}
		for _, w := range waiting {
			ready, stuck := domain.PrerequisiteFrontier(w.issue, scan.projects.get(w.issue.ProjectID), promotable)
			for _, st := range stuck {
				plan.stuck[w.issue.ID] = append(plan.stuck[w.issue.ID], domain.ScheduleBlockerStuck{IssueID: st.Issue.ID, IssueNumber: st.Issue.Number, Reason: st.Reason})
			}
			waiter := issueRef{id: w.issue.ID, number: w.issue.Number}
			for _, b := range ready {
				if i, ok := index[b.ID]; ok {
					plan.items[i].waiters = append(plan.items[i].waiters, waiter)
					plan.items[i].rank = max(plan.items[i].rank, w.issue.PriorityRank())
					continue
				}
				index[b.ID] = len(plan.items)
				plan.items = append(plan.items, plannedDispatch{issue: b, rerun: checked[b.ID].rerun, waiters: []issueRef{waiter},
					rank: max(b.PriorityRank(), w.issue.PriorityRank())})
			}
		}
	}
	for _, issue := range scan.eligible {
		if _, ok := index[issue.ID]; ok {
			continue
		}
		index[issue.ID] = len(plan.items)
		plan.items = append(plan.items, plannedDispatch{issue: issue, rerun: scan.reruns[issue.ID], rank: issue.PriorityRank()})
	}
	sort.SliceStable(plan.items, func(i, j int) bool { return plan.items[i].rank > plan.items[j].rank })
	return plan
}

type promotability struct {
	ok     bool
	rerun  bool
	reason string
}

// promotability decides whether a job may dispatch prerequisite b ahead of
// the issues waiting for it: b is not blocked, cancelled, ignored by
// automation, without LOOP or otherwise blocked from execution, a workflow
// resolves for it, and it has no task yet, or its deferred LOOP may rerun now
// (repo.DeferredRerunReady). Its status need not match the job's filter.
func (s *Service) promotability(job domain.ScheduleJob, b domain.Issue) promotability {
	lang := locale.Language(job.Language)
	stuck := func(zh, en string) promotability {
		return promotability{reason: lang.Text(zh, en)}
	}
	switch {
	case b.Status == "blocked":
		return stuck("前置需求已阻塞", "prerequisite is blocked")
	case b.Status == "cancelled":
		return stuck("前置需求已取消", domain.FrontierStuckCancelled)
	case b.AutomationState == "ignored":
		return stuck("前置需求已被自动化忽略", "prerequisite is ignored by automation")
	case b.WithoutSOP():
		return stuck("前置需求不使用 LOOP（sopMode=none）", "prerequisite does not use LOOP (sopMode=none)")
	case b.DeliveryLocked() || b.GongfengClosed():
		return stuck("前置需求已锁定或已关闭", "prerequisite is locked or closed")
	}
	if reason := b.ExecutionBlockedReason(); reason != "" {
		return promotability{reason: reason}
	}
	if job.ResolveWorkflow(b) == "" {
		return stuck("前置需求没有可用的 LOOP", "no LOOP resolves for the prerequisite")
	}
	if s.repo.IssueHasTask(b.ID) {
		if _, ok := s.repo.DeferredRerunReady(b); ok {
			return promotability{ok: true, rerun: true}
		}
		return stuck("前置需求已有 LOOP 任务（运行中、失败或等待审批）", "prerequisite already has a LOOP task (running, failed or waiting for approval)")
	}
	return promotability{ok: true}
}

// recordPromotionOperations notes a promoted dispatch on the prerequisite and
// on every issue waiting for it. Called only after a successful dispatch, so
// executions that dispatch nothing write nothing.
func (s *Service) recordPromotionOperations(job domain.ScheduleJob, item plannedDispatch, runID string) {
	lang := locale.Language(job.Language)
	name := strings.TrimSpace(job.Name)
	if name == "" {
		name = job.ID
	}
	var numbers []string
	for _, waiter := range item.waiters {
		numbers = append(numbers, fmt.Sprintf("#%d", waiter.number))
	}
	waiters := strings.Join(numbers, ", ")
	s.appendDispatchOperation(item.issue.ID, lang.Text(
		fmt.Sprintf("定时任务「%s」(%s) 优先运行此需求，因为 %s 正在等待它（run %s）", name, job.ID, waiters, runID),
		fmt.Sprintf("aiSchedule %q (%s) ran this first because %s is waiting for it (run %s)", name, job.ID, waiters, runID),
	))
	for _, waiter := range item.waiters {
		s.appendDispatchOperation(waiter.id, lang.Text(
			fmt.Sprintf("定时任务「%s」(%s) 已运行前置需求 #%d（run %s）", name, job.ID, item.issue.Number, runID),
			fmt.Sprintf("aiSchedule %q (%s) ran prerequisite #%d (run %s)", name, job.ID, item.issue.Number, runID),
		))
	}
}

func (s *Service) appendDispatchOperation(issueID, detail string) {
	if _, err := s.repo.PatchIssue(issueID, func(current *domain.Issue) error {
		current.AppendOperation(domain.IssueOperation{Actor: "LoopForge", Action: "dispatch", Detail: detail})
		return nil
	}); err != nil {
		log.Printf("issue %s: record prerequisite promotion: %v", issueID, err)
	}
}
