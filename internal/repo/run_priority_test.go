package repo

import (
	"slices"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func priorityStore(t *testing.T, limit int) *Store {
	t.Helper()
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err := s.SetPlatformRunnerRunLimit(limit, 1); err != nil {
		t.Fatal(err)
	}
	return s
}

func priorityIssue(t *testing.T, s *Store, id, priority string) {
	t.Helper()
	if err := s.PutIssue(domain.Issue{ID: id, ProjectID: "p", Title: id, Status: "todo", Priority: priority}); err != nil {
		t.Fatal(err)
	}
}

func priorityIssueRun(id, issueID string) domain.Run {
	run := admissionRun(id, "p")
	run.ExecutionContext.IssueID = issueID
	run.Nodes = map[string]*domain.NodeRun{"a": {NodeID: "a", Status: "pending"}, "b": {NodeID: "b", Status: "pending"}}
	return run
}

func putPriorityRun(t *testing.T, s *Store, run domain.Run) domain.Run {
	t.Helper()
	if err := s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	got, ok := s.RunState(run.ID)
	if !ok {
		t.Fatalf("run %s missing", run.ID)
	}
	return got
}

func eventTypes(run domain.Run) []string {
	var out []string
	for _, ev := range run.Events {
		out = append(out, ev.Type)
	}
	return out
}

func TestIssuePriorityRank(t *testing.T) {
	for priority, want := range map[string]int{"urgent": 3, " URGENT ": 3, "high": 2, "medium": 1, "low": 0, "": 0, "other": 0} {
		if got := domain.IssuePriorityRank(priority); got != want {
			t.Errorf("rank(%q) = %d, want %d", priority, got, want)
		}
	}
	if !domain.Preempting(domain.PriorityRankUrgent) || domain.Preempting(domain.PriorityRankHigh) {
		t.Fatal("only urgent preempts")
	}
}

func TestNewRunFreezesIssuePriorityAndStaleWritesKeepIt(t *testing.T) {
	s := priorityStore(t, 10)
	priorityIssue(t, s, "issue-urgent", "urgent")
	run := putPriorityRun(t, s, priorityIssueRun("urgent", "issue-urgent"))
	if run.PriorityRank != domain.PriorityRankUrgent {
		t.Fatalf("rank = %d", run.PriorityRank)
	}
	if plain := putPriorityRun(t, s, admissionRun("plain", "p")); plain.PriorityRank != 0 {
		t.Fatalf("run without issue rank = %d", plain.PriorityRank)
	}
	// A whole-run write from a snapshot taken before a change keeps the
	// columns owned by run_priority.go.
	stale := run
	if _, err := s.SetIssueRunsPriority("issue-urgent", domain.PriorityRankHigh); err != nil {
		t.Fatal(err)
	}
	stale.PriorityRank, stale.YieldRequestedBy, stale.YieldCount = 0, "", 0
	stale.Input = "edited"
	got := putPriorityRun(t, s, stale)
	if got.PriorityRank != domain.PriorityRankHigh || got.Input != "edited" {
		t.Fatalf("stale write: rank=%d input=%q", got.PriorityRank, got.Input)
	}
}

func TestSetIssueRunsPriorityTouchesOnlyLiveRuns(t *testing.T) {
	s := priorityStore(t, 10)
	priorityIssue(t, s, "issue", "low")
	live := putPriorityRun(t, s, priorityIssueRun("live", "issue"))
	done := putPriorityRun(t, s, priorityIssueRun("done", "issue"))
	done.Status = "succeeded"
	putPriorityRun(t, s, done)
	putPriorityRun(t, s, priorityIssueRun("other", ""))
	ids, err := s.SetIssueRunsPriority("issue", domain.PriorityRankUrgent)
	if err != nil || !slices.Equal(ids, []string{live.ID}) {
		t.Fatalf("changed %v, %v", ids, err)
	}
	if got, _ := s.RunState("done"); got.PriorityRank != 0 {
		t.Fatal("settled run reprioritized")
	}
	if ids, err := s.SetIssueRunsPriority("issue", domain.PriorityRankUrgent); err != nil || len(ids) != 0 {
		t.Fatalf("unchanged rank rewritten: %v, %v", ids, err)
	}
}

func TestUrgentRunOvertakesTheQueue(t *testing.T) {
	s := priorityStore(t, 2)
	priorityIssue(t, s, "issue-urgent", "urgent")
	priorityIssue(t, s, "issue-high", "high")
	putPriorityRun(t, s, admissionRun("holder-1", "p"))
	putPriorityRun(t, s, admissionRun("holder-2", "p"))
	for _, run := range []domain.Run{admissionRun("normal-1", "p"), priorityIssueRun("high", "issue-high"), admissionRun("normal-2", "p"), priorityIssueRun("urgent", "issue-urgent")} {
		if got := putPriorityRun(t, s, run); got.Status != "queued" {
			t.Fatalf("%s status = %s", run.ID, got.Status)
		}
	}
	free := func(id string) {
		run, _ := s.RunState(id)
		run.Status = "succeeded"
		putPriorityRun(t, s, run)
	}
	free("holder-1")
	if promoted, err := s.PromoteQueuedRuns(); err != nil || !slices.Equal(promoted, []string{"urgent"}) {
		t.Fatalf("first promotion = %v, %v", promoted, err)
	}
	free("holder-2")
	if promoted, err := s.PromoteQueuedRuns(); err != nil || !slices.Equal(promoted, []string{"high"}) {
		t.Fatalf("second promotion = %v, %v", promoted, err)
	}
	// With a free slot, a new urgent run is admitted although lower-ranked
	// runs still wait; a new normal run must still queue behind them.
	free("urgent")
	if got := putPriorityRun(t, s, priorityIssueRun("urgent-2", "issue-urgent")); got.Status != "running" {
		t.Fatalf("urgent with a free slot status = %s", got.Status)
	}
	free("urgent-2")
	if got := putPriorityRun(t, s, admissionRun("normal-3", "p")); got.Status != "queued" {
		t.Fatalf("normal overtook the queue: %s", got.Status)
	}
	if promoted, err := s.PromoteQueuedRuns(); err != nil || !slices.Equal(promoted, []string{"normal-1"}) {
		t.Fatalf("FIFO within a rank = %v, %v", promoted, err)
	}
}

func TestQueueOrderPagesByRank(t *testing.T) {
	s := priorityStore(t, 10)
	base := time.Now().UTC()
	var want []string
	for i := range autoQueuePageSize + 5 {
		run := autoAdmissionRun("auto-"+string(rune('a'+i%26))+string(rune('a'+i/26)), "p", 7)
		run.PriorityRank = i % 2 * domain.PriorityRankUrgent
		if err := s.EnqueueProjectAutoRun(run); err != nil {
			t.Fatal(err)
		}
		if err := s.DB.Table("runs").Where("id = ?", run.ID).Update("queue_entered_at", base.Add(time.Duration(i)*time.Second)).Error; err != nil {
			t.Fatal(err)
		}
		if i%2 == 1 {
			want = append(want, run.ID)
		}
	}
	for i := range autoQueuePageSize + 5 {
		if i%2 == 0 {
			want = append(want, "auto-"+string(rune('a'+i%26))+string(rune('a'+i/26)))
		}
	}
	var got []string
	if err := s.visitQueuedAutoRuns([]string{projectAutoBucketPrefix + "p"}, func(row runRow) bool {
		got = append(got, row.ID)
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("queue order\n got %v\nwant %v", got, want)
	}
}

// yieldFixture: a full bucket of limit 1 held by "victim", and an urgent run
// waiting for it.
func yieldFixture(t *testing.T) *Store {
	t.Helper()
	s := priorityStore(t, 1)
	priorityIssue(t, s, "issue-urgent", "urgent")
	putPriorityRun(t, s, priorityIssueRun("victim", ""))
	putPriorityRun(t, s, admissionRun("normal", "p"))
	if got := putPriorityRun(t, s, priorityIssueRun("urgent", "issue-urgent")); got.Status != "queued" {
		t.Fatalf("urgent status = %s", got.Status)
	}
	if err := s.TryAcquireRunLease("victim", "worker", 1, time.Minute); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRequestRunYieldGuards(t *testing.T) {
	s := yieldFixture(t)
	if ok, err := s.RequestRunYield("victim", "normal"); ok || err != nil {
		t.Fatalf("non-urgent preemptor accepted: %v, %v", ok, err)
	}
	if ok, err := s.RequestRunYield("urgent", "urgent"); ok || err != nil {
		t.Fatalf("queued run accepted as victim: %v, %v", ok, err)
	}
	if ok, err := s.RequestRunYield("victim", "urgent"); !ok || err != nil {
		t.Fatalf("request: %v, %v", ok, err)
	}
	got, _ := s.RunState("victim")
	if got.YieldRequestedBy != "urgent" || got.Status != "running" || !slices.Contains(eventTypes(got), domain.RunEventYieldRequested) {
		t.Fatalf("victim after request: by=%q status=%s events=%v", got.YieldRequestedBy, got.Status, eventTypes(got))
	}
	if ok, _ := s.RequestRunYield("victim", "urgent"); ok {
		t.Fatal("second request for the same preemptor accepted")
	}
	if ok, err := s.ClearRunYieldRequest("victim", "other"); ok || err != nil {
		t.Fatalf("cleared another preemptor's request: %v, %v", ok, err)
	}
	if ok, err := s.ClearRunYieldRequest("victim", "urgent"); !ok || err != nil {
		t.Fatalf("clear: %v, %v", ok, err)
	}
	// A bucket with a free slot needs no yield: promotion admits the waiter.
	if err := s.SetPlatformRunnerRunLimit(5, 1); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.RequestRunYield("victim", "urgent"); ok {
		t.Fatal("yield requested while the bucket has free slots")
	}
}

func TestYieldRunAdmissionRequeuesAtNodeBoundary(t *testing.T) {
	s := yieldFixture(t)
	if ok, err := s.RequestRunYield("victim", "urgent"); !ok || err != nil {
		t.Fatalf("request: %v, %v", ok, err)
	}
	victim, _ := s.RunState("victim")
	victim.Nodes["a"].Status = "running"
	putPriorityRun(t, s, victim)
	if ok, err := s.YieldRunAdmission("victim", "worker", 1); ok || err != nil {
		t.Fatalf("yielded with an active node: %v, %v", ok, err)
	}
	victim, _ = s.RunState("victim")
	victim.Nodes["a"].Status = "succeeded"
	putPriorityRun(t, s, victim)
	if ok, _ := s.YieldRunAdmission("victim", "other-worker", 1); ok {
		t.Fatal("non-owner yielded the run")
	}
	if ok, err := s.YieldRunAdmission("victim", "worker", 1); !ok || err != nil {
		t.Fatalf("yield: %v, %v", ok, err)
	}
	got, _ := s.RunState("victim")
	if got.Status != "queued" || got.AdmissionState != "queued" || got.YieldRequestedBy != "" || got.YieldCount != 1 ||
		got.OwnerInstanceID != "" || got.QueueEnteredAt.IsZero() || got.Nodes["a"].Status != "succeeded" {
		t.Fatalf("yielded run: %+v", got)
	}
	if !slices.Contains(eventTypes(got), domain.RunEventYielded) {
		t.Fatalf("events = %v", eventTypes(got))
	}
	// The urgent run takes the slot; the yielded run heads its rank ahead of
	// the normal run that queued after it was created.
	if promoted, err := s.PromoteQueuedRuns(); err != nil || !slices.Equal(promoted, []string{"urgent"}) {
		t.Fatalf("promotion after yield = %v, %v", promoted, err)
	}
	urgent, _ := s.RunState("urgent")
	urgent.Status = "succeeded"
	putPriorityRun(t, s, urgent)
	if promoted, err := s.PromoteQueuedRuns(); err != nil || !slices.Equal(promoted, []string{"victim"}) {
		t.Fatalf("yielded run lost its place: %v, %v", promoted, err)
	}
	got, _ = s.RunState("victim")
	if got.Status != "running" || got.Events[len(got.Events)-1].Type != domain.RunEventResumedAfterYield {
		t.Fatalf("resumed run: status=%s events=%v", got.Status, eventTypes(got))
	}
	if wait, ok := s.ResumedAfterYieldWait("victim"); !ok || wait < 0 {
		t.Fatalf("wait after yield = %v, %v", wait, ok)
	}
	if _, ok := s.ResumedAfterYieldWait("normal"); ok {
		t.Fatal("a run that never yielded reports a wait")
	}
}

// A yield only helps when the one slot it frees admits the preemptor. A bucket
// over its limit (slots pinned by rows no candidate can free) gets no request.
func TestYieldNotRequestedWhenBucketIsOverFull(t *testing.T) {
	s := yieldFixture(t)
	now := time.Now().UTC()
	pinned := runRow{ID: "pinned", Status: "waiting", AdmissionState: "held", QuotaBucket: ptr(PlatformAdmissionBucketKey), YieldCount: domain.MaxRunYields, Revision: 1, Updated: &now}
	if err := s.DB.Create(&pinned).Error; err != nil {
		t.Fatal(err)
	}
	if ok, err := s.RequestRunYield("victim", "urgent"); ok || err != nil {
		t.Fatalf("yield requested from an over-full bucket: %v, %v", ok, err)
	}
	if ok, err := s.ReleaseParkedRunSlot("victim", "urgent"); ok || err != nil {
		t.Fatalf("parked release in an over-full bucket: %v, %v", ok, err)
	}
	if err := s.DB.Model(&runRow{}).Where("id = ?", "pinned").Update("admission_state", "released").Error; err != nil {
		t.Fatal(err)
	}
	if ok, err := s.RequestRunYield("victim", "urgent"); !ok || err != nil {
		t.Fatalf("yield refused once the bucket is exactly full: %v, %v", ok, err)
	}
}

func TestYieldRunAdmissionWithdrawsWhenPreemptorIsGone(t *testing.T) {
	s := yieldFixture(t)
	if ok, err := s.RequestRunYield("victim", "urgent"); !ok || err != nil {
		t.Fatalf("request: %v, %v", ok, err)
	}
	if cancelled, err := s.CancelQueuedRun("urgent"); !cancelled || err != nil {
		t.Fatalf("cancel urgent: %v, %v", cancelled, err)
	}
	if ok, err := s.YieldRunAdmission("victim", "worker", 1); ok || err != nil {
		t.Fatalf("yielded for a cancelled preemptor: %v, %v", ok, err)
	}
	got, _ := s.RunState("victim")
	if got.Status != "running" || got.AdmissionState != "held" || got.YieldRequestedBy != "" {
		t.Fatalf("victim kept a stale request: status=%s admission=%s by=%q", got.Status, got.AdmissionState, got.YieldRequestedBy)
	}
}

func TestYieldBudgetAndCancelSemantics(t *testing.T) {
	s := yieldFixture(t)
	if err := s.DB.Table("runs").Where("id = ?", "victim").Update("yield_count", domain.MaxRunYields).Error; err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.RequestRunYield("victim", "urgent"); ok {
		t.Fatal("run asked to yield beyond its budget")
	}
	if err := s.DB.Table("runs").Where("id = ?", "victim").Update("yield_count", 0).Error; err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.RequestRunYield("victim", "urgent"); !ok {
		t.Fatal("request refused")
	}
	if ok, _ := s.YieldRunAdmission("victim", "worker", 1); !ok {
		t.Fatal("yield refused")
	}
	if cancelled, err := s.CancelQueuedRun("victim"); !cancelled || err != nil {
		t.Fatalf("cancel yielded: %v, %v", cancelled, err)
	}
	if got, _ := s.RunState("victim"); got.Status != "cancelled" || got.AdmissionState != "released" {
		t.Fatalf("yielded cancel: status=%s admission=%s", got.Status, got.AdmissionState)
	}
	if got, _ := s.RunState("normal"); got.Status != "queued" {
		t.Fatal("fixture changed")
	}
	if cancelled, _ := s.CancelQueuedRun("normal"); !cancelled {
		t.Fatal("cancel never-started")
	}
	if got, _ := s.RunState("normal"); got.AdmissionState != "unstarted" {
		t.Fatalf("never-started cancel admission = %s", got.AdmissionState)
	}
}

func TestReleaseParkedRunSlot(t *testing.T) {
	s := yieldFixture(t)
	if ok, _ := s.ReleaseParkedRunSlot("victim", "urgent"); ok {
		t.Fatal("released the slot of a running run")
	}
	victim, _ := s.RunState("victim")
	victim.Status = "waiting"
	victim.Nodes["a"].Status = "waiting_approval"
	putPriorityRun(t, s, victim)
	if ok, err := s.ReleaseParkedRunSlot("victim", "urgent"); !ok || err != nil {
		t.Fatalf("release: %v, %v", ok, err)
	}
	got, _ := s.RunState("victim")
	if got.Status != "waiting" || got.AdmissionState != "released" || got.YieldCount != 1 || !slices.Contains(eventTypes(got), domain.RunEventSlotReleased) {
		t.Fatalf("parked run: status=%s admission=%s yields=%d events=%v", got.Status, got.AdmissionState, got.YieldCount, eventTypes(got))
	}
	if ok, _ := s.ReleaseParkedRunSlot("victim", "urgent"); ok {
		t.Fatal("released twice")
	}
	if promoted, err := s.PromoteQueuedRuns(); err != nil || !slices.Equal(promoted, []string{"urgent"}) {
		t.Fatalf("promotion after release = %v, %v", promoted, err)
	}
	// Approving the parked run now queues it behind the full bucket.
	got.Status = "running"
	got.Nodes["a"].Status = "succeeded"
	if after := putPriorityRun(t, s, got); after.Status != "queued" {
		t.Fatalf("approved released run status = %s", after.Status)
	}
}

func TestRunnerTaskClaimFollowsRunPriority(t *testing.T) {
	s := priorityStore(t, 10)
	priorityIssue(t, s, "issue-urgent", "urgent")
	putPriorityRun(t, s, admissionRun("normal", "p"))
	putPriorityRun(t, s, priorityIssueRun("urgent", "issue-urgent"))
	base := time.Now().UTC().Add(-time.Minute)
	for i, task := range []domain.RunnerTask{
		{ID: "t-cleanup", Provider: "terminal"},
		{ID: "t-normal", Provider: "terminal", RunID: "normal"},
		{ID: "t-urgent", Provider: "terminal", RunID: "urgent"},
	} {
		task.CreatedAt = base.Add(time.Duration(i) * time.Second)
		if err := s.PutRunnerTask(task); err != nil {
			t.Fatal(err)
		}
	}
	var order []string
	for range 3 {
		task, ok, err := s.ClaimRunnerTask("runner", []string{"terminal"}, time.Now().UTC(), time.Minute)
		if err != nil || !ok {
			t.Fatalf("claim: %v, %v", ok, err)
		}
		order = append(order, task.ID)
	}
	if !slices.Equal(order, []string{"t-urgent", "t-cleanup", "t-normal"}) {
		t.Fatalf("claim order = %v", order)
	}
}

func TestYieldCandidatesPreferStoppedRunsAndFailedReleasesInPlace(t *testing.T) {
	s := priorityStore(t, 3)
	priorityIssue(t, s, "issue-urgent", "urgent")
	priorityIssue(t, s, "issue-high", "high")
	putPriorityRun(t, s, priorityIssueRun("running-high", "issue-high"))
	putPriorityRun(t, s, priorityIssueRun("running-low", ""))
	failed := putPriorityRun(t, s, priorityIssueRun("failed", ""))
	failed.Status = "failed"
	putPriorityRun(t, s, failed)
	if got := putPriorityRun(t, s, priorityIssueRun("urgent", "issue-urgent")); got.Status != "queued" {
		t.Fatalf("urgent status = %s", got.Status)
	}
	candidates, err := s.YieldCandidates([]string{PlatformAdmissionBucketKey}, domain.PriorityRankUrgent)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, c := range candidates {
		ids = append(ids, c.ID)
	}
	if !slices.Equal(ids, []string{"failed", "running-low", "running-high"}) {
		t.Fatalf("candidate order = %v", ids)
	}
	if ok, err := s.ReleaseParkedRunSlot("failed", "urgent"); !ok || err != nil {
		t.Fatalf("release failed run: %v, %v", ok, err)
	}
	if got, _ := s.RunState("failed"); got.Status != "failed" || got.AdmissionState != "released" {
		t.Fatalf("failed run: status=%s admission=%s", got.Status, got.AdmissionState)
	}
	if promoted, err := s.PromoteQueuedRuns(); err != nil || !slices.Equal(promoted, []string{"urgent"}) {
		t.Fatalf("promotion = %v, %v", promoted, err)
	}
	preemptors, err := s.QueuedPreemptors()
	if err != nil || len(preemptors) != 0 {
		t.Fatalf("preemptors after promotion = %v, %v", preemptors, err)
	}
}

func TestReconcileLiveRunPrioritiesFollowsAnyIssueWrite(t *testing.T) {
	s := priorityStore(t, 10)
	priorityIssue(t, s, "issue", "low")
	putPriorityRun(t, s, priorityIssueRun("live", "issue"))
	done := putPriorityRun(t, s, priorityIssueRun("done", "issue"))
	done.Status = "succeeded"
	putPriorityRun(t, s, done)
	putPriorityRun(t, s, priorityIssueRun("no-issue", ""))
	if changed, err := s.ReconcileLiveRunPriorities(); err != nil || len(changed) != 0 {
		t.Fatalf("nothing to reconcile: %v, %v", changed, err)
	}
	// A write that bypasses the handlers (tracker sync, MCP) changes the issue.
	priorityIssue(t, s, "issue", "urgent")
	if changed, err := s.ReconcileLiveRunPriorities(); err != nil || !slices.Equal(changed, []string{"live"}) {
		t.Fatalf("reconciled %v, %v", changed, err)
	}
	if got, _ := s.RunState("live"); got.PriorityRank != domain.PriorityRankUrgent {
		t.Fatalf("rank = %d", got.PriorityRank)
	}
	if got, _ := s.RunState("done"); got.PriorityRank != 0 {
		t.Fatal("settled run reconciled")
	}
}

func TestOpenUrgentIssues(t *testing.T) {
	s := priorityStore(t, 10)
	for id, v := range map[string][2]string{"u-open": {"urgent", "todo"}, "u-done": {"urgent", "done"}, "h-open": {"high", "todo"}, "u-caps": {" URGENT", "backlog"}} {
		if err := s.PutIssue(domain.Issue{ID: id, ProjectID: "p", Title: id, Status: v[1], Priority: v[0]}); err != nil {
			t.Fatal(err)
		}
	}
	var ids []string
	for _, issue := range s.OpenUrgentIssues() {
		ids = append(ids, issue.ID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"u-caps", "u-open"}) {
		t.Fatalf("open urgent = %v", ids)
	}
}

// The indexed priority column follows every issue write, normalized, and the
// rank lookup reads it instead of the payload.
func TestIssuePriorityColumnFollowsIssueWrites(t *testing.T) {
	s := priorityStore(t, 10)
	column := func(id string) string {
		var row issueRow
		if err := s.DB.Select("priority").Where("id = ?", id).First(&row).Error; err != nil {
			t.Fatal(err)
		}
		return row.Priority
	}
	issue := domain.Issue{ID: "col", ProjectID: "p", Title: "col", Status: "todo", Priority: " Urgent "}
	if err := s.PutIssue(issue); err != nil {
		t.Fatal(err)
	}
	if got := column("col"); got != "urgent" {
		t.Fatalf("priority column = %q", got)
	}
	issue.Priority = "high"
	if err := s.PutIssue(issue); err != nil {
		t.Fatal(err)
	}
	if got := column("col"); got != "high" {
		t.Fatalf("priority column after update = %q", got)
	}
	ranks, err := s.IssuePriorityRanks([]string{"col", "missing"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ranks) != 1 || ranks["col"] != domain.PriorityRankHigh {
		t.Fatalf("ranks = %v", ranks)
	}
	if len(s.OpenUrgentIssues()) != 0 {
		t.Fatal("a high issue is listed as urgent")
	}
}

// Yield requests left on settled runs are inert: they are not listed and do
// not count as the preemptor's pending request.
func TestPendingYieldRequestsIgnoreSettledRuns(t *testing.T) {
	s := priorityStore(t, 10)
	for id, status := range map[string]string{"r-live": "running", "r-failed": "failed", "r-done": "succeeded"} {
		run := putPriorityRun(t, s, priorityIssueRun(id, "i"))
		if err := s.DB.Model(&runRow{}).Where("id = ?", run.ID).
			Updates(map[string]any{"status": status, "yield_requested_by": "u"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	reqs, err := s.PendingYieldRequests()
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, req := range reqs {
		ids = append(ids, req.RunID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"r-failed", "r-live"}) {
		t.Fatalf("pending requests = %v", ids)
	}
}

// Failed runs holding their slot follow the requirement's priority; failed
// runs that released it take the current rank when they re-enter admission.
func TestRankFollowsFailedSlotHolders(t *testing.T) {
	s := priorityStore(t, 10)
	priorityIssue(t, s, "issue", "low")
	held := putPriorityRun(t, s, priorityIssueRun("failed-held", "issue"))
	held.Status = "failed"
	putPriorityRun(t, s, held)
	released := putPriorityRun(t, s, priorityIssueRun("failed-released", "issue"))
	released.Status = "failed"
	putPriorityRun(t, s, released)
	if err := s.DB.Model(&runRow{}).Where("id = ?", "failed-released").Update("admission_state", "released").Error; err != nil {
		t.Fatal(err)
	}

	priorityIssue(t, s, "issue", "urgent")
	changed, err := s.ReconcileLiveRunPriorities()
	if err != nil || !slices.Equal(changed, []string{"failed-held"}) {
		t.Fatalf("reconciled %v, %v", changed, err)
	}
	if got, _ := s.RunState("failed-released"); got.PriorityRank != 0 {
		t.Fatalf("a released failed run was reconciled: rank %d", got.PriorityRank)
	}
	// Retrying it re-enters admission at the requirement's current rank.
	retry, _ := s.RunState("failed-released")
	retry.Status = "running"
	if got := putPriorityRun(t, s, retry); got.PriorityRank != domain.PriorityRankUrgent {
		t.Fatalf("retried run rank = %d", got.PriorityRank)
	}

	priorityIssue(t, s, "issue", "high")
	ids, err := s.SetIssueRunsPriority("issue", domain.PriorityRankHigh)
	slices.Sort(ids)
	if err != nil || !slices.Equal(ids, []string{"failed-held", "failed-released"}) {
		t.Fatalf("SetIssueRunsPriority = %v, %v", ids, err)
	}
}

// A run whose rank rose to its requester's no longer owes it the slot.
func TestYieldWithdrawnWhenVictimRankRises(t *testing.T) {
	s := yieldFixture(t)
	if ok, err := s.RequestRunYield("victim", "urgent"); !ok || err != nil {
		t.Fatalf("request: %v, %v", ok, err)
	}
	if err := s.DB.Model(&runRow{}).Where("id = ?", "victim").Update("priority_rank", domain.PriorityRankUrgent).Error; err != nil {
		t.Fatal(err)
	}
	reqs, err := s.PendingYieldRequests()
	if err != nil || len(reqs) != 1 || reqs[0].Rank != domain.PriorityRankUrgent {
		t.Fatalf("pending = %+v, %v", reqs, err)
	}
	if ok, err := s.YieldRunAdmission("victim", "worker", 1); ok || err != nil {
		t.Fatalf("an equal-rank run yielded: %v, %v", ok, err)
	}
	got, _ := s.RunState("victim")
	if got.Status != "running" || got.YieldRequestedBy != "" || got.YieldCount != 0 {
		t.Fatalf("victim: status=%s by=%q yields=%d", got.Status, got.YieldRequestedBy, got.YieldCount)
	}
}

// One waiter has at most one pending victim, also across buckets (a
// project-auto waiter is planned against several). The requester's row lock
// serializes concurrent workers; SQLite serializes writers anyway, so this
// test covers the rule, the MySQL lock order follows run_admission.go.
func TestOnePendingYieldPerWaiterAcrossBuckets(t *testing.T) {
	s := yieldFixture(t)
	if err := s.PutRunner(domain.Runner{ID: "r1", OwnerUserID: 1, Status: domain.RunnerStatusOnline}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRunnerRunLimit("r1", 1); err != nil {
		t.Fatal(err)
	}
	other := priorityIssueRun("victim-runner", "")
	other.ExecutionContext.ExecutionMode, other.ExecutionContext.ExecutionRunnerID = domain.ExecutionModeRunner, "r1"
	if got := putPriorityRun(t, s, other); got.Status != "running" {
		t.Fatalf("runner victim status = %s", got.Status)
	}
	if ok, err := s.RequestRunYield("victim", "urgent"); !ok || err != nil {
		t.Fatalf("first request: %v, %v", ok, err)
	}
	if ok, err := s.RequestRunYield("victim-runner", "urgent"); ok || err != nil {
		t.Fatalf("second victim in another bucket: %v, %v", ok, err)
	}
}

// Freeing a parked or failed slot counts as the waiter's one pending victim:
// across buckets a second release (or request) for it is refused until the
// next planning pass withdraws the marker.
func TestReleaseParkedRunSlotFreesOneSlotPerWaiter(t *testing.T) {
	s := yieldFixture(t)
	if err := s.PutRunner(domain.Runner{ID: "r1", OwnerUserID: 1, Status: domain.RunnerStatusOnline}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRunnerRunLimit("r1", 1); err != nil {
		t.Fatal(err)
	}
	other := priorityIssueRun("parked-runner", "")
	other.ExecutionContext.ExecutionMode, other.ExecutionContext.ExecutionRunnerID = domain.ExecutionModeRunner, "r1"
	putPriorityRun(t, s, other)
	for _, id := range []string{"victim", "parked-runner"} {
		run, _ := s.RunState(id)
		run.Status = "waiting"
		run.Nodes["a"].Status = "waiting_approval"
		putPriorityRun(t, s, run)
	}
	if ok, err := s.ReleaseParkedRunSlot("victim", "urgent"); !ok || err != nil {
		t.Fatalf("first release: %v, %v", ok, err)
	}
	if got, _ := s.RunState("victim"); got.YieldRequestedBy != "urgent" {
		t.Fatalf("released run marker = %q", got.YieldRequestedBy)
	}
	if ok, err := s.ReleaseParkedRunSlot("parked-runner", "urgent"); ok || err != nil {
		t.Fatalf("second release in another bucket: %v, %v", ok, err)
	}
	if ok, err := s.ClearRunYieldRequest("victim", "urgent"); !ok || err != nil {
		t.Fatalf("withdraw marker: %v, %v", ok, err)
	}
	if ok, err := s.ReleaseParkedRunSlot("parked-runner", "urgent"); !ok || err != nil {
		t.Fatalf("release after the marker was withdrawn: %v, %v", ok, err)
	}
}

// A pending request on a running run also blocks a release for that waiter.
func TestReleaseParkedRunSlotRefusedWhileRequestPending(t *testing.T) {
	s := priorityStore(t, 2)
	priorityIssue(t, s, "issue-urgent", "urgent")
	putPriorityRun(t, s, priorityIssueRun("running", ""))
	parked := putPriorityRun(t, s, priorityIssueRun("parked", ""))
	parked.Status = "waiting"
	parked.Nodes["a"].Status = "waiting_approval"
	putPriorityRun(t, s, parked)
	if got := putPriorityRun(t, s, priorityIssueRun("urgent", "issue-urgent")); got.Status != "queued" {
		t.Fatalf("urgent status = %s", got.Status)
	}
	if ok, err := s.RequestRunYield("running", "urgent"); !ok || err != nil {
		t.Fatalf("request: %v, %v", ok, err)
	}
	if ok, err := s.ReleaseParkedRunSlot("parked", "urgent"); ok || err != nil {
		t.Fatalf("release with a request pending: %v, %v", ok, err)
	}
}

// Runs from before admission states (NULL or empty admission_state) occupy
// their bucket, so they may yield and their rank follows the requirement.
func TestRunsWithoutAdmissionStateCountAsHeld(t *testing.T) {
	for _, state := range []any{nil, ""} {
		s := priorityStore(t, 2)
		priorityIssue(t, s, "issue-urgent", "urgent")
		priorityIssue(t, s, "issue-low", "low")
		putPriorityRun(t, s, priorityIssueRun("victim", ""))
		failed := putPriorityRun(t, s, priorityIssueRun("legacy-failed", "issue-low"))
		failed.Status = "failed"
		putPriorityRun(t, s, failed)
		if got := putPriorityRun(t, s, priorityIssueRun("urgent", "issue-urgent")); got.Status != "queued" {
			t.Fatalf("urgent status = %s", got.Status)
		}
		if err := s.DB.Model(&runRow{}).Where("id IN ?", []string{"victim", "legacy-failed"}).Update("admission_state", state).Error; err != nil {
			t.Fatal(err)
		}
		candidates, err := s.YieldCandidates([]string{PlatformAdmissionBucketKey}, domain.PriorityRankUrgent)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, c := range candidates {
			ids = append(ids, c.ID)
		}
		if !slices.Contains(ids, "victim") || !slices.Contains(ids, "legacy-failed") {
			t.Fatalf("state %v: candidates = %v", state, ids)
		}
		if ok, err := s.RequestRunYield("victim", "urgent"); !ok || err != nil {
			t.Fatalf("state %v: request: %v, %v", state, ok, err)
		}
		priorityIssue(t, s, "issue-low", "high")
		if changed, err := s.ReconcileLiveRunPriorities(); err != nil || !slices.Contains(changed, "legacy-failed") {
			t.Fatalf("state %v: reconciled %v, %v", state, changed, err)
		}
	}
}

// A failed Runner cleanup of a yielded run waiting in the queue is retried
// like one of a stopped run; a queued run that never yielded is left alone.
func TestYieldedQueuedRunCleanupCanBeReset(t *testing.T) {
	s := priorityStore(t, 10)
	cleaned := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	for id, yields := range map[string]int{"yielded": 1, "plain": 0} {
		putPriorityRun(t, s, priorityIssueRun(id, ""))
		if err := s.DB.Model(&runRow{}).Where("id = ?", id).Updates(map[string]any{
			"status": "queued", "admission_state": "queued", "yield_count": yields, "workspace_cleaned_at": cleaned,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	var listed []string
	for _, run := range s.CleanedYieldedSOPRuns() {
		listed = append(listed, run.ID)
	}
	if !slices.Equal(listed, []string{"yielded"}) {
		t.Fatalf("CleanedYieldedSOPRuns = %v", listed)
	}
	for _, id := range []string{"yielded", "plain"} {
		run, _ := s.RunState(id)
		if err := s.ResetSettledRunWorkspaceCleanup(id, run.WorkspaceCleanedAt, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := s.RunState("yielded"); !got.WorkspaceCleanedAt.IsZero() {
		t.Fatal("yielded run cleanup not reset")
	}
	if got, _ := s.RunState("plain"); got.WorkspaceCleanedAt.IsZero() {
		t.Fatal("queued run that never yielded was reset")
	}
}

// A run with an open human gate never goes back to the queue, where it could
// not be approved. Parking it at the gate withdraws the request so the
// planner can release the parked slot on its next pass.
func TestOpenGateBlocksYieldAndParkingWithdrawsRequest(t *testing.T) {
	s := yieldFixture(t)
	if ok, err := s.RequestRunYield("victim", "urgent"); !ok || err != nil {
		t.Fatalf("request: %v, %v", ok, err)
	}
	victim, _ := s.RunState("victim")
	victim.Nodes["a"].Status = "waiting_approval"
	victim = putPriorityRun(t, s, victim)
	if ok, err := s.YieldRunAdmission("victim", "worker", 1); ok || err != nil {
		t.Fatalf("yielded with an open gate: %v, %v", ok, err)
	}
	victim, _ = s.RunState("victim")
	if victim.Status != "running" || victim.YieldRequestedBy != "urgent" {
		t.Fatalf("victim after refused yield: status=%s by=%q", victim.Status, victim.YieldRequestedBy)
	}
	if parked, err := s.ParkRunForApproval(victim, false); !parked || err != nil {
		t.Fatalf("park: %v, %v", parked, err)
	}
	got, _ := s.RunState("victim")
	if got.Status != "waiting" || got.YieldRequestedBy != "" || !got.AcceptsApproval() {
		t.Fatalf("parked victim: status=%s by=%q", got.Status, got.YieldRequestedBy)
	}
	if ok, err := s.ReleaseParkedRunSlot("victim", "urgent"); !ok || err != nil {
		t.Fatalf("release parked slot: %v, %v", ok, err)
	}
}
