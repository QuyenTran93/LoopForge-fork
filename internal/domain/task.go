package domain

import "time"

type Task struct {
	ID            string            `json:"id"`
	IssueID       string            `json:"issueId"`
	AgentID       string            `json:"agentId"`
	WorkflowID    string            `json:"workflowId"`
	RunID         string            `json:"runId"`
	Status        string            `json:"status"`                 // queued, dispatched, running, completed, failed, cancelled, deferred
	DispatchMode  string            `json:"dispatchMode,omitempty"` // primary, scheduled, rerun
	ScheduleJobID string            `json:"scheduleJobId,omitempty"`
	TriggerOrigin string            `json:"triggerOrigin,omitempty"` // manual, timer, manual_run
	Repository    RepositoryContext `json:"repository,omitempty"`
	CreatedAt     time.Time         `json:"createdAt"`
	UpdatedAt     time.Time         `json:"updatedAt"`
}

// TaskStatusDeferred marks a task whose run ended cancelled with a
// Run.Deferral: the LOOP waits for other requirements and reruns once they are
// done. It is never produced by a manual cancel, an error or a fail decision.
const TaskStatusDeferred = "deferred"

// MaxIssueDeferrals bounds consecutive deferred tasks of one requirement. The
// deferral that would reach it is downgraded to a human decision, so a LOOP can
// never defer and rerun forever.
const MaxIssueDeferrals = 3
