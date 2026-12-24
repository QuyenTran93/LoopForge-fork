package httpapi

import (
	"testing"

	"agentflow/internal/domain"
)

func TestRunControlPayloadExplainsQueuedRuns(t *testing.T) {
	h := &runsHandlers{}
	run := domain.Run{ID: "r", Status: "queued", ExecutionContext: domain.TelemetryContext{ProjectID: "p", ExecutionRunnerID: "machine"}, ConcurrencyExempt: true}
	payload := h.runControlPayload(run)
	if payload["waitingReason"] != "Waiting for a runner run slot" {
		t.Fatalf("waitingReason = %q", payload["waitingReason"])
	}
	if actions, _ := payload["allowedActions"].([]string); len(actions) != 1 || actions[0] != "runs_cancel" {
		t.Fatalf("allowedActions = %v", payload["allowedActions"])
	}
	run.YieldCount = 1
	if got := h.runControlPayload(run)["waitingReason"]; got != "Yielded its run slot to a higher-priority run and is waiting for a runner run slot" {
		t.Fatalf("yielded waitingReason = %q", got)
	}
	run.Status, run.YieldCount = "running", 0
	if got := h.runControlPayload(run)["waitingReason"]; got != "" {
		t.Fatalf("running waitingReason = %q", got)
	}
}
