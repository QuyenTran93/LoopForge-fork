package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"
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

func refreshRewindHTTPRun(f cvBHTTPFixture, id string) domain.Run {
	route := func(edgeID, target, value string) domain.WorkflowEdge {
		return domain.WorkflowEdge{ID: edgeID, Source: "vote-route", Target: target, Condition: &domain.WorkflowCondition{Type: "route", Values: []string{value}}}
	}
	wf := domain.WorkflowDefinition{ID: "wf-refresh-rewind", Name: "Refresh rewind", Version: 1, Revision: 1, Nodes: []domain.WorkflowNode{
		{ID: "spec", Name: "Spec", Type: "script"}, {ID: "vote-route", Name: "Vote route", Type: "script"},
		{ID: "ci-gate", Name: "CI gate", Type: "approval"}, {ID: "ci-run", Name: "CI run", Type: "script"},
	}, Edges: []domain.WorkflowEdge{{ID: "e1", Source: "spec", Target: "vote-route"}, route("skip", "ci-gate", "skip"), route("run", "ci-run", "run")}}
	return domain.Run{ID: id, WorkflowID: wf.ID, WorkflowSnapshot: wf, Status: "waiting",
		ExecutionContext: domain.TelemetryContext{ProjectID: "platform", ResponsibleUserID: f.user.ID},
		Nodes: map[string]*domain.NodeRun{
			"spec":       {NodeID: "spec", Status: "succeeded", Output: "spec", Attempt: 1},
			"vote-route": {NodeID: "vote-route", Status: "succeeded", Attempt: 1, RouteDecision: &domain.RouteDecision{Values: domain.RouteValues{"skip"}, SelectedEdges: map[string]bool{"id:skip": true}, EdgeKeyVersion: 1}},
			"ci-gate":    {NodeID: "ci-gate", Status: "waiting_approval", Attempt: 1},
			"ci-run":     {NodeID: "ci-run", Status: "skipped"},
		}}
}

// widenVoteRouteBranch changes the condition of vote-route's "run" branch,
// so the committed decision no longer maps onto an identical edge.
func widenVoteRouteBranch(latest *domain.WorkflowDefinition) {
	latest.Edges = append([]domain.WorkflowEdge(nil), latest.Edges...)
	for i, edge := range latest.Edges {
		if edge.ID == "run" {
			latest.Edges[i] = domain.WorkflowEdge{ID: "run", Source: "vote-route", Target: edge.Target, Condition: &domain.WorkflowCondition{Type: "route", Values: []string{"run", "rerun"}}}
		}
	}
}

// When vote-route and its branches are unchanged, the preview reports the
// kept decision and a plain update succeeds without a rewind.
func TestRefreshSOPKeepsUnchangedRouteDecisionHTTP(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	f.e.ConfigureExecution("", "", 0, false)
	run := refreshRewindHTTPRun(f, "run-refresh-remap-http")
	latest := run.WorkflowSnapshot
	latest.Version = 2
	latest.Nodes = append(append([]domain.WorkflowNode(nil), latest.Nodes...), domain.WorkflowNode{ID: "ci-other", Name: "Other CI", Type: "script"})
	latest.Edges = append(append([]domain.WorkflowEdge(nil), latest.Edges...), domain.WorkflowEdge{ID: "e9", Source: "ci-gate", Target: "ci-other"})
	if err := f.s.PutWorkflow(latest); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	rec := cvBRequest(t, f, http.MethodGet, "/api/runs/"+run.ID+"/refresh-sop", nil, true)
	var preview struct {
		Blocked       bool     `json:"blocked"`
		Code          string   `json:"code"`
		RemappedNodes []string `json:"remappedNodes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || preview.Blocked || preview.Code != "route_decision_remapped" || len(preview.RemappedNodes) != 1 || preview.RemappedNodes[0] != "vote-route" {
		t.Fatalf("preview = %d %s", rec.Code, rec.Body.String())
	}
	rec = cvBRequest(t, f, http.MethodPost, "/api/runs/"+run.ID+"/refresh-sop", nil, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("plain refresh = %d %s", rec.Code, rec.Body.String())
	}
	got, _ := f.s.Run(run.ID)
	if got.WorkflowSnapshot.Version != 2 || got.Nodes["vote-route"].RouteDecision == nil || !got.Nodes["vote-route"].RouteDecision.SelectedEdges["id:skip"] {
		t.Fatalf("refreshed run = %+v", got.Nodes["vote-route"])
	}
}

func TestRefreshSOPPreviewAndRewindHTTP(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	f.e.ConfigureExecution("", "", 0, false)
	run := refreshRewindHTTPRun(f, "run-refresh-rewind-http")
	latest := run.WorkflowSnapshot
	latest.Version = 2
	latest.Nodes = append(append([]domain.WorkflowNode(nil), latest.Nodes...), domain.WorkflowNode{ID: "ci-other", Name: "Other CI", Type: "script"})
	latest.Edges = append(append([]domain.WorkflowEdge(nil), latest.Edges...), domain.WorkflowEdge{ID: "e9", Source: "ci-gate", Target: "ci-other"})
	widenVoteRouteBranch(&latest)
	if err := f.s.PutWorkflow(latest); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	before, _ := f.s.Run(run.ID)

	rec := cvBRequest(t, f, http.MethodGet, "/api/runs/"+run.ID+"/refresh-sop", nil, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview = %d %s", rec.Code, rec.Body.String())
	}
	var preview struct {
		UpToDate         *bool  `json:"upToDate"`
		Blocked          bool   `json:"blocked"`
		Code             string `json:"code"`
		Message          string `json:"message"`
		RoutedNodes      []string
		RewindCandidates []struct {
			NodeID string   `json:"nodeId"`
			Name   string   `json:"name"`
			Resets []string `json:"resets"`
		} `json:"rewindCandidates"`
		DefaultRewindTo string `json:"defaultRewindTo"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.UpToDate == nil || *preview.UpToDate || !preview.Blocked || preview.Code != "routing_decision" || preview.DefaultRewindTo != "vote-route" || len(preview.RewindCandidates) != 2 || preview.RewindCandidates[1].Name != "Vote route" || len(preview.RewindCandidates[1].Resets) != 3 {
		t.Fatalf("preview body = %s", rec.Body.String())
	}
	if after, _ := f.s.Run(run.ID); after.Revision != before.Revision {
		t.Fatalf("preview changed revision %d -> %d", before.Revision, after.Revision)
	}

	// An empty body keeps the historical refresh and answers the block as 409.
	rec = cvBRequest(t, f, http.MethodPost, "/api/runs/"+run.ID+"/refresh-sop", nil, true)
	var blocked map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &blocked); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusConflict || !strings.Contains(blocked["error"].(string), "routing decision") || blocked["code"] != "routing_decision" || blocked["defaultRewindTo"] != "vote-route" || len(blocked["rewindCandidates"].([]any)) != 2 {
		t.Fatalf("plain refresh = %d %s", rec.Code, rec.Body.String())
	}

	rec = cvBRequest(t, f, http.MethodPost, "/api/runs/"+run.ID+"/refresh-sop", map[string]any{"rewindTo": "ci-gate"}, true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid rewind = %d %s", rec.Code, rec.Body.String())
	}
	if after, _ := f.s.Run(run.ID); after.Revision != before.Revision || after.WorkflowSnapshot.Version != 1 {
		t.Fatalf("invalid rewind changed run: revision %d", after.Revision)
	}
	rec = cvBRequest(t, f, http.MethodPost, "/api/runs/"+run.ID+"/refresh-sop", "not-json", true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed body = %d %s", rec.Code, rec.Body.String())
	}

	rec = cvBRequest(t, f, http.MethodPost, "/api/runs/"+run.ID+"/refresh-sop", map[string]any{"rewindTo": "vote-route", "reason": "CI moved"}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("rewind = %d %s", rec.Code, rec.Body.String())
	}
	got, _ := f.s.Run(run.ID)
	if got.Status != "running" || got.WorkflowSnapshot.Version != 2 || got.Nodes["vote-route"].Status != "pending" || got.Nodes["vote-route"].RouteDecision != nil || got.Nodes["vote-route"].ReworkCount != 1 || got.Nodes["spec"].Status != "succeeded" || got.Nodes["ci-other"] == nil {
		t.Fatalf("rewound run = %+v", got.Nodes)
	}

	for _, tc := range []struct {
		method string
		want   int
	}{{http.MethodGet, http.StatusNotFound}, {http.MethodPost, http.StatusBadRequest}} {
		if rec := cvBRequest(t, f, tc.method, "/api/runs/missing/refresh-sop", nil, true); rec.Code != tc.want {
			t.Errorf("%s missing = %d %s", tc.method, rec.Code, rec.Body.String())
		}
	}
}

func TestRefreshSOPHTTPEmptyBodyRefreshes(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	f.e.ConfigureExecution("", "", 0, false)
	old := domain.WorkflowDefinition{ID: "wf-refresh-plain", Name: "Refresh plain", Version: 1, Revision: 1, Nodes: []domain.WorkflowNode{{ID: "a", Name: "A", Type: "script"}}}
	latest := old
	latest.Version = 2
	latest.Nodes = []domain.WorkflowNode{{ID: "a", Name: "A", Type: "script"}, {ID: "b", Name: "B", Type: "script"}}
	if err := f.s.PutWorkflow(latest); err != nil {
		t.Fatal(err)
	}
	run := domain.Run{ID: "run-refresh-plain-http", WorkflowID: old.ID, WorkflowSnapshot: old, Status: "failed",
		ExecutionContext: domain.TelemetryContext{ProjectID: "platform", ResponsibleUserID: f.user.ID},
		Nodes:            map[string]*domain.NodeRun{"a": {NodeID: "a", Status: "failed"}}}
	if err := f.s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	if rec := cvBRequest(t, f, http.MethodGet, "/api/runs/"+run.ID+"/refresh-sop", nil, true); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"blocked":false`) {
		t.Fatalf("preview = %d %s", rec.Code, rec.Body.String())
	}
	if rec := cvBRequest(t, f, http.MethodPost, "/api/runs/"+run.ID+"/refresh-sop", nil, true); rec.Code != http.StatusOK {
		t.Fatalf("empty body refresh = %d %s", rec.Code, rec.Body.String())
	}
	got, _ := f.s.Run(run.ID)
	if got.WorkflowSnapshot.Version != 2 || got.Status != "failed" || got.Nodes["b"].Status != "pending" {
		t.Fatalf("refreshed run = %+v", got)
	}
}

// A reclaimed run without a saved checkpoint cannot be restored: even with
// Prefer respond-async the rewind answers 409 workspace_reclaimed, not 202,
// and neither the run nor its restore state changes.
func TestRefreshSOPRewindReclaimedWorkspaceIgnoresPreferAsync(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	f.e.ConfigureExecution("", "", 0, false)
	run := refreshRewindHTTPRun(f, "run-refresh-rewind-reclaimed")
	latest := run.WorkflowSnapshot
	latest.Version = 2
	widenVoteRouteBranch(&latest)
	if err := f.s.PutWorkflow(latest); err != nil {
		t.Fatal(err)
	}
	run.WorkspaceCleanedAt = time.Now().UTC()
	if err := f.s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	before, _ := f.s.Run(run.ID)
	restoreBefore, _ := f.e.WorkspaceRestoreStatus(run.ID)

	raw, _ := json.Marshal(map[string]any{"rewindTo": "vote-route"})
	req := httptest.NewRequest(http.MethodPost, "/api/runs/"+run.ID+"/refresh-sop", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Prefer", "respond-async")
	req = authedRequest(t, req, f.user)
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"code":"workspace_reclaimed"`) || rec.Header().Get("Preference-Applied") != "" {
		t.Fatalf("reclaimed rewind = %d %s", rec.Code, rec.Body.String())
	}
	after, _ := f.s.Run(run.ID)
	if after.Revision != before.Revision || after.WorkflowSnapshot.Version != 1 || after.WorkspaceCleanedAt.IsZero() {
		t.Fatalf("reclaimed rewind changed run: revision %d -> %d", before.Revision, after.Revision)
	}
	if restoreAfter, _ := f.e.WorkspaceRestoreStatus(run.ID); restoreAfter.Status != restoreBefore.Status {
		t.Fatalf("restore status %q -> %q", restoreBefore.Status, restoreAfter.Status)
	}
}

// A reclaimed run with a saved checkpoint is restored synchronously by the
// rewind: the preview lists the rewind, and the POST (even with Prefer
// respond-async) answers 200 with the workspace back and the LOOP updated.
func TestRefreshSOPRewindRestoresReclaimedWorkspaceHTTP(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	f.e.ConfigureExecution("", "", 0, false)
	run := refreshRewindHTTPRun(f, "run-refresh-rewind-restored")
	latest := run.WorkflowSnapshot
	latest.Version = 2
	widenVoteRouteBranch(&latest)
	if err := f.s.PutWorkflow(latest); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	token, err := f.e.BeginConversationWorkspaceUse(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	root := f.e.RunWorkspace(run.ID)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "retained.txt"), []byte("saved work"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive, err := runtime.CreateWorkspaceCheckpoint(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.SaveWorkspaceCheckpoint(run.ID, token, time.Now().UTC(), archive); err != nil {
		t.Fatal(err)
	}
	if err := f.s.FinishWorkspaceUse(run.ID, token, time.Now().UTC(), nil, ""); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	run, _ = f.s.RunState(run.ID)
	run.WorkspaceCleanedAt = time.Now().UTC()
	if err := f.s.PutRun(run); err != nil {
		t.Fatal(err)
	}

	rec := cvBRequest(t, f, http.MethodGet, "/api/runs/"+run.ID+"/refresh-sop", nil, true)
	var preview struct {
		RewindCandidates  []map[string]any `json:"rewindCandidates"`
		RewindUnavailable string           `json:"rewindUnavailable"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &preview) != nil || len(preview.RewindCandidates) == 0 || preview.RewindUnavailable != "" {
		t.Fatalf("reclaimed preview = %d %s", rec.Code, rec.Body.String())
	}

	raw, _ := json.Marshal(map[string]any{"rewindTo": "vote-route"})
	req := httptest.NewRequest(http.MethodPost, "/api/runs/"+run.ID+"/refresh-sop", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Prefer", "respond-async")
	req = authedRequest(t, req, f.user)
	rec = httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Preference-Applied") != "" {
		t.Fatalf("reclaimed rewind = %d %s", rec.Code, rec.Body.String())
	}
	if body, err := os.ReadFile(filepath.Join(f.e.RunWorkspace(run.ID), "retained.txt")); err != nil || string(body) != "saved work" {
		t.Fatalf("workspace not restored: %q %v", body, err)
	}
	after, _ := f.s.Run(run.ID)
	if !after.WorkspaceCleanedAt.IsZero() || after.WorkflowSnapshot.Version != 2 || after.Nodes["vote-route"].Status != "pending" {
		t.Fatalf("rewound run = cleaned %v version %d vote-route %+v", after.WorkspaceCleanedAt, after.WorkflowSnapshot.Version, after.Nodes["vote-route"])
	}
}
