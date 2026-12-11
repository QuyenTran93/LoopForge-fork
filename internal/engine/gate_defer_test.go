package engine

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/locale"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

const deferTestProject = "proj-defer"

// deferTestEngine stores a small project: #1 is the requirement the LOOP
// runs for, #2 and #3 are open, #4 is delivered, and #5 belongs to another
// project. prompt drives the mock agent's gate decision.
func deferTestEngine(t *testing.T, prompt string, sibling bool) (*Engine, *repo.Store, domain.WorkflowDefinition) {
	t.Helper()
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	for _, issue := range []domain.Issue{
		{ID: "issue-a", ProjectID: deferTestProject, Number: 1, Title: "A", Status: "in_progress"},
		{ID: "issue-b", ProjectID: deferTestProject, Number: 2, Title: "B", Status: "todo"},
		{ID: "issue-c", ProjectID: deferTestProject, Number: 3, Title: "C", Status: "backlog"},
		{ID: "issue-d", ProjectID: deferTestProject, Number: 4, Title: "D", Status: "done"},
		{ID: "issue-x", ProjectID: "proj-other", Number: 5, Title: "X", Status: "todo"},
	} {
		if err := s.PutIssue(issue); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PutAgent(domain.AgentDefinition{ID: "defer-agent", Name: "defer-agent", ExecutorID: "mock", Prompt: prompt}); err != nil {
		t.Fatal(err)
	}
	wf := domain.WorkflowDefinition{ID: "defer-wf", Name: "defer", SandboxProfileID: "test-native",
		Nodes: []domain.WorkflowNode{{ID: "implement", Name: "implement", Type: "agent", AgentID: "defer-agent", ExecutorID: "mock", MaxAttempts: 1}},
	}
	if sibling {
		wf.Nodes = append(wf.Nodes, scriptNode("slow", "sleep 30"))
	}
	if err := s.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	return New(s, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces"))), s, wf
}

func startDeferRun(t *testing.T, e *Engine, wf domain.WorkflowDefinition, issueID string) domain.Run {
	t.Helper()
	ec := domain.TelemetryContext{ProjectID: deferTestProject, ExecutionMode: domain.ExecutionModeCloud, Language: string(locale.English)}
	if issueID != "" {
		ec.IssueID, ec.IssueNumber = issueID, 1
	}
	run, err := e.StartWithRepositoriesContext(wf.ID, "", nil, ec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Cancel(run.ID) })
	return run
}

// requireDeferDowngraded asserts the refused defer became a human decision
// whose actionRequired names the refusal, and nothing was recorded.
func requireDeferDowngraded(t *testing.T, s *repo.Store, runID, want string) {
	t.Helper()
	waitFor(t, s, runID, "waiting")
	got, _ := s.Run(runID)
	node := got.Nodes["implement"]
	if node.Status != "waiting_approval" || node.GateResult == nil || node.GateResult.Decision != "human" {
		t.Fatalf("implement = %+v gate=%+v", node, node.GateResult)
	}
	if !strings.Contains(node.GateResult.ActionRequired, want) {
		t.Fatalf("actionRequired %q does not explain %q", node.GateResult.ActionRequired, want)
	}
	if got.Deferral != nil {
		t.Fatalf("refused defer recorded a deferral: %+v", got.Deferral)
	}
	if issue, _ := s.Issue("issue-a"); len(issue.DependsOn) != 0 {
		t.Fatalf("refused defer changed dependsOn: %v", issue.DependsOn)
	}
}

// (a) A valid defer records the dependency, stops the running sibling and
// ends the run cancelled with a deferral instead of waiting for a person.
func TestGateDeferEndsRunAndRecordsDependency(t *testing.T) {
	t.Parallel()
	e, s, wf := deferTestEngine(t, "[[mock:gate=defer]][[mock:waitFor=#2,issue-c,#4]][[mock:reason=base branch lacks the API from #2]]", true)
	if _, err := s.PatchIssue("issue-a", func(issue *domain.Issue) error {
		issue.DependsOn = []string{"issue-d"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	run := startDeferRun(t, e, wf, "issue-a")
	waitFor(t, s, run.ID, "cancelled")
	got, _ := s.Run(run.ID)
	if got.Deferral == nil || got.Deferral.NodeID != "implement" || strings.Join(got.Deferral.WaitFor, ",") != "issue-b,issue-c" || got.Deferral.Reason != "base branch lacks the API from #2" {
		t.Fatalf("deferral = %+v", got.Deferral)
	}
	for id, node := range got.Nodes {
		if node.Status == "waiting_approval" || node.Status == "running" {
			t.Fatalf("node %s left %s after defer", id, node.Status)
		}
	}
	if node := got.Nodes["implement"]; node.Status != "cancelled" || node.GateResult == nil || node.GateResult.Decision != "defer" {
		t.Fatalf("implement = %+v", node)
	}
	if slow := got.Nodes["slow"]; slow == nil || slow.Status != "cancelled" {
		t.Fatalf("running sibling was not stopped: %+v", slow)
	}
	finished := false
	for _, event := range got.Events {
		if event.Type == "run.cancelled" && event.Message == "Deferred: waiting for #2, #3" {
			finished = true
		}
	}
	if !finished {
		t.Fatalf("run events miss the deferral message: %+v", got.Events)
	}
	issue, _ := s.Issue("issue-a")
	if strings.Join(issue.DependsOn, ",") != "issue-d,issue-b,issue-c" {
		t.Fatalf("dependsOn = %v", issue.DependsOn)
	}
	if issue.Status != "in_progress" {
		t.Fatalf("defer must not change the issue status here, got %s", issue.Status)
	}
	last := issue.Operations[len(issue.Operations)-1]
	if last.Actor != "LoopForge" || last.Action != "defer" || !strings.Contains(last.Detail, "#2, #3") || !strings.Contains(last.Detail, "base branch lacks the API from #2") {
		t.Fatalf("operation = %+v", last)
	}
}

// (b) Waiting only for delivered requirements is refused.
func TestGateDeferAllDeliveredBecomesHuman(t *testing.T) {
	t.Parallel()
	e, s, wf := deferTestEngine(t, "[[mock:gate=defer]][[mock:waitFor=#4]]", false)
	run := startDeferRun(t, e, wf, "issue-a")
	requireDeferDowngraded(t, s, run.ID, "already delivered")
}

// (c) A requirement of another project cannot be waited for.
func TestGateDeferOtherProjectBecomesHuman(t *testing.T) {
	t.Parallel()
	e, s, wf := deferTestEngine(t, "[[mock:gate=defer]][[mock:waitFor=issue-x]]", false)
	run := startDeferRun(t, e, wf, "issue-a")
	requireDeferDowngraded(t, s, run.ID, `"issue-x" is not an issue of this project`)
}

// (d) A dependency that would wait in a cycle is refused.
func TestGateDeferCycleBecomesHuman(t *testing.T) {
	t.Parallel()
	e, s, wf := deferTestEngine(t, "[[mock:gate=defer]][[mock:waitFor=#2]]", false)
	if _, err := s.PatchIssue("issue-b", func(issue *domain.Issue) error {
		issue.DependsOn = []string{"issue-a"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	run := startDeferRun(t, e, wf, "issue-a")
	requireDeferDowngraded(t, s, run.ID, "wait on each other")
}

// (e) The third consecutive deferral needs a person.
func TestGateDeferThirdTimeBecomesHuman(t *testing.T) {
	t.Parallel()
	e, s, wf := deferTestEngine(t, "[[mock:gate=defer]][[mock:waitFor=#2]]", false)
	for _, id := range []string{"old-1", "old-2"} {
		if err := s.PutRun(domain.Run{ID: "run-" + id, Status: "cancelled", Nodes: map[string]*domain.NodeRun{}, ExecutionContext: domain.TelemetryContext{IssueID: "issue-a"},
			Deferral: &domain.RunDeferral{NodeID: "implement", Reason: "earlier", WaitFor: []string{"issue-c"}}}); err != nil {
			t.Fatal(err)
		}
		if err := s.PutTask(domain.Task{ID: "task-" + id, IssueID: "issue-a", RunID: "run-" + id, Status: "cancelled"}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	run := startDeferRun(t, e, wf, "issue-a")
	requireDeferDowngraded(t, s, run.ID, "deferred 2 times in a row")
}

// A failed task between deferrals resets the consecutive count.
func TestConsecutiveIssueDeferralsStopsAtOtherTask(t *testing.T) {
	t.Parallel()
	e, s, _ := deferTestEngine(t, "", false)
	put := func(id, status string, deferral bool) {
		run := domain.Run{ID: "run-" + id, Status: "cancelled", Nodes: map[string]*domain.NodeRun{}}
		if deferral {
			run.Deferral = &domain.RunDeferral{NodeID: "n", Reason: "r", WaitFor: []string{"issue-b"}}
		}
		if err := s.PutRun(run); err != nil {
			t.Fatal(err)
		}
		if err := s.PutTask(domain.Task{ID: "task-" + id, IssueID: "issue-a", RunID: run.ID, Status: status}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	put("1", "deferred", false)
	put("2", "failed", false)
	put("3", "cancelled", true)
	put("current", "running", false)
	if got := e.consecutiveIssueDeferrals("issue-a", "run-current"); got != 1 {
		t.Fatalf("consecutive deferrals = %d, want 1", got)
	}
}

// (f) A run that is not attached to an issue cannot defer.
func TestGateDeferWithoutIssueBecomesHuman(t *testing.T) {
	t.Parallel()
	e, s, wf := deferTestEngine(t, "[[mock:gate=defer]][[mock:waitFor=#2]]", false)
	run := startDeferRun(t, e, wf, "")
	requireDeferDowngraded(t, s, run.ID, "only available for a top-level LOOP attached to an issue")
}

// (g) The defer line is only offered to issue-bound runs on a gate server that
// accepts it.
func TestGateDeferInstructionRequiresIssueAndRunnerSupport(t *testing.T) {
	t.Parallel()
	e, s, _ := deferTestEngine(t, "", false)
	for _, runner := range []domain.Runner{
		{ID: "runner-old", Name: "old", RunnerVersion: "0.13.6"},
		{ID: "runner-new", Name: "new", RunnerVersion: domain.RunnerVersionGateDefer},
	} {
		if err := s.PutRunner(runner); err != nil {
			t.Fatal(err)
		}
	}
	onRunner := func(id, issue string) domain.Run {
		return domain.Run{ExecutionContext: domain.TelemetryContext{IssueID: issue, ExecutionMode: domain.ExecutionModeRunner, ExecutionRunnerID: id}}
	}
	cases := []struct {
		name string
		run  domain.Run
		want bool
	}{
		{"old runner", onRunner("runner-old", "issue-a"), false},
		{"new runner", onRunner("runner-new", "issue-a"), true},
		{"new runner without issue", onRunner("runner-new", ""), false},
		{"cloud with issue", domain.Run{ExecutionContext: domain.TelemetryContext{IssueID: "issue-a", ExecutionMode: domain.ExecutionModeCloud}}, true},
		{"child LOOP", domain.Run{ExecutionContext: domain.TelemetryContext{IssueID: "issue-a", ParentRunID: "parent", ExecutionMode: domain.ExecutionModeCloud}}, false},
	}
	for _, tc := range cases {
		if got := e.gateDeferOffered(tc.run); got != tc.want {
			t.Fatalf("%s: offered=%v want %v", tc.name, got, tc.want)
		}
	}
	for _, lang := range []locale.Language{locale.English, locale.Chinese} {
		for _, retry := range []bool{false, true} {
			without := appendSubmitGateInstruction(lang, "task", "", retry, false)
			with := appendSubmitGateInstruction(lang, "task", "", retry, true)
			if strings.Contains(without, "defer") || strings.Contains(without, "waitFor") {
				t.Fatalf("lang=%s retry=%v offered defer without support:\n%s", lang, retry, without)
			}
			if !strings.Contains(with, "defer") || !strings.Contains(with, "waitFor") {
				t.Fatalf("lang=%s retry=%v misses defer:\n%s", lang, retry, with)
			}
		}
	}
	for _, tc := range []struct {
		lang       locale.Language
		allowDefer bool
		want       string
	}{
		{locale.English, false, "pass, rework, fail, or human"},
		{locale.English, true, "pass, rework, fail, human, or defer"},
		{locale.Chinese, false, "pass、rework、fail 或 human 之一"},
		{locale.Chinese, true, "pass、rework、fail、human 或 defer 之一"},
	} {
		if retry := appendSubmitGateInstruction(tc.lang, "task", "", true, tc.allowDefer); !strings.Contains(retry, tc.want) {
			t.Fatalf("lang=%s allowDefer=%v retry decisions miss %q:\n%s", tc.lang, tc.allowDefer, tc.want, retry)
		}
	}
	if with := appendSubmitGateInstruction(locale.English, "task", "", false, true); !strings.Contains(with, "- "+gateDeferInstructionEN) {
		t.Fatalf("English instruction misses the exact defer line:\n%s", with)
	}
}

// (h) The other decisions keep their behavior on an issue-bound run.
func TestGateDecisionsUnchangedOnIssueRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ decision, status, node string }{
		{"pass", "succeeded", "succeeded"},
		{"fail", "failed", "failed"},
		{"rework", "failed", "failed"},
		{"human", "waiting", "waiting_approval"},
	} {
		t.Run(tc.decision, func(t *testing.T) {
			t.Parallel()
			e, s, wf := deferTestEngine(t, "[[mock:gate="+tc.decision+"]]", false)
			run := startDeferRun(t, e, wf, "issue-a")
			waitFor(t, s, run.ID, tc.status)
			got, _ := s.Run(run.ID)
			if node := got.Nodes["implement"]; node.Status != tc.node || node.GateResult == nil || node.GateResult.Decision != tc.decision {
				t.Fatalf("implement = %+v", node)
			}
			if got.Deferral != nil {
				t.Fatalf("%s recorded a deferral", tc.decision)
			}
			if issue, _ := s.Issue("issue-a"); len(issue.DependsOn) != 0 {
				t.Fatalf("%s changed dependsOn", tc.decision)
			}
		})
	}
}

func TestPlanGateDeferResolvesNumbersAndIDs(t *testing.T) {
	t.Parallel()
	project := []domain.Issue{
		{ID: "issue-a", ProjectID: "p", Number: 1, DependsOn: []string{"issue-b"}},
		{ID: "issue-b", ProjectID: "p", Number: 2, Status: "todo"},
		{ID: "issue-c", ProjectID: "p", Number: 3, Status: "todo"},
	}
	dependsOn, unmet, err := planGateDefer(project[0], project, []string{"3", "#2", "issue-c"}, locale.English)
	if err != nil || strings.Join(dependsOn, ",") != "issue-b,issue-c" || len(unmet) != 2 {
		t.Fatalf("dependsOn=%v unmet=%d err=%v", dependsOn, len(unmet), err)
	}
	for _, ref := range []string{"#9", "#x", "07", "issue-z"} {
		if _, _, err := planGateDefer(project[0], project, []string{ref}, locale.English); err == nil {
			t.Fatalf("%q resolved", ref)
		}
	}
	if _, _, err := planGateDefer(project[0], project, []string{"#1"}, locale.English); err == nil || !strings.Contains(err.Error(), "itself") {
		t.Fatalf("self dependency: %v", err)
	}
}

func TestDeferWorkBranchesKeepsOnlyRemoteBranches(t *testing.T) {
	t.Parallel()
	repos := []domain.RepositoryContext{
		{RepositoryID: "pushed", WorkBranch: "feature/a"},
		{RepositoryID: "local", WorkBranch: "feature/b"},
		{RepositoryID: "broken", WorkBranch: "feature/c"},
		{RepositoryID: "readonly", WorkBranch: "feature/d", ReadOnly: true},
	}
	got := deferWorkBranches(repos, func(rc domain.RepositoryContext) (bool, error) {
		switch rc.RepositoryID {
		case "pushed":
			return true, nil
		case "broken":
			return false, errTestProbe
		}
		return false, nil
	})
	if len(got) != 1 || got["pushed"] != "feature/a" {
		t.Fatalf("work branches = %v", got)
	}
}

var errTestProbe = &probeError{}

type probeError struct{}

func (*probeError) Error() string { return "probe failed" }

// A run write that fails after the dependency was recorded takes back exactly
// what the defer added, so the issue never keeps a dependency whose run did
// not end.
func TestRevertGateDeferRemovesOnlyTheDeferPatch(t *testing.T) {
	t.Parallel()
	e, s, _ := deferTestEngine(t, "", false)
	if _, err := s.PatchIssue("issue-a", func(issue *domain.Issue) error {
		issue.DependsOn = []string{"issue-d"}
		issue.AppendOperation(domain.IssueOperation{Actor: "alice", Action: "edit", Detail: "before"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	result := &domain.GateResult{Decision: "defer", Reason: "needs #2", WaitFor: []string{"#2", "issue-d"}}
	patch, waited, err := e.recordGateDefer("issue-a", result, time.Now().UTC(), locale.English)
	if err != nil {
		t.Fatal(err)
	}
	if len(waited) != 1 || waited[0].ID != "issue-b" || strings.Join(patch.added, ",") != "issue-b" {
		t.Fatalf("waited=%v patch=%+v", waited, patch)
	}
	recorded, _ := s.Issue("issue-a")
	if strings.Join(recorded.DependsOn, ",") != "issue-d,issue-b" || recorded.Operations[len(recorded.Operations)-1].Action != "defer" {
		t.Fatalf("recorded = %v %+v", recorded.DependsOn, recorded.Operations)
	}
	// A person edits the issue between the defer and the failed run write.
	if _, err := s.PatchIssue("issue-a", func(issue *domain.Issue) error {
		issue.DependsOn = append(issue.DependsOn, "issue-c")
		issue.AppendOperation(domain.IssueOperation{Actor: "bob", Action: "edit", Detail: "after"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.revertGateDefer("issue-a", patch); err != nil {
		t.Fatal(err)
	}
	reverted, _ := s.Issue("issue-a")
	if strings.Join(reverted.DependsOn, ",") != "issue-d,issue-c" {
		t.Fatalf("dependsOn after revert = %v", reverted.DependsOn)
	}
	var actions []string
	for _, op := range reverted.Operations {
		actions = append(actions, op.Actor+":"+op.Action)
	}
	if got := strings.Join(actions, ","); got != "alice:edit,bob:edit" {
		t.Fatalf("operations after revert = %s", got)
	}
}

func TestRevertGateDeferPatchKeepsHistoryNonEmpty(t *testing.T) {
	t.Parallel()
	op := domain.IssueOperation{At: time.Now().UTC(), Actor: "LoopForge", Action: "defer", Detail: "Deferred, waiting for #2: x"}
	issue := domain.Issue{DependsOn: []string{"issue-b"}, Operations: []domain.IssueOperation{op}}
	revertGateDeferPatch(&issue, gateDeferPatch{added: []string{"issue-b"}, operation: op})
	if len(issue.DependsOn) != 0 || len(issue.Operations) != 1 || issue.Operations[0].Action != "defer_reverted" {
		t.Fatalf("issue = %+v", issue)
	}
}
