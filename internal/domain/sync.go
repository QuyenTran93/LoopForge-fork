package domain

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// SyncConfig holds platform-level external sync settings. TAPD workspace/iteration
// belong on each Project; legacy sync_config TAPD fields are migrated on startup.
type SyncConfig struct {
	PlaybookSeedRev     int       `json:"playbookSeedRev,omitempty"`
	GongfengProjectID   string    `json:"gongfengProjectId"`
	GongfengMCPURL      string    `json:"gongfengMcpUrl"`
	TAPDWorkspaceID     string    `json:"tapdWorkspaceId"`
	TAPDIterationID     string    `json:"tapdIterationId"`
	TAPDMCPURL          string    `json:"tapdMcpUrl"`
	AutoSyncEnabled     bool      `json:"autoSyncEnabled"`
	AutoSyncIntervalSec int       `json:"autoSyncIntervalSec"`
	LastSyncAt          time.Time `json:"lastSyncAt"`
	LastSyncStatus      string    `json:"lastSyncStatus"`
	LastSyncError       string    `json:"lastSyncError,omitempty"`
}

const DefaultIntegrateBranch = "agentflow/integration"

// NormalizeIntegrateBranch trims the configured integrate branch. Empty means
// the repository does not use an integration baseline: scheduled LOOPs skip
// default→integrate align and post-run merge into a shared branch.
func NormalizeIntegrateBranch(name string) string {
	return strings.TrimSpace(name)
}

// ConflictBlock is one conflicted hunk extracted from a failed
// default→integrate merge attempt. Ours carries the integrate-branch side,
// Theirs the default-branch side; both are clipped for UI/prompt use.
type ConflictBlock struct {
	File   string `json:"file"`
	Ours   string `json:"ours,omitempty"`
	Theirs string `json:"theirs,omitempty"`
}

// ScheduleJobBlocker is a structured repo-level blocker on a schedule job
// (baseline conflicts, etc.). Stored with ScheduleJob.Blockers as payload JSON
// for the schedule-job list warning card and the "Handle baseline conflict"
// button that opens the align run.
type ScheduleJobBlocker struct {
	// Kind is ScheduleBlockerBaseline (empty on blockers stored before the
	// field existed) or ScheduleBlockerDependency.
	Kind              string          `json:"kind,omitempty"`
	RepositoryID      string          `json:"repositoryId"`
	RepositoryName    string          `json:"repositoryName,omitempty"`
	IntegrateBranch   string          `json:"integrateBranch,omitempty"`
	DefaultBranch     string          `json:"defaultBranch,omitempty"`
	ConflictFiles     []string        `json:"conflictFiles,omitempty"`
	ConflictBlocks    []ConflictBlock `json:"conflictBlocks,omitempty"`
	Reason            string          `json:"reason"`
	AlignRunID        string          `json:"alignRunId,omitempty"`
	ResponsibleUserID int64           `json:"responsibleUserId,omitempty"`
	Since             time.Time       `json:"since,omitempty"`
	// IssueID, IssueNumber, IssueTitle and Prerequisites describe a
	// dependency blocker: the requirement the job skipped and the unfinished
	// requirements it still waits for.
	IssueID       string              `json:"issueId,omitempty"`
	IssueNumber   int                 `json:"issueNumber,omitempty"`
	IssueTitle    string              `json:"issueTitle,omitempty"`
	Prerequisites []IssuePrerequisite `json:"prerequisites,omitempty"`
	// Promoted lists the prerequisites of a dependency blocker the job
	// dispatched in this execution because the requirement waits for them
	// (ScheduleJob.PromotePrerequisites).
	Promoted []ScheduleBlockerPromotion `json:"promoted,omitempty"`
	// Stuck lists the prerequisites that could start next but the job could
	// not dispatch, with the reason.
	Stuck []ScheduleBlockerStuck `json:"stuck,omitempty"`
	// Rerun is set when the waiting requirement's LOOP was deferred: it runs
	// again once its prerequisites are finished.
	Rerun bool `json:"rerun,omitempty"`
}

// ScheduleBlockerPromotion is a prerequisite a job dispatched ahead of the
// requirement waiting for it.
type ScheduleBlockerPromotion struct {
	IssueID     string `json:"issueId"`
	IssueNumber int    `json:"issueNumber,omitempty"`
	RunID       string `json:"runId,omitempty"`
}

// ScheduleBlockerStuck is a prerequisite a job could not dispatch ahead of
// the requirement waiting for it.
type ScheduleBlockerStuck struct {
	IssueID     string `json:"issueId"`
	IssueNumber int    `json:"issueNumber,omitempty"`
	Reason      string `json:"reason"`
}

const (
	// ScheduleBlockerBaseline is a repository blocker (baseline conflict);
	// blockers stored with an empty Kind are baseline blockers too.
	ScheduleBlockerBaseline = "baseline"
	// ScheduleBlockerDependency is a requirement skipped because a
	// prerequisite or child requirement is unfinished.
	ScheduleBlockerDependency = "dependency"
	// MaxScheduleDependencyBlockers bounds the dependency blockers one
	// execution stores; DependencyWaitingTotal keeps the real count.
	MaxScheduleDependencyBlockers = 50
)

// IsDependency reports whether the blocker is a dependency blocker.
func (b ScheduleJobBlocker) IsDependency() bool {
	return b.Kind == ScheduleBlockerDependency
}

type ScheduleJob struct {
	// Language records the locale in which the schedule was saved.
	Language             string                `json:"language,omitempty"`
	SharedTaskID         string                `json:"sharedTaskId,omitempty"`
	SharedTaskVersion    int                   `json:"sharedTaskVersion,omitempty"`
	ParameterValues      map[string]string     `json:"parameterValues,omitempty"`
	Notifications        []NotificationBinding `json:"notifications,omitempty"`
	NotificationSnapshot []NotificationBinding `json:"notificationSnapshot,omitempty"`
	NotificationResult   string                `json:"notificationResult,omitempty"`
	ID                   string                `json:"id"`
	Name                 string                `json:"name"`
	Enabled              bool                  `json:"enabled"`
	ProjectID            string                `json:"projectId"`
	// Source limits which issues a trigger job starts.
	// Empty means Gongfeng and TAPD (and platform-local issues). "gongfeng" or "tapd" starts only that source.
	Source           string `json:"source,omitempty"`
	TAPDWorkspaceID  string `json:"tapdWorkspaceId,omitempty"`
	TAPDIterationID  string `json:"tapdIterationId,omitempty"`
	WorkflowID       string `json:"workflowId,omitempty"`
	UseIssueWorkflow bool   `json:"useIssueWorkflow,omitempty"`
	SkipDispatch     bool   `json:"skipDispatch,omitempty"`
	// IssueStatuses limits trigger jobs to these local issue statuses.
	// Empty means backlog + todo. AI jobs leave this unused.
	IssueStatuses []string `json:"issueStatuses,omitempty"`
	// MaxDispatch caps successful LOOP dispatches per execution. Zero defaults to 10.
	MaxDispatch int `json:"maxDispatch,omitempty"`
	// PromotePrerequisites lets a trigger job dispatch the unfinished
	// prerequisites of the issues it finds waiting (in topological order,
	// within MaxDispatch), even when they are outside IssueStatuses, e.g.
	// backlog. False (the default and every job saved before the field) never
	// dispatches an issue the job did not match. AI jobs ignore it.
	PromotePrerequisites bool   `json:"promotePrerequisites,omitempty"`
	IntervalSec          int    `json:"intervalSec"`
	Cron                 string `json:"cron,omitempty"`
	AssistantPrompt      string `json:"assistantPrompt,omitempty"`
	// References are project assets selected for an AI scheduled task. The
	// executor resolves them at run time so edits to the referenced assets are
	// reflected on the next run.
	References     []AssistantReference `json:"references,omitempty"`
	AssistantModel string               `json:"assistantModel,omitempty"`
	// TimeoutMinutes bounds one AI execution, including tool calls and LOOP waits.
	// Zero uses the default for jobs saved before this field existed.
	TimeoutMinutes int `json:"timeoutMinutes,omitempty"`
	// SessionMode picks the Studio conversation an AI job runs in: empty opens
	// a new conversation for every execution; "fixed" keeps continuing
	// FixedSessionID.
	SessionMode string `json:"sessionMode,omitempty"`
	// SessionKeep is how many of its newest conversations an AI job that
	// opens a new one per execution keeps: 10, 50 or 100, or -1 for no
	// limit. Zero (jobs saved before the setting) means the default, 50.
	// Ignored in fixed mode.
	SessionKeep int `json:"sessionKeep,omitempty"`
	// FixedSessionID is server-managed: the pinned conversation, set by the
	// first fixed-mode execution and cleared when the mode leaves "fixed".
	FixedSessionID string `json:"fixedSessionId,omitempty"`
	OwnerUserID    int64  `json:"ownerUserId,omitempty"`
	// RunAsUserID is server-managed: the user whose credentials run an AI job,
	// set to whoever last saved it. Zero keeps the legacy project-owner
	// selection. RunAsName is for display.
	RunAsUserID int64     `json:"runAsUserId,omitempty"`
	RunAsName   string    `json:"runAsName,omitempty"`
	LastRunAt   time.Time `json:"lastRunAt,omitempty"`
	// EnabledAt is server-managed: when the job was created enabled or last
	// switched on. The timer counts the first period from it, so saving or
	// re-enabling a job does not start it at once. Jobs saved before the
	// field existed fall back to CreatedAt.
	EnabledAt time.Time `json:"enabledAt,omitempty"`
	// NextRunAt is computed on read (never stored): when the timer next
	// starts the job. Nil when the job is disabled or its cron is invalid.
	NextRunAt            *time.Time `json:"nextRunAt,omitempty"`
	LastStatus           string     `json:"lastStatus,omitempty"` // running, success, failed, waiting
	LastError            string     `json:"lastError,omitempty"`
	LastPulled           int        `json:"lastPulled,omitempty"`
	LastDispatched       int        `json:"lastDispatched,omitempty"`
	LastAssistantMessage string     `json:"lastAssistantMessage,omitempty"`
	// LastTraceID identifies the latest execution (ScheduleJobExecution.TraceID).
	LastTraceID string `json:"lastTraceId,omitempty"`
	// LastSessionID is the Studio conversation of the latest AI execution.
	LastSessionID string `json:"lastSessionId,omitempty"`
	// LastSessionGone is computed on read (never stored) when LastSessionID
	// has been deleted or pruned by retention.
	LastSessionGone bool                 `json:"lastSessionGone,omitempty"`
	Blockers        []ScheduleJobBlocker `json:"blockers,omitempty"`
	// DependencyWaitingTotal is how many requirements the latest execution
	// skipped for unfinished prerequisites; Blockers keeps at most
	// MaxScheduleDependencyBlockers of them.
	DependencyWaitingTotal int       `json:"dependencyWaitingTotal,omitempty"`
	CreatedAt              time.Time `json:"createdAt"`
	UpdatedAt              time.Time `json:"updatedAt"`
}

// ResolveWorkflow picks the LOOP for a scheduled dispatch: the issue's bound
// workflow when UseIssueWorkflow is set and present, otherwise the job default.
func (j ScheduleJob) ResolveWorkflow(issue Issue) string {
	if j.UseIssueWorkflow {
		if id := strings.TrimSpace(issue.WorkflowID); id != "" {
			return id
		}
	}
	return strings.TrimSpace(j.WorkflowID)
}

// DispatchesSOP is true for trigger jobs that scan issues and start LOOP runs.
// AI scheduled jobs set SkipDispatch and never dispatch.
func (j ScheduleJob) DispatchesSOP() bool {
	return !j.SkipDispatch && strings.TrimSpace(j.WorkflowID) != ""
}

const MaxScheduleDispatch = 10

// DispatchLimit also bounds legacy or externally stored configuration.
func (j ScheduleJob) DispatchLimit() int {
	if j.MaxDispatch < 1 || j.MaxDispatch > MaxScheduleDispatch {
		return MaxScheduleDispatch
	}
	return j.MaxDispatch
}

// ScheduleIssueStatusOptions are the statuses a trigger job may scan.
var ScheduleIssueStatusOptions = []string{"backlog", "todo", "in_progress", "in_review", "blocked"}

// DefaultScheduleIssueStatuses is what new trigger jobs persist when the
// Studio form or API omits a list.
var DefaultScheduleIssueStatuses = []string{"backlog", "todo"}

// NormalizeScheduleIssueStatuses keeps known dispatchable statuses in option order.
func NormalizeScheduleIssueStatuses(values []string) []string {
	want := map[string]bool{}
	for _, raw := range values {
		s := strings.ToLower(strings.TrimSpace(raw))
		if s != "" {
			want[s] = true
		}
	}
	out := make([]string, 0, len(ScheduleIssueStatusOptions))
	for _, s := range ScheduleIssueStatusOptions {
		if want[s] {
			out = append(out, s)
		}
	}
	return out
}

// TriggerIssueStatuses is the status set a trigger job will scan.
// An empty list is treated as every open status except done/cancelled, matching
// the historical implicit filter. New jobs persist an explicit list.
func (j ScheduleJob) TriggerIssueStatuses() []string {
	if j.SkipDispatch {
		return nil
	}
	if out := NormalizeScheduleIssueStatuses(j.IssueStatuses); len(out) > 0 {
		return out
	}
	return append([]string{}, ScheduleIssueStatusOptions...)
}

// NormalizeScheduleSource accepts the trigger-job source filter.
// Empty, "all", and "both" persist as empty and match every source.
func NormalizeScheduleSource(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "all", "both":
		return "", nil
	case "github", "gongfeng", "tapd":
		return strings.ToLower(strings.TrimSpace(raw)), nil
	default:
		return "", fmt.Errorf("Source must be Gongfeng, TAPD, or both")
	}
}

// MatchesIssueSource reports whether a trigger job should start this issue.
// An empty source matches Gongfeng, TAPD, and platform-local issues.
func (j ScheduleJob) MatchesIssueSource(source string) bool {
	want := strings.ToLower(strings.TrimSpace(j.Source))
	if want == "" || want == "all" || want == "both" {
		return true
	}
	return strings.ToLower(strings.TrimSpace(source)) == want
}

// MatchesIssueStatus reports whether a trigger job should consider this issue status.
func (j ScheduleJob) MatchesIssueStatus(status string) bool {
	status = strings.ToLower(strings.TrimSpace(status))
	if status == "" {
		status = "backlog"
	}
	return slices.Contains(j.TriggerIssueStatuses(), status)
}

// SyncLog records a single sync execution.
type SyncLog struct {
	ID        string `json:"id"`
	Direction string `json:"direction"` // pull, push
	Source    string `json:"source"`    // gongfeng, tapd
	Action    string `json:"action"`    // sync_issues, sync_stories, create_issue, create_story
	Status    string `json:"status"`    // success, failed
	Count     int    `json:"count"`
	// ProjectID scopes the log to the project whose repositories/pools were
	// synced (empty on legacy entries and cross-project aggregates).
	ProjectID  string    `json:"projectId,omitempty"`
	Message    string    `json:"message,omitempty"`
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt"`
}
