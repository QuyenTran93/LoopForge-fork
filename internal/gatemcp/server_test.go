package gatemcp

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestRunProtocolAndValidation(t *testing.T) {
	resultPath := filepath.Join(t.TempDir(), "result.json")
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"submit_gate_result","arguments":{"decision":"human","reason":"ambiguous"}}}`,
		`{"jsonrpc":"2.0","id":31,"method":"tools/call","params":{"name":"submit_gate_result","arguments":{"decision":"pass","reason":"ok","findings":[{"title":"bad","extra":true}]}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"submit_gate_result","arguments":{"decision":"rework","reason":"test failed","actionRequired":"fix it","findings":[{"title":"failure","evidence":"go test ./..."}]}}}`,
	}, "\n") + "\n"
	var output bytes.Buffer
	if err := Run(strings.NewReader(input), &output, resultPath); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"agentflow-gate", "submit_gate_result", "actionRequired is required", "finding contains unknown fields", "Gate result submitted"} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("output missing %q:\n%s", want, output.String())
		}
	}
	var result gateResult
	raw, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	if result.Decision != "rework" || result.Reason != "test failed" || len(result.Findings) != 1 {
		t.Fatalf("result=%+v", result)
	}
}

func TestWriteResultExclusiveAllowsOneSubmission(t *testing.T) {
	path := filepath.Join(t.TempDir(), "result.json")
	const writers = 8
	var wg sync.WaitGroup
	wg.Add(writers)
	wins := make(chan struct{}, writers)
	for i := 0; i < writers; i++ {
		go func() {
			defer wg.Done()
			if err := writeResultExclusive(path, gateResult{Decision: "pass", Reason: "ok"}); err == nil {
				wins <- struct{}{}
			}
		}()
	}
	wg.Wait()
	close(wins)
	if got := len(wins); got != 1 {
		t.Fatalf("successful submissions=%d, want 1", got)
	}
}

func TestDecodeRouteValues(t *testing.T) {
	for _, raw := range []string{`{"decision":"pass","reason":"ok","route":"small"}`, `{"decision":"pass","reason":"ok","route":["small","frontend"]}`} {
		result, problem := decodeResult([]byte(raw))
		if problem != "" || len(result.Route) == 0 {
			t.Fatalf("decode %s: %q", raw, problem)
		}
	}
	for _, raw := range []string{`{"decision":"pass","reason":"ok","route":null}`, `{"decision":"pass","reason":"ok","route":[5]}`, `{"decision":"pass","reason":"ok","route":""}`} {
		if _, problem := decodeResult([]byte(raw)); problem == "" {
			t.Fatalf("accepted %s", raw)
		}
	}
}

func TestRouteSchemaLimits(t *testing.T) {
	for _, tc := range []struct {
		name  string
		route any
		valid bool
	}{
		{"label at limit", strings.Repeat("界", maxRouteLabelLen), true},
		{"label over limit", strings.Repeat("界", maxRouteLabelLen+1), false},
		{"labels at limit", makeLabels(maxRouteLabels), true},
		{"labels over limit", makeLabels(maxRouteLabels + 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(map[string]any{"decision": "pass", "reason": "ok", "route": tc.route})
			if err != nil {
				t.Fatal(err)
			}
			_, problem := decodeResult(raw)
			if (problem == "") != tc.valid {
				t.Fatalf("problem=%q", problem)
			}
		})
	}
}

func makeLabels(n int) []string {
	labels := make([]string, n)
	for i := range labels {
		labels[i] = "label"
	}
	return labels
}

func TestToolsCallAcceptsPrefixedGateToolNames(t *testing.T) {
	accepted := []string{
		"submit_gate_result",
		" submit_gate_result ",
		"mcp__agentflow-gate__submit_gate_result",
		"agentflow-gate__submit_gate_result",
		"agentflow-gate_submit_gate_result",
		"agentflow-gate:submit_gate_result",
		"agentflow-gate/submit_gate_result",
		"agentflow-gate.submit_gate_result",
	}
	for _, toolName := range accepted {
		t.Run(toolName, func(t *testing.T) {
			resultPath := filepath.Join(t.TempDir(), "result.json")
			input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":` + strconvQuote(toolName) + `,"arguments":{"decision":"pass","reason":"ok"}}}` + "\n"
			var output bytes.Buffer
			if err := Run(strings.NewReader(input), &output, resultPath); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(output.String(), "Gate result submitted") {
				t.Fatalf("expected tool %q to succeed, got: %s", toolName, output.String())
			}
		})
	}
	rejected := []string{"", "unknown_tool", "submit_gate_result_extra", "other_submit_gate_result_v2", "__submit_gate_result"}
	for _, toolName := range rejected {
		t.Run("reject_"+toolName, func(t *testing.T) {
			resultPath := filepath.Join(t.TempDir(), "result.json")
			input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":` + strconvQuote(toolName) + `,"arguments":{"decision":"pass","reason":"ok"}}}` + "\n"
			var output bytes.Buffer
			if err := Run(strings.NewReader(input), &output, resultPath); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(output.String(), "unknown tool") {
				t.Fatalf("expected tool %q to be rejected, got: %s", toolName, output.String())
			}
		})
	}
}

func strconvQuote(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

func TestDecodeDeferPayloads(t *testing.T) {
	accepted := []string{
		`{"decision":"defer","reason":"needs #12 on main","waitFor":["#12"]}`,
		`{"decision":"defer","reason":"needs two","waitFor":["issue-1"," 12 ","issue-1"]}`,
	}
	for _, raw := range accepted {
		result, problem := decodeResult([]byte(raw))
		if problem != "" || result.Decision != "defer" || len(result.WaitFor) == 0 {
			t.Fatalf("decode %s: result=%+v problem=%q", raw, result, problem)
		}
	}
	if result, _ := decodeResult([]byte(accepted[1])); strings.Join(result.WaitFor, ",") != "issue-1,12" {
		t.Fatalf("waitFor must be normalized by domain.ParseGateResult: %q", result.WaitFor)
	}
	tooMany := make([]string, 11)
	for i := range tooMany {
		tooMany[i] = strconvQuote("#" + string(rune('a'+i)))
	}
	rejected := map[string]string{
		`{"decision":"defer","reason":"x"}`:                                                "waitFor is required",
		`{"decision":"defer","reason":"x","waitFor":[]}`:                                   "waitFor is required",
		`{"decision":"defer","reason":"x","waitFor":[" "]}`:                                "invalid entry",
		`{"decision":"defer","reason":"","waitFor":["#1"]}`:                                "reason is required",
		`{"decision":"defer","reason":"x","waitFor":["#1"],"route":"small"}`:               "route is only valid",
		`{"decision":"pass","reason":"x","waitFor":["#1"]}`:                                "waitFor is only valid with defer",
		`{"decision":"human","reason":"x","actionRequired":"y","waitFor":["#1"]}`:          "waitFor is only valid with defer",
		`{"decision":"defer","reason":"x","waitFor":"#1"}`:                                 "schema",
		`{"decision":"defer","reason":"x","waitFor":[` + strings.Join(tooMany, ",") + `]}`: "at most 10",
	}
	for raw, want := range rejected {
		if _, problem := decodeResult([]byte(raw)); !strings.Contains(problem, want) {
			t.Fatalf("decode %s: problem=%q, want %q", raw, problem, want)
		}
	}
}

func TestToolSchemaOffersDeferWithWaitFor(t *testing.T) {
	properties := inputSchema["properties"].(map[string]any)
	decisions := properties["decision"].(map[string]any)["enum"].([]string)
	if !strings.Contains(strings.Join(decisions, ","), "defer") {
		t.Fatalf("decision enum = %v", decisions)
	}
	waitFor, ok := properties["waitFor"].(map[string]any)
	if !ok || waitFor["type"] != "array" || waitFor["description"] != "LoopForge issue ids (issue-…) or #numbers in the same project that must be delivered first" {
		t.Fatalf("waitFor schema = %#v", properties["waitFor"])
	}
}

func TestRunWritesDeferResult(t *testing.T) {
	resultPath := filepath.Join(t.TempDir(), "result.json")
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"submit_gate_result","arguments":{"decision":"defer","reason":"base lacks #7","waitFor":["#7"]}}}` + "\n"
	var output bytes.Buffer
	if err := Run(strings.NewReader(input), &output, resultPath); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Gate result submitted") {
		t.Fatalf("output = %s", output.String())
	}
	raw, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"waitFor":["#7"]`) || !strings.Contains(string(raw), `"decision":"defer"`) {
		t.Fatalf("result = %s", raw)
	}
}
