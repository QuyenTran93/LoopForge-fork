package domain

import (
	"errors"
	"strings"
)

const (
	RunRecoveryNone               = "none"
	RunRecoveryMissingResult      = "missing_node_result"
	RunRecoveryRepositoryMismatch = "repository_snapshot_mismatch"
	RunRecoveryRetryDecision      = "retry_decision_required"
)

type runRecoveryError struct {
	error
	state string
}

func (e runRecoveryError) Unwrap() error { return e.error }

func WithRunRecovery(err error, state string) error {
	return runRecoveryError{error: err, state: state}
}

func RunRecoveryForError(err error) string {
	var recovery runRecoveryError
	if errors.As(err, &recovery) {
		return recovery.state
	}
	return RunRecoveryNone
}

// RecoveryKind identifies failures that need a fresh execution decision, even
// when a stored run parked them in the same state as a human gate.
func (n *NodeRun) RecoveryKind() string {
	switch state := n.EffectiveRecoveryState(); state {
	case RunRecoveryMissingResult, RunRecoveryRepositoryMismatch:
		return state
	default:
		return ""
	}
}

// An empty state belongs to an older run. Only those runs need the legacy
// diagnostic text to recover the original decision.
func (n *NodeRun) EffectiveRecoveryState() string {
	if n == nil || (n.Status != "failed" && n.Status != "waiting_approval") {
		return ""
	}
	if n.RecoveryState != "" {
		return n.RecoveryState
	}
	detail := strings.ToLower(n.Error)
	switch {
	case strings.Contains(detail, "origin differs from the frozen clone url"):
		return RunRecoveryRepositoryMismatch
	// KEEP: Chinese substrings below match legacy error/activity text.
	case n.GateResult == nil && (strings.Contains(detail, "未收到 submit_gate_result") ||
		strings.Contains(detail, "未调用 submit_gate_result") ||
		strings.HasPrefix(detail, "submit_gate_result ") ||
		strings.Contains(detail, "clear submit_gate_result:") ||
		strings.Contains(detail, "without a terminal result")):
		return RunRecoveryMissingResult
	case n.Status == "waiting_approval" && (strings.Contains(n.Activity, "轮次用尽") || strings.Contains(n.Activity, "是否重试") || strings.Contains(detail, "max turns")):
		return RunRecoveryRetryDecision
	default:
		return RunRecoveryNone
	}
}

// RecoverySummary is the concise reason and next step for messages that
// cannot render the full run detail or its technical diagnostics.
func (n *NodeRun) RecoverySummary() (reason, next string) {
	switch n.RecoveryKind() {
	case RunRecoveryMissingResult:
		return "The executor exited without submitting a verifiable node result.", "Check the artifacts and Worker logs first, then retry the current node."
	case RunRecoveryRepositoryMismatch:
		return "The workspace repository URL differs from the one saved when this run started.", "If the project repository binding has changed, start a new run with the current configuration. Retrying the original run still uses the repository it saved."
	default:
		return "", ""
	}
}

func (n *NodeRun) AwaitingRetryDecision() bool {
	return n != nil && n.Status == "waiting_approval" && n.EffectiveRecoveryState() == RunRecoveryRetryDecision
}

// AcceptsApproval allows genuine waiting gates, including gates in a parallel
// run that's still active. Paused and terminal runs use recovery actions.
func (r Run) AcceptsApproval() bool {
	return (r.Status == "running" || r.Status == "waiting") && !r.PauseRequested && !r.CancelRequested
}
