package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestRunReadAnalyticsAndActionBranches(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	now := time.Now().UTC()
	run := domain.Run{
		ID: "cvb-run-more", WorkflowID: "wf", Status: "succeeded", Input: strings.Repeat("i", 700),
		ExecutionContext: domain.TelemetryContext{ProjectID: "platform", ResponsibleUserID: f.user.ID},
		WorkflowSnapshot: domain.WorkflowDefinition{ID: "wf", Name: "Workflow", CollaborationMode: "pipeline",
			Nodes: []domain.WorkflowNode{{ID: "n", Name: "Node", Type: "script"}}},
		Nodes:     map[string]*domain.NodeRun{"n": {NodeID: "n", Status: "succeeded", Output: "done"}},
		Events:    []domain.RunEvent{{NodeID: "n", Type: "done", Message: "finished", Timestamp: now}},
		Logs:      []domain.LogRecord{{Sequence: 1, Timestamp: now, Stream: "stdout", Body: "hello", Context: domain.TelemetryContext{NodeID: "n"}}},
		Telemetry: []domain.TelemetryEvent{{Sequence: 1, Timestamp: now, Name: "activity", Context: domain.TelemetryContext{NodeID: "n"}}},
		Artifacts: []domain.Artifact{{ID: "a", Name: "report", MediaType: "text/markdown", Content: "# report", SHA256: "abc"}},
		CreatedAt: now, UpdatedAt: now,
	}
	if err := f.s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path string
		body         any
		want         int
	}{
		{http.MethodGet, "/api/analytics?from=bad", nil, 400},
		{http.MethodGet, "/api/analytics?to=bad", nil, 400},
		{http.MethodGet, "/api/analytics?origin=bad", nil, 400},
		{http.MethodGet, "/api/analytics?origin=all&requirementsOnly=1", nil, 200},
		{http.MethodGet, "/api/workflow-metrics?projectId=platform", nil, 200},
		{http.MethodGet, "/api/runs?responsible=me&projectId=platform", nil, 200},
		{http.MethodGet, "/api/runs/cvb-run-more", nil, 200},
		{http.MethodGet, "/api/runs/missing", nil, 404},
		{http.MethodGet, "/api/runs/missing/telemetry", nil, 404},
		{http.MethodGet, "/api/runs/cvb-run-more/telemetry?expanded=true&after=0&limit=1", nil, 200},
		{http.MethodGet, "/api/runs/missing/logs", nil, 404},
		{http.MethodGet, "/api/runs/cvb-run-more/logs?nodeId=n&before=99&limit=1", nil, 200},
		{http.MethodGet, "/api/runs/cvb-run-more/logs.txt?nodeId=n", nil, 200},
		{http.MethodGet, "/api/runs/missing/logs.txt", nil, 404},
		{http.MethodGet, "/api/runs/cvb-run-more/artifacts/a", nil, 200},
		{http.MethodGet, "/api/runs/cvb-run-more/artifacts/missing", nil, 404},
		{http.MethodPost, "/api/runs/missing/approve", map[string]any{"nodeId": "n"}, 400},
		{http.MethodPost, "/api/runs/missing/reject", map[string]any{"nodeId": "n"}, 400},
		{http.MethodPost, "/api/runs/missing/decline-retry", map[string]any{"nodeId": "n"}, 400},
		{http.MethodPost, "/api/runs/missing/cancel", nil, 400},
		{http.MethodPost, "/api/runs/missing/pause", nil, 400},
		{http.MethodPost, "/api/runs/missing/refresh-sop", nil, 400},
		{http.MethodPost, "/api/runs/missing/pass", map[string]any{"nodeId": "n"}, 400},
	} {
		rec := cvBRequest(t, f, tc.method, tc.path, tc.body, true)
		if rec.Code != tc.want {
			t.Errorf("%s %s = %d want %d: %s", tc.method, tc.path, rec.Code, tc.want, rec.Body.String())
		}
	}
}

// refreshRewindHTTPFixture stores a run parked at ci-gate after vote-route took
// a routing decision, plus a newer LOOP version, so refresh-sop is blocked.
func refreshRewindHTTPFixture(t *testing.T) (cvBHTTPFixture, domain.Run) {
	t.Helper()
	f := cvBNewHTTPFixture(t)
	f.e.ConfigureExecution("", "", 0, false)
	wf := domain.WorkflowDefinition{ID: "rewind-wf", Name: "Rewind", Version: 1, ProjectID: "platform", SandboxProfileID: repo.TestNativeSandboxID, Nodes: []domain.WorkflowNode{
		{ID: "implement", Name: "Implement", Type: "script", Script: "echo implement", MaxAttempts: 1},
		{ID: "vote-route", Name: "Vote route", Type: "script", Script: "echo route", MaxAttempts: 1},
		{ID: "ci-gate", Name: "CI gate", Type: "approval", MaxAttempts: 1},
	}, Edges: []domain.WorkflowEdge{
		{ID: "e1", Source: "implement", Target: "vote-route"},
		{ID: "ci", Source: "vote-route", Target: "ci-gate", Condition: &domain.WorkflowCondition{Type: "route", Values: []string{"ci"}}},
	}}
	if err := f.s.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	stored, _ := f.s.Workflow(wf.ID)
	run := domain.Run{ID: "rewind-run", WorkflowID: wf.ID, WorkflowSnapshot: stored, Status: "waiting",
		ExecutionContext: domain.TelemetryContext{ProjectID: "platform", ResponsibleUserID: f.user.ID},
		Nodes: map[string]*domain.NodeRun{
			"implement":  {NodeID: "implement", Status: "succeeded", Attempt: 1, Output: "done"},
			"vote-route": {NodeID: "vote-route", Status: "succeeded", Attempt: 1, RouteDecision: &domain.RouteDecision{Values: domain.RouteValues{"ci"}, SelectedEdges: map[string]bool{"id:ci": true}, EdgeKeyVersion: 1}},
			"ci-gate":    {NodeID: "ci-gate", Status: "waiting_approval", Attempt: 1},
		}}
	if err := f.s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	latest, _ := f.s.Workflow(wf.ID)
	latest.Version++
	latest.Nodes = append(latest.Nodes, domain.WorkflowNode{ID: "extra", Name: "Extra", Type: "script", Script: "echo extra", MaxAttempts: 1})
	latest.Edges = append(latest.Edges, domain.WorkflowEdge{ID: "e2", Source: "ci-gate", Target: "extra"})
	if err := f.s.PutWorkflow(latest); err != nil {
		t.Fatal(err)
	}
	saved, _ := f.s.RunState(run.ID)
	return f, saved
}

func decodeRewindBody(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("invalid json %q: %v", raw, err)
	}
	return body
}

func TestRefreshSOPPreviewAndBlockedPost(t *testing.T) {
	f, run := refreshRewindHTTPFixture(t)
	rec := cvBRequest(t, f, http.MethodGet, "/api/runs/rewind-run/refresh-sop", nil, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview = %d %s", rec.Code, rec.Body.String())
	}
	body := decodeRewindBody(t, rec.Body.Bytes())
	for _, key := range []string{"upToDate", "blocked", "code", "message", "routedNodes", "rewindCandidates", "defaultRewindTo"} {
		if _, ok := body[key]; !ok {
			t.Fatalf("preview misses %q: %v", key, body)
		}
	}
	if body["blocked"] != true || body["code"] != "routing_decision" || body["defaultRewindTo"] != "vote-route" {
		t.Fatalf("preview = %v", body)
	}
	candidates := body["rewindCandidates"].([]any)
	first := candidates[len(candidates)-1].(map[string]any)
	if first["nodeId"] != "vote-route" || first["name"] != "Vote route" || len(first["resets"].([]any)) != 2 {
		t.Fatalf("candidate = %v", first)
	}
	// An empty POST body keeps the original contract and reports the block.
	rec = cvBRequest(t, f, http.MethodPost, "/api/runs/rewind-run/refresh-sop", nil, true)
	if rec.Code != http.StatusConflict {
		t.Fatalf("blocked post = %d %s", rec.Code, rec.Body.String())
	}
	body = decodeRewindBody(t, rec.Body.Bytes())
	if !strings.Contains(body["error"].(string), "routing decision") || body["code"] != "routing_decision" || body["defaultRewindTo"] != "vote-route" || len(body["rewindCandidates"].([]any)) == 0 {
		t.Fatalf("blocked body = %v", body)
	}
	rec = cvBRequest(t, f, http.MethodPost, "/api/runs/rewind-run/refresh-sop", map[string]any{"rewindTo": "ci-gate"}, true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid rewind = %d %s", rec.Code, rec.Body.String())
	}
	after, _ := f.s.RunState(run.ID)
	if after.Revision != run.Revision || after.Status != "waiting" || after.Nodes["vote-route"].RouteDecision == nil {
		t.Fatalf("rejected requests changed the run: %+v", after)
	}
}

func TestRefreshSOPPostRewindTo(t *testing.T) {
	f, run := refreshRewindHTTPFixture(t)
	rec := cvBRequest(t, f, http.MethodPost, "/api/runs/rewind-run/refresh-sop", map[string]any{"rewindTo": "vote-route", "reason": "new CI"}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("rewind = %d %s", rec.Code, rec.Body.String())
	}
	got, _ := f.s.RunState(run.ID)
	if got.Status != "running" || got.WorkflowSnapshot.Version != run.WorkflowSnapshot.Version+1 {
		t.Fatalf("run = %s v%d", got.Status, got.WorkflowSnapshot.Version)
	}
	if nr := got.Nodes["vote-route"]; nr.Status != "pending" || nr.RouteDecision != nil || nr.ReworkCount != 1 {
		t.Fatalf("vote-route = %+v", nr)
	}
	if got.Nodes["implement"].Status != "succeeded" || got.Nodes["extra"] == nil {
		t.Fatalf("nodes = %+v", got.Nodes)
	}
	rec = cvBRequest(t, f, http.MethodGet, "/api/runs/rewind-run/refresh-sop", nil, true)
	if body := decodeRewindBody(t, rec.Body.Bytes()); rec.Code != http.StatusOK || body["upToDate"] != true {
		t.Fatalf("preview after rewind = %d %v", rec.Code, body)
	}
}
