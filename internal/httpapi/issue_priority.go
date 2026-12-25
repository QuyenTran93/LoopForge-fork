package httpapi

import (
	"log"

	"agentflow/internal/domain"
)

// applyIssuePriority makes a saved priority take effect at once: live runs of
// the issue move in the admission queues (and may preempt), and a newly
// urgent issue is dispatched without waiting for its trigger job's period.
// The worker's claim pass and the scheduler's urgent pass apply the same
// change within seconds for every other write path (MCP, tracker sync, ...).
func (h issuesHandlers) applyIssuePriority(before domain.Issue, existed bool, after domain.Issue) {
	if existed && before.PriorityRank() == after.PriorityRank() {
		return
	}
	if existed && h.engine != nil {
		if _, err := h.engine.ReprioritizeIssue(after); err != nil {
			log.Printf("reprioritize issue %s: %v", after.ID, err)
		}
	}
	if !domain.Preempting(after.PriorityRank()) {
		return
	}
	if h.urgentDispatch != nil {
		h.urgentDispatch()
	} else if h.schedule != nil {
		h.schedule.DispatchUrgentNow()
	}
}
