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
// A "defer" decision needs a reason and 1–10 waitFor entries and cannot carry a
// route; every other decision must leave waitFor empty.
//
// The returned GateResult has its decision normalized to a lowercase, trimmed
// token and its string fields trimmed. An error is returned when the payload is
// not valid JSON, the decision is unknown, a required field is missing, or a
// size limit is exceeded. Callers that poll a file still being written should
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
	case "pass", "rework", "fail", "human", "defer":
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
	if result.Decision == "defer" {
		waitFor, err := normalizeGateWaitFor(result.WaitFor)
		if err != nil {
			return nil, err
		}
		result.WaitFor = waitFor
	} else if len(result.WaitFor) > 0 {
		return nil, fmt.Errorf("submit_gate_result waitFor is only valid with defer decisions")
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

// MaxGateWaitFor bounds how many requirements one defer decision waits for.
const MaxGateWaitFor = 10

// normalizeGateWaitFor trims the entries of a defer decision, rejects blank or
// oversized ones, drops repeats keeping the first, and checks the 1–10 bound.
func normalizeGateWaitFor(raw []string) ([]string, error) {
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		entry = strings.TrimSpace(entry)
		if entry == "" || len(entry) > 200 {
			return nil, fmt.Errorf("submit_gate_result waitFor contains an invalid entry")
		}
		if seen[entry] {
			continue
		}
		seen[entry] = true
		out = append(out, entry)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("submit_gate_result waitFor is required for defer decisions")
	}
	if len(out) > MaxGateWaitFor {
		return nil, fmt.Errorf("submit_gate_result waitFor lists at most %d requirements", MaxGateWaitFor)
	}
	return out, nil
}
