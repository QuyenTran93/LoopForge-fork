package repo

import (
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

const epicChildrenTestPrompt = "Epic\n\n" + domain.EpicChildrenPromptHeading +
	"\n- #11 Login [status: done] — MR: https://git.example.com/team/app/-/merge_requests/4 (merged)"

func insertEpicChildrenTestRun(t *testing.T, s *Store, runID, issueID, input, artifact string) {
	t.Helper()
	now := time.Now().UTC()
	if err := s.DB.Exec("INSERT INTO runs (id, status, execution_context, input, created_at, updated_at) VALUES (?, 'succeeded', ?, ?, ?, ?)",
		runID, `{"issueId":"`+issueID+`"}`, input, now, now).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Exec("INSERT INTO run_artifacts (id, run_id, node_id, name, content, created_at) VALUES (?, ?, 'mr', 'mr-body', ?, ?)",
		runID+"-mr", runID, artifact, now).Error; err != nil {
		t.Fatal(err)
	}
}

// F1: the artifact backfill must not move a child MR quoted by an epic run
// onto the epic; the epic's own MR is still registered.
func TestDiscoverMRDeliveryStatesKeepsEpicChildMRs(t *testing.T) {
	s := cvEStore(t)
	insertEpicChildrenTestRun(t, s, "child-run", "child", "child work", "https://git.example.com/team/app/-/merge_requests/4")
	insertEpicChildrenTestRun(t, s, "epic-run", "epic", epicChildrenTestPrompt,
		"Epic https://git.example.com/team/app/-/merge_requests/20 with https://git.example.com/team/app/-/merge_requests/4")
	for i := 0; i < 2; i++ {
		if err := s.DiscoverMRDeliveryStatesFromArtifacts(); err != nil {
			t.Fatal(err)
		}
	}
	if state, ok := s.mrDeliveryState("team/app", 4); !ok || state.IssueID != "child" {
		t.Fatalf("child MR state = %+v (found %t), want issue child", state, ok)
	}
	if state, ok := s.mrDeliveryState("team/app", 20); !ok || state.IssueID != "epic" {
		t.Fatalf("epic MR state = %+v (found %t), want issue epic", state, ok)
	}
}

// F1: analytics MR recovery loads run summaries without the prompt; it must
// still skip the child MRs an epic run quotes.
func TestRunSummaryMRRecoverySkipsEpicChildMRs(t *testing.T) {
	s := cvEStore(t)
	insertEpicChildrenTestRun(t, s, "epic-run", "epic", epicChildrenTestPrompt,
		"Epic https://git.example.com/team/app/-/merge_requests/20 with https://git.example.com/team/app/-/merge_requests/4")
	insertEpicChildrenTestRun(t, s, "child-only", "epic", epicChildrenTestPrompt,
		"Child https://git.example.com/team/app/-/merge_requests/4")
	summaries := []domain.Run{{ID: "epic-run"}, {ID: "child-only"}}
	texts := s.DeliveryRepo.mrTextsByRun(summaries)
	if texts["epic-run"] != "https://git.example.com/team/app/-/merge_requests/20" || texts["child-only"] != "" {
		t.Fatalf("mrTextsByRun = %+v", texts)
	}
	mrs, err := s.AnalyticsRepo.businessDeliveryMRs(summaries)
	if err != nil {
		t.Fatal(err)
	}
	if got := mrs["epic-run"]; len(got) != 1 || got[0].IID != 20 {
		t.Fatalf("businessDeliveryMRs epic-run = %+v", got)
	}
	if got := mrs["child-only"]; len(got) != 0 {
		t.Fatalf("businessDeliveryMRs child-only = %+v", got)
	}
}

// F1: the analytics delivery list must not fall back to resolving a run
// summary without its prompt; a child MR the epic only quotes (here in
// telemetry) must not become one of the epic's MRs.
func TestBuildDeliveriesSkipsEpicChildMRsOnSummaryFallback(t *testing.T) {
	s := cvEStore(t)
	insertEpicChildrenTestRun(t, s, "child-only", "epic", epicChildrenTestPrompt,
		"Child https://git.example.com/team/app/-/merge_requests/4")
	summary := domain.Run{ID: "child-only", Status: "succeeded", CreatedAt: time.Now().UTC(),
		ExecutionContext: domain.TelemetryContext{IssueID: "epic"},
		Telemetry:        []domain.TelemetryEvent{{Attributes: map[string]any{"url": "https://git.example.com/team/app/-/merge_requests/4"}}}}
	issues := map[string]domain.Issue{"epic": {ID: "epic", Title: "Epic"}}
	out := s.DeliveryRepo.buildDeliveries(domain.AnalyticsFilter{}, time.Now().UTC(), []domain.Run{summary}, nil, issues)
	for _, item := range out {
		if item.MRURL != "" {
			t.Fatalf("epic delivery took child MR %q", item.MRURL)
		}
	}
	// A run mrTextsByRun did not cover still loads its prompt before recovery.
	if got := runMRText(s.DeliveryRepo.withEpicChildPrompt(domain.Run{ID: "child-only", Telemetry: summary.Telemetry})); got != "" {
		t.Fatalf("runMRText with loaded prompt = %q, want none", got)
	}
}

// F3: the "LOOP completed" message of an epic run lists only its own MRs.
func TestShortRunDeliveryLinksSkipsEpicChildMRs(t *testing.T) {
	run := domain.Run{Input: epicChildrenTestPrompt, Nodes: map[string]*domain.NodeRun{
		"mr":       {Output: "Epic MR https://git.example.com/team/app/-/merge_requests/20 includes https://git.example.com/team/app/-/merge_requests/4"},
		"closeout": {Output: "child https://git.example.com/team/app/-/merge_requests/4"},
	}}
	if got := shortRunDeliveryLinks(run); got == "" || strings.Contains(got, "merge_requests/4") || !strings.Contains(got, "merge_requests/20") {
		t.Fatalf("shortRunDeliveryLinks = %q", got)
	}
	run.Input = "plain prompt"
	if got := shortRunDeliveryLinks(run); !strings.Contains(got, "merge_requests/4") {
		t.Fatalf("non-epic run must keep every MR, got %q", got)
	}
}

// F1: run summaries load a prompt truncated to 500 characters. For an epic
// prompt longer than that the summary input is non-empty but misses the
// epic-children block; MR recovery must still load the full prompt.
func TestMRRecoverySkipsEpicChildMRsWithTruncatedSummaryPrompt(t *testing.T) {
	s := cvEStore(t)
	long := strings.Repeat("Epic scope and repository context. ", 30) + "\n\n" + epicChildrenTestPrompt
	if len([]rune(long)) <= runSummaryInputLimit || strings.Index(long, domain.EpicChildrenPromptHeading) < runSummaryInputLimit {
		t.Fatal("test prompt must put the epic-children block past the summary limit")
	}
	insertEpicChildrenTestRun(t, s, "epic-run", "epic", long,
		"Epic https://git.example.com/team/app/-/merge_requests/20 with https://git.example.com/team/app/-/merge_requests/4")
	insertEpicChildrenTestRun(t, s, "child-only", "epic", long,
		"Child https://git.example.com/team/app/-/merge_requests/4")
	listed, _, err := s.RunsRepo.RunSummariesWithEventsFor(domain.AnalyticsFilter{}, "")
	if err != nil {
		t.Fatal(err)
	}
	summaries := map[string]domain.Run{}
	for _, run := range listed {
		summaries[run.ID] = run
	}
	epic, child := summaries["epic-run"], summaries["child-only"]
	if epic.Input == "" || strings.Contains(epic.Input, domain.EpicChildrenPromptHeading) {
		t.Fatalf("summary prompt should be truncated before the epic block, got %d chars", len(epic.Input))
	}
	runs := []domain.Run{epic, child}
	texts := s.DeliveryRepo.mrTextsByRun(runs)
	if texts["epic-run"] != "https://git.example.com/team/app/-/merge_requests/20" || texts["child-only"] != "" {
		t.Fatalf("mrTextsByRun = %+v", texts)
	}
	mrs, err := s.AnalyticsRepo.businessDeliveryMRs(runs)
	if err != nil {
		t.Fatal(err)
	}
	if got := mrs["epic-run"]; len(got) != 1 || got[0].IID != 20 {
		t.Fatalf("businessDeliveryMRs epic-run = %+v", got)
	}
	if got := mrs["child-only"]; len(got) != 0 {
		t.Fatalf("businessDeliveryMRs child-only = %+v", got)
	}
	child.Telemetry = []domain.TelemetryEvent{{Attributes: map[string]any{"url": "https://git.example.com/team/app/-/merge_requests/4"}}}
	child.Artifacts = nil
	if got := runMRText(s.DeliveryRepo.withEpicChildPrompt(child)); got != "" {
		t.Fatalf("runMRText with truncated summary prompt = %q, want none", got)
	}
}
