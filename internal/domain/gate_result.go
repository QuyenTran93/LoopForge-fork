package domain

import (
	"encoding/json"
	"fmt"
	"strings"
)

// ParseGateResult decodes and validates the raw JSON payload submitted by an
// Agent through the invocation-scoped submit_gate_result MCP tool. It is the
// single source of truth for gate validity: both the engine
// (readGateResultFrom) and the runner's agent-done detector parse gate files
// through this function so the rules never drift between the two callers.
//
// The returned GateResult has its decision normalized to a lowercase, trimmed
// token and its string fields trimmed. An error is returned when the payload is
// not valid JSON, the decision is unknown, a required field is missing, a
// route is supplied with a decision other than pass/human, or a size limit is
// exceeded. Callers that poll a file still being written should
// treat any error as "no gate yet" and retry on the next check.
func ParseGateResult(raw []byte) (*GateResult, error) {
	var result GateResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("submit_gate_result payload is invalid: %w", err)
	}
	result.Decision = strings.ToLower(strings.TrimSpace(result.Decision))
	result.Reason = strings.TrimSpace(result.Reason)
	result.ActionRequired = strings.TrimSpace(result.ActionRequired)
	result.Summary = strings.TrimSpace(result.Summary)
	switch result.Decision {
	case "pass", "rework", "fail", "human":
	default:
		return nil, fmt.Errorf("submit_gate_result decision %q is invalid", result.Decision)
	}
	if result.Reason == "" {
		return nil, fmt.Errorf("submit_gate_result reason is required")
	}
	if result.Decision == "human" && result.ActionRequired == "" {
		return nil, fmt.Errorf("submit_gate_result actionRequired is required for human decisions")
	}
	if len(result.Route) > 0 && result.Decision != "pass" && result.Decision != "human" {
		return nil, fmt.Errorf("submit_gate_result route is only valid with pass or human decisions")
	}
	if len(result.Reason) > 4000 || len(result.ActionRequired) > 4000 || len(result.Summary) > 4000 || len(result.Findings) > 50 {
		return nil, fmt.Errorf("submit_gate_result exceeds size limits")
	}
	for _, finding := range result.Findings {
		if strings.TrimSpace(finding.Title) == "" || len(finding.Title) > 500 || len(finding.Severity) > 64 || len(finding.Evidence) > 4000 {
			return nil, fmt.Errorf("submit_gate_result contains an invalid finding")
		}
	}
	return &result, nil
}
