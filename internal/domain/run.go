package domain

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

type Run struct {
	Kind               string             `json:"kind,omitempty"`
	ID                 string             `json:"id"`
	WorkflowID         string             `json:"workflowId"`
	WorkflowSnapshot   WorkflowDefinition `json:"workflowSnapshot"`
	SandboxID          string             `json:"sandboxId,omitempty"`
	OwnerInstanceID    string             `json:"ownerInstanceId,omitempty"`
	LeaseUntil         time.Time          `json:"leaseUntil,omitempty"`
	Generation         int                `json:"executionGeneration,omitempty"`
	WorkspaceHost      string             `json:"workspaceHost,omitempty"`
	WorkspaceEditorID  int64              `json:"workspaceEditorId,omitempty"`
	WorkspaceEditUntil time.Time          `json:"workspaceEditUntil,omitempty"`
	WorkspaceRoot      string             `json:"workspaceRoot,omitempty"`
	WorkspaceCleanedAt time.Time          `json:"workspaceCleanedAt,omitempty"`
	// WorkspaceCleanupNotBefore delays terminal workspace deletion while a
	// preview finalizer still needs the run directory. Zero means no hold.
	WorkspaceCleanupNotBefore time.Time `json:"workspaceCleanupNotBefore,omitempty"`
	Status                    string    `json:"status"`
	AdmissionState            string    `json:"admissionState,omitempty"`
	QueueEnteredAt            time.Time `json:"queueEnteredAt,omitempty"`
	ConcurrencyExempt         bool      `json:"concurrencyExempt,omitempty"`
	// PriorityRank is the requirement's queue rank (IssuePriorityRank),
	// frozen at creation and changed only by RunsRepo.SetIssueRunsPriority.
	PriorityRank int `json:"priorityRank,omitempty"`
	// YieldRequestedBy names the queued higher-rank run this run gives its
	// slot to once its active nodes finish. Written only by the yield
	// operations of RunsRepo; YieldCount counts completed yields.
	YieldRequestedBy string            `json:"yieldRequestedBy,omitempty"`
	YieldCount       int               `json:"yieldCount,omitempty"`
	CancelRequested  bool              `json:"cancelRequested"`
	PauseRequested   bool              `json:"pauseRequested"`
	ControlActor     *RunActor         `json:"-"` // requester of the pending cancel/pause (nil: the engine); read from runs.control_actor
	Input            string            `json:"input"`
	Repository       RepositoryContext `json:"repository,omitempty"`
	// Repositories lists every repository frozen into this run. Repository
	// mirrors the first entry so old readers (UI cards, tasks) keep working;
	// execution logic must iterate Repositories and treats all entries as
	// equals. Legacy runs only carry Repository.
	Repositories     []RepositoryContext `json:"repositories,omitempty"`
	ExecutionContext TelemetryContext    `json:"executionContext,omitempty"`
	// ExecutionTarget is derived for public run views; it is never persisted.
	ExecutionTarget   *ExecutionTarget    `json:"executionTarget,omitempty"`
	Nodes             map[string]*NodeRun `json:"nodes"`
	Events            []RunEvent          `json:"events"`
	Telemetry         []TelemetryEvent    `json:"telemetry,omitempty"`
	TelemetrySequence int64               `json:"telemetrySequence"`
	Logs              []LogRecord         `json:"logs,omitempty"`
	LogSequence       int64               `json:"logSequence"`
	Usage             TokenUsage          `json:"usage"`
	ToolCalls         int                 `json:"toolCalls"`
	Artifacts         []Artifact          `json:"artifacts,omitempty"`
	ArtifactCount     int                 `json:"artifactCount,omitempty"`
	HumanContext      string              `json:"humanContext,omitempty"`
	Timing            *RunTiming          `json:"timing,omitempty"`
	// Deferral is set only when a node submitted a valid "defer" decision and
	// the run ended cancelled to wait for other requirements.
	Deferral  *RunDeferral `json:"deferral,omitempty"`
	CreatedAt time.Time    `json:"createdAt"`
	UpdatedAt time.Time    `json:"updatedAt"`
	Revision  int          `json:"revision"`
}

// RunDeferral records why a LOOP run ended early to wait for other
// requirements of its project. The run itself ends cancelled; this record is
// what distinguishes a deferral from a manual cancel or a failure.
type RunDeferral struct {
	// NodeID is the node that submitted the defer decision.
	NodeID string    `json:"nodeId"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
	// WaitFor holds the resolved issue ids the run waits for.
	WaitFor []string `json:"waitFor"`
	// WorkBranches maps repository id to the work branch that already exists
	// on the remote, so the rerun continues it instead of creating a new one.
	WorkBranches map[string]string `json:"workBranches,omitempty"`
}

const RunKindWorkspace = "workspace"
const ConversationWorkspaceWorkflowID = "conversation-workspace"

// IsWorkspace distinguishes an on-demand chat workspace from a scheduled LOOP.
func (r Run) IsWorkspace() bool { return r.Kind == RunKindWorkspace }

// FailedBeforeAutoAssignment reports whether a project-auto run failed while waiting for a machine.
func (r Run) FailedBeforeAutoAssignment() bool {
	return r.Status == "failed" && r.ExecutionContext.ExecutionPool == ExecutionPoolProjectAuto &&
		r.ExecutionContext.ExecutionMode == ""
}

// IsPersonalWorkspace identifies a workspace whose access is scoped to its owner.
func (r Run) IsPersonalWorkspace() bool {
	return r.IsWorkspace() && r.ExecutionContext.ProjectID == ""
}

// LiveWorkspace reports a chat workspace that is open for edits. It has no LOOP
// graph to pause, so Main Bot and people in the IDE edit it side by side and
// rely on expectedSha256 to catch conflicting writes.
func (r Run) LiveWorkspace() bool {
	return r.IsWorkspace() && !r.CancelRequested && r.WorkspaceCleanedAt.IsZero() && (r.Status == "running" || r.Status == "waiting")
}

// HumanEditable reports whether people may edit the workspace in the IDE. Like
// an AI IDE they edit at any time, also while LOOP agents run: nothing pauses,
// expectedSha256 catches conflicting writes and agents re-read what changed.
func (r Run) HumanEditable() bool {
	if !r.WorkspaceCleanedAt.IsZero() {
		return false
	}
	switch r.Status {
	case "succeeded", "failed", "cancelled":
		return true
	case "running", "waiting":
		return !r.CancelRequested
	}
	return false
}

// HistoricalGroup is a record of the retired role groups. It has no LOOP graph
// that could be resumed or retried.
func (r Run) HistoricalGroup() bool {
	return !r.IsWorkspace() && r.WorkflowSnapshot.CollaborationMode == "group"
}

// HasActiveNode reports whether any node of the run is still executing: it is
// running or paused for input that the agent asked for mid-step.
func (r Run) HasActiveNode() bool {
	for _, nr := range r.Nodes {
		if nr != nil && (nr.Status == "running" || nr.Status == "pending_input") {
			return true
		}
	}
	return false
}

// RepositoryContexts returns the frozen repositories of this run. New runs
// fill Repositories; legacy runs only carry the single Repository field.
func (r Run) RepositoryContexts() []RepositoryContext {
	if len(r.Repositories) > 0 {
		return r.Repositories
	}
	if !r.Repository.IsZero() {
		return []RepositoryContext{r.Repository}
	}
	return nil
}

// UsesConversationWorkspace includes a dispatched LOOP and its child runs.
func (r Run) UsesConversationWorkspace() bool {
	return r.ExecutionContext.ExecutionPinned && r.ExecutionContext.WorkspaceRunID != "" && !r.IsWorkspace()
}

// UnmarshalJSON lifts the shared sandbox instance from historical node runs.
// NodeRun.SandboxID remains readable during the engine transition, but new
// clients consume the run-level field.
func (r *Run) UnmarshalJSON(raw []byte) error {
	type runAlias Run
	var value runAlias
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	*r = Run(value)
	if r.SandboxID != "" {
		return nil
	}
	for _, node := range r.Nodes {
		if node == nil || strings.TrimSpace(node.SandboxID) == "" {
			continue
		}
		if r.SandboxID != "" && r.SandboxID != node.SandboxID {
			return fmt.Errorf("run %q has conflicting legacy node sandbox ids %q and %q", r.ID, r.SandboxID, node.SandboxID)
		}
		r.SandboxID = node.SandboxID
	}
	return nil
}

// Run detail views keep the beginning of node output and, for long failed
// runs, a separate suffix for diagnostics. Limits count Unicode characters.
const RunOutputPreviewChars = 2500
const RunFailureTailChars = 600

type NodeRun struct {
	KnowledgeReads  []KnowledgeRead `json:"knowledgeReads,omitempty"`
	NodeID          string          `json:"nodeId"`
	Status          string          `json:"status"`
	Attempt         int             `json:"attempt"`
	ReworkCount     int             `json:"reworkCount"`
	SandboxID       string          `json:"sandboxId,omitempty"`
	Output          string          `json:"output,omitempty"`
	OutputTail      string          `json:"outputTail,omitempty"`
	Error           string          `json:"error,omitempty"`
	RecoveryState   string          `json:"recoveryState,omitempty"`
	FailureKind     string          `json:"failureKind,omitempty"` // derived for public run views
	Approvers       *NodeApprovers  `json:"approvers,omitempty"`   // derived for public run views
	Provider        string          `json:"provider,omitempty"`
	Model           string          `json:"model,omitempty"`
	SessionID       string          `json:"sessionId,omitempty"`
	ResumeSessionID string          `json:"resumeSessionId,omitempty"`
	Activity        string          `json:"activity,omitempty"`
	Feedback        string          `json:"feedback,omitempty"`
	Usage           TokenUsage      `json:"usage"`
	UsageSessionID  string          `json:"usageSessionId,omitempty"`
	UsageCursor     TokenUsage      `json:"usageCursor,omitempty"`
	ToolCalls       int             `json:"toolCalls"`
	GateResult      *GateResult     `json:"gateResult,omitempty"`
	RouteDecision   *RouteDecision  `json:"routeDecision,omitempty"`
	SkipReason      string          `json:"skipReason,omitempty"`
	ChildRunID      string          `json:"childRunId,omitempty"`
	HumanOverride   *HumanOverride  `json:"humanOverride,omitempty"`
	StartedAt       time.Time       `json:"startedAt,omitzero"`
	FinishedAt      time.Time       `json:"finishedAt,omitzero"`

	// LegacyRoutingReplay marks an explicit replay of an already attempted
	// artifact router whose original role configuration was not recorded.
	LegacyRoutingReplay bool `json:"legacyRoutingReplay,omitempty"`

	// ReworksBy counts, per gate node, how often that gate sent this node
	// back. Each gate spends its own MaxReworks budget, so one gate cannot
	// use up the reworks another gate is still entitled to.
	ReworksBy map[string]int `json:"reworksBy,omitempty"`

	// Stream cursors are message-scoped; pending usage is already included in
	// Usage until a session result replaces it with authoritative totals.
	UsageStreamCursors map[string]TokenUsage `json:"usageStreamCursors,omitempty"`
	UsagePending       map[string]TokenUsage `json:"usagePending,omitempty"`
}

// Question is what the node asks a human to supply: the actionRequired of
// a "human" decision while the node waits for it. Empty otherwise, also
// for a paused or turn-exhausted node that still carries an earlier
// decision.
//
// Engine producer Activity is exactly "Awaiting human confirmation".
// Legacy aliases ("Waiting for human confirmation", "等待人工确认") remain so
// in-flight node runs written before the English Activity rename still surface.
func (n *NodeRun) Question() string {
	if n == nil || n.Status != "waiting_approval" || n.GateResult == nil || n.GateResult.Decision != "human" {
		return ""
	}
	if n.Activity != "Awaiting human confirmation" && n.Activity != "Waiting for human confirmation" && n.Activity != "等待人工确认" {
		return ""
	}
	return strings.TrimSpace(n.GateResult.ActionRequired)
}

// HumanOverride records that a human let a failed node continue downstream:
// an approval at a failure gate, or a manual pass of a failed script. The
// node's Status reads "succeeded" so the graph proceeds; this keeps the
// overridden failure visible to run views and analytics.
type HumanOverride struct {
	Kind   string    `json:"kind"`             // approve | pass
	Reason string    `json:"reason,omitempty"` // the failure that was overridden
	At     time.Time `json:"at"`
}

// Overridden reports whether the node reads "succeeded" only because a human
// let a failure through. Metrics count such nodes apart from real successes.
func (n *NodeRun) Overridden() bool {
	return n != nil && n.Status == "succeeded" && n.HumanOverride != nil
}

// Override kinds.
const (
	HumanOverrideApprove = "approve"
	HumanOverridePass    = "pass"
)

// GateResult is the structured terminal decision submitted by an Agent through
// the invocation-scoped submit_gate_result MCP tool.
type GateResult struct {
	Decision       string        `json:"decision"` // pass, rework, fail, human
	Reason         string        `json:"reason"`
	ActionRequired string        `json:"actionRequired,omitempty"`
	Summary        string        `json:"summary,omitempty"`
	Findings       []GateFinding `json:"findings,omitempty"`
	Route          RouteValues   `json:"route,omitempty"`
	// WaitFor lists the requirements (issue ids or #numbers in the run's
	// project) a "defer" decision waits for. It is required for defer and
	// rejected for every other decision.
	WaitFor []string `json:"waitFor,omitempty"`
}

// RouteValues accepts either a single label or a list from an agent or script.
type RouteValues []string

func (r *RouteValues) UnmarshalJSON(raw []byte) error {
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		*r = RouteValues{single}
		return nil
	}
	var values []string
	if err := json.Unmarshal(raw, &values); err != nil {
		return err
	}
	*r = values
	return nil
}

// SelectedEdges uses prefixed edge IDs (or indexes for edges without IDs).
// Older decisions without EdgeKeyVersion use unprefixed snapshot indexes.
type RouteDecision struct {
	Values         RouteValues     `json:"values,omitempty"`
	SelectedEdges  map[string]bool `json:"selectedEdges"`
	EdgeKeyVersion int             `json:"edgeKeyVersion,omitempty"`
}

type GateFinding struct {
	Severity string `json:"severity,omitempty"`
	Title    string `json:"title"`
	Evidence string `json:"evidence,omitempty"`
}

type TokenUsage struct {
	InputTokens      int64   `json:"inputTokens"`
	OutputTokens     int64   `json:"outputTokens"`
	CacheReadTokens  int64   `json:"cacheReadTokens"`
	CacheWriteTokens int64   `json:"cacheWriteTokens"`
	TotalTokens      int64   `json:"totalTokens"`
	CostUSD          float64 `json:"costUsd"`
	ReasoningTokens  int64   `json:"reasoningTokens,omitempty"`
	ContextWindow    int64   `json:"contextWindow,omitempty"`
	// CostStatus distinguishes "cost is 0" from "cost unknown": reported (adapter), estimated (from tokens),
	// unknown (unrecognized, shown as "unrecognized" rather than ¥0). Empty means unknown for backward compatibility.
	CostStatus string `json:"costStatus,omitempty"`
	// Marks a platform-priced total so a sum of reported and fallback-priced
	// invocations is not repriced as though it came from one model call.
	CostPricingVersion string `json:"costPricingVersion,omitempty"`
}

type TelemetryEvent struct {
	SpecVersion    string            `json:"specVersion"`
	ID             string            `json:"id"`
	RunID          string            `json:"runId"`
	NodeID         string            `json:"nodeId,omitempty"`
	Sequence       int64             `json:"sequence"`
	Timestamp      time.Time         `json:"timestamp"`
	Category       string            `json:"category"` // lifecycle, model, reasoning, output, tool, usage, process, verification, sandbox
	Name           string            `json:"name"`
	Phase          string            `json:"phase,omitempty"` // start, progress, finish
	Level          string            `json:"level,omitempty"`
	Message        string            `json:"message,omitempty"`
	Provider       string            `json:"provider,omitempty"`
	Model          string            `json:"model,omitempty"`
	SessionID      string            `json:"sessionId,omitempty"`
	ToolCallID     string            `json:"toolCallId,omitempty"`
	ParentID       string            `json:"parentId,omitempty"`
	Usage          *TokenUsage       `json:"usage,omitempty"`
	Attributes     map[string]any    `json:"attributes,omitempty"`
	Source         TelemetrySource   `json:"source"`
	Context        TelemetryContext  `json:"context"`
	Metrics        []MetricPoint     `json:"metrics,omitempty"`
	Tool           *ToolObservation  `json:"tool,omitempty"`
	ModelOperation *ModelObservation `json:"modelOperation,omitempty"`
	Error          *ErrorObservation `json:"error,omitempty"`
}

const (
	RunEventSandboxSelected    = "sandbox.selected"
	RunEventFailed             = "run.failed"
	RunEventUndeliveredChanges = "workspace.undelivered_changes"
	// RunEventPreferenceIgnored logs a saved machine preference admission skipped.
	RunEventPreferenceIgnored = "runner.preference_ignored"
	// RunEventAutoRouted logs a run moved to a logged-in machine instead of the platform.
	RunEventAutoRouted = "runner.auto_routed"
)

type RunEvent struct {
	ID        string    `json:"id"`
	RunID     string    `json:"runId"`
	NodeID    string    `json:"nodeId,omitempty"`
	Type      string    `json:"type"`
	Message   string    `json:"message"`
	Timestamp time.Time `json:"timestamp"`
	// Actor is who made the decision this event records (a person, an
	// automation or the engine). Empty on engine-made events and on events
	// written before actors were recorded.
	Actor *RunActor `json:"actor,omitempty"`
}

// Run actor kinds.
const (
	RunActorUser       = "user"
	RunActorAutomation = "automation"
	RunActorEngine     = "engine"
)

// RunActor names who decided a run event. Channel is how a person acted
// (web, api, mcp, or an IM channel kind); SourceType/SourceID/Name identify
// an automation (schedule_job or assistant_task).
type RunActor struct {
	Kind       string `json:"kind"`
	UserID     int64  `json:"userId,omitempty"`
	Name       string `json:"name,omitempty"`
	Channel    string `json:"channel,omitempty"`
	SourceType string `json:"sourceType,omitempty"`
	SourceID   string `json:"sourceId,omitempty"`
}

// EngineActor is the actor of decisions the platform made by itself.
func EngineActor() RunActor { return RunActor{Kind: RunActorEngine} }

// Artifact is an immutable, attempt-scoped snapshot. Keeping old attempts makes
// rework auditable while downstream nodes consume the newest successful version.
type Artifact struct {
	ID        string `json:"id"`
	RunID     string `json:"runId"`
	NodeID    string `json:"nodeId"`
	Attempt   int    `json:"attempt"`
	Name      string `json:"name"`
	Path      string `json:"path"`
	MediaType string `json:"mediaType"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	Content   string `json:"content"`
	BlobID    string `json:"-"`
	Stale     bool   `json:"stale,omitempty"` // derived from the current node attempt
	// RepositoryDir records which run repository workspace the artifact was
	// collected from (empty = run workspace root, where LOOP deliverables live).
	RepositoryDir string    `json:"repositoryDir,omitempty"`
	CreatedAt     time.Time `json:"createdAt"`
}

// ArtifactIsStale identifies outputs from an inactive execution attempt.
func (r Run) ArtifactIsStale(a Artifact) bool {
	n := r.Nodes[a.NodeID]
	// Run-level handoffs and legacy records without node state are unversioned.
	if n == nil {
		return false
	}
	if n.Status != "succeeded" && n.Status != "waiting_approval" {
		return true
	}
	return n.Attempt != a.Attempt && !(a.Attempt == 0 && n.Attempt == 1)
}

// MarkStaleArtifacts retains history while identifying outputs from inactive attempts.
func (r *Run) MarkStaleArtifacts() {
	for i := range r.Artifacts {
		r.Artifacts[i].Stale = r.ArtifactIsStale(r.Artifacts[i])
	}
}

// ExecutionTarget tells readers where a run executes.
type ExecutionTarget struct {
	Mode          string `json:"mode"` // cloud, runner
	RunnerID      string `json:"runnerId,omitempty"`
	RunnerName    string `json:"runnerName,omitempty"`
	RunnerOS      string `json:"runnerOs,omitempty"`
	RunnerVersion string `json:"runnerVersion,omitempty"`
	Reason        string `json:"reason,omitempty"`
}
