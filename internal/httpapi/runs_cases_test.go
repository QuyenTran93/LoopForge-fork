package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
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

func refreshRewindHTTPFixture(t *testing.T) cvBHTTPFixture {
	t.Helper()
	f := cvBNewHTTPFixture(t)
	f.e.ConfigureExecution("refresh-rewind-http", "", 30*time.Second, false)
	wf := func(version int) domain.WorkflowDefinition {
		return domain.WorkflowDefinition{ID: "rewind-http", Name: "rewind", Version: version, Revision: 1, Nodes: []domain.WorkflowNode{
			{ID: "spec", Name: "Spec"}, {ID: "vote-route", Name: "Vote"}, {ID: "ci-gate", Name: "CI"}, {ID: "fix", Name: "Fix"},
		}, Edges: []domain.WorkflowEdge{
			{ID: "e1", Source: "spec", Target: "vote-route"},
			{ID: "e2", Source: "vote-route", Target: "ci-gate", Condition: &domain.WorkflowCondition{Type: "route", Values: []string{"skip"}}},
			{ID: "e3", Source: "vote-route", Target: "fix", Condition: &domain.WorkflowCondition{Type: "route", Values: []string{"fix"}}},
		}}
	}
	latest := wf(2)
	latest.Nodes = append(latest.Nodes, domain.WorkflowNode{ID: "ci-extra", Name: "Extra"})
	latest.Edges = append(latest.Edges, domain.WorkflowEdge{ID: "e4", Source: "ci-gate", Target: "ci-extra"})
	if err := f.s.PutWorkflow(latest); err != nil {
		t.Fatal(err)
	}
	run := domain.Run{ID: "rewind-http-run", WorkflowID: "rewind-http", WorkflowSnapshot: wf(1), Status: "waiting",
		ExecutionContext: domain.TelemetryContext{ProjectID: "platform", ResponsibleUserID: f.user.ID},
		Nodes: map[string]*domain.NodeRun{
			"spec":       {NodeID: "spec", Status: "succeeded", Output: "spec"},
			"vote-route": {NodeID: "vote-route", Status: "succeeded", RouteDecision: &domain.RouteDecision{Values: domain.RouteValues{"skip"}, SelectedEdges: map[string]bool{"id:e2": true}, EdgeKeyVersion: 1}},
			"ci-gate":    {NodeID: "ci-gate", Status: "waiting_approval"},
			"fix":        {NodeID: "fix", Status: "skipped"},
		}}
	if err := f.s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestRefreshSOPPreviewAndRewindHTTP(t *testing.T) {
	f := refreshRewindHTTPFixture(t)
	before, _ := f.s.Run("rewind-http-run")

	rec := cvBRequest(t, f, http.MethodGet, "/api/runs/rewind-http-run/refresh-sop", nil, true)
	var preview map[string]any
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &preview) != nil {
		t.Fatalf("preview = %d %s", rec.Code, rec.Body.String())
	}
	for _, key := range []string{"upToDate", "blocked", "code", "message", "routedNodes", "rewindCandidates", "defaultRewindTo"} {
		if _, ok := preview[key]; !ok {
			t.Fatalf("preview missing %s: %s", key, rec.Body.String())
		}
	}
	if preview["code"] != "routing_decision" || preview["defaultRewindTo"] != "vote-route" || preview["blocked"] != true {
		t.Fatalf("preview = %s", rec.Body.String())
	}
	candidates := preview["rewindCandidates"].([]any)
	first := candidates[0].(map[string]any)
	if len(candidates) != 2 || first["nodeId"] != "spec" || first["name"] != "Spec" || len(first["resets"].([]any)) != 4 {
		t.Fatalf("candidates = %s", rec.Body.String())
	}
	if got, _ := f.s.Run("rewind-http-run"); got.Revision != before.Revision {
		t.Fatalf("preview changed revision %d → %d", before.Revision, got.Revision)
	}

	// A plain refresh, empty body, keeps the old behaviour and explains the block.
	rec = cvBRequest(t, f, http.MethodPost, "/api/runs/rewind-http-run/refresh-sop", nil, true)
	var conflict map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &conflict)
	if rec.Code != http.StatusConflict || !strings.Contains(conflict["error"].(string), "routing decision") || conflict["code"] != "routing_decision" || conflict["defaultRewindTo"] != "vote-route" || len(conflict["rewindCandidates"].([]any)) != 2 {
		t.Fatalf("plain refresh = %d %s", rec.Code, rec.Body.String())
	}

	rec = cvBRequest(t, f, http.MethodPost, "/api/runs/rewind-http-run/refresh-sop", map[string]any{"rewindTo": "ci-gate"}, true)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "rewind_rejected") {
		t.Fatalf("invalid rewind = %d %s", rec.Code, rec.Body.String())
	}
	if got, _ := f.s.Run("rewind-http-run"); got.Revision != before.Revision || got.WorkflowSnapshot.Version != 1 {
		t.Fatalf("rejected rewind changed run: %+v", got)
	}

	rec = cvBRequest(t, f, http.MethodPost, "/api/runs/rewind-http-run/refresh-sop", map[string]any{"rewindTo": "vote-route", "reason": "new CI"}, true)
	if rec.Code != 200 {
		t.Fatalf("rewind = %d %s", rec.Code, rec.Body.String())
	}
	got, _ := f.s.Run("rewind-http-run")
	if got.Status != "running" || got.WorkflowSnapshot.Version != 2 || got.Nodes["vote-route"].Status != "pending" || got.Nodes["vote-route"].RouteDecision != nil || got.Nodes["vote-route"].ReworkCount != 1 || got.Nodes["spec"].Status != "succeeded" {
		t.Fatalf("rewound run = %+v", got.Nodes)
	}
}

func TestRefreshSOPEmptyBodyStillRefreshes(t *testing.T) {
	f := refreshRewindHTTPFixture(t)
	run, _ := f.s.Run("rewind-http-run")
	run.Nodes["vote-route"] = &domain.NodeRun{NodeID: "vote-route", Status: "pending"}
	run.Nodes["ci-gate"] = &domain.NodeRun{NodeID: "ci-gate", Status: "pending"}
	run.Nodes["spec"].Status = "failed"
	run.Status = "failed"
	if err := f.s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	rec := cvBRequest(t, f, http.MethodPost, "/api/runs/rewind-http-run/refresh-sop", nil, true)
	if rec.Code != 200 {
		t.Fatalf("refresh = %d %s", rec.Code, rec.Body.String())
	}
	if got, _ := f.s.Run("rewind-http-run"); got.WorkflowSnapshot.Version != 2 || got.Status != "failed" {
		t.Fatalf("refreshed run = %+v", got)
	}
}
