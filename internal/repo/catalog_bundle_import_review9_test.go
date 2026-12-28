package repo

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"agentflow/internal/domain"

	mysqldriver "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
)

// A rule overwrite keeps the target rule's own LOOP bindings: the export only
// carries bindings to LOOPs in the bundle. A kept binding to a LOOP deleted
// since is not re-checked, so it does not fail the import.
func TestImportBundleRuleOverwriteKeepsTargetBindings(t *testing.T) {
	s := importTestStore(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.PutWorkflow(domain.WorkflowDefinition{ID: "wf-target", Name: "Target LOOP", ProjectID: "pB", SandboxProfileID: TestNativeSandboxID,
		Nodes: []domain.WorkflowNode{{ID: "ok", Name: "OK", Type: "approval", TaskPrompt: "Check", MaxAttempts: 1}}}))
	must(s.PutRule(domain.RuleDefinition{ID: "r1", Name: "Rule v1", ProjectID: "pB", Global: true, Content: "old", WorkflowIDs: []string{"wf-target", "wf-gone"}}))
	b := importTestBundle(t, func(src *domain.BundleSources) {
		src.Rules[0].Global = true
		src.Rules[0].WorkflowIDs = []string{"wf"}
	})
	decisions := map[string]domain.BundleImportDecision{"rule/r1": {Action: domain.BundleActionOverwrite}}
	plan := planImport(t, s, b, decisions, nil)
	if !plan.OK {
		t.Fatalf("plan = %+v", plan.Items)
	}
	if _, err := s.ImportBundle(plan.Writes); err != nil {
		t.Fatal(err)
	}
	rule, _ := s.Rule("r1")
	if want := []string{"wf", "wf-target", "wf-gone"}; !slices.Equal(rule.WorkflowIDs, want) {
		t.Fatalf("rule bindings = %v, want %v", rule.WorkflowIDs, want)
	}
}

// A non-global bundle rule cannot bind LOOPs: the overwrite is reported in
// the rule's preview reasons instead of silently unbinding the target's LOOPs.
func TestImportBundleRuleOverwriteReportsDroppedBindings(t *testing.T) {
	s := importTestStore(t)
	if err := s.PutRule(domain.RuleDefinition{ID: "r1", Name: "Rule v1", ProjectID: "pB", Global: true, Content: "old", WorkflowIDs: []string{"wf-target"}}); err != nil {
		t.Fatal(err)
	}
	decisions := map[string]domain.BundleImportDecision{"rule/r1": {Action: domain.BundleActionOverwrite}}
	plan := planImport(t, s, importTestBundle(t, nil), decisions, nil)
	for _, item := range plan.Items {
		if item.Type == domain.BundleAssetRule && item.ID == "r1" {
			if item.Status != domain.BundleImportOverwrite || !strings.Contains(strings.Join(item.Reasons, " "), "wf-target") {
				t.Fatalf("rule item = %+v", item)
			}
			return
		}
	}
	t.Fatalf("no rule item: %+v", plan.Items)
}

// A LOOP or role overwrite lists the target's own settings it removes
// (they are never exported) in the preview requirements.
func TestImportBundleOverwriteReportsRemovedTargetSettings(t *testing.T) {
	s := importTestStore(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.PutAgent(domain.AgentDefinition{ID: "a1", Name: "Dev v1", ProjectID: "pB", Prompt: "old", ExecutionRunnerID: "runner-b"}))
	must(s.PutWorkflow(domain.WorkflowDefinition{ID: "wf", Name: "Main v1", ProjectID: "pB", SandboxProfileID: TestNativeSandboxID,
		Nodes: []domain.WorkflowNode{{ID: "dev", Name: "Dev", Type: "agent", AgentID: "a1", MaxAttempts: 1}}}))
	wf, _ := s.Workflow("wf")
	wf.Notifications = []domain.NotificationBinding{{BotID: "bot-b", Events: []string{"failed"}}}
	wf.ProjectCredentialIDs = []string{"cred-b"}
	wf.Nodes[0].Approvers = &domain.NodeApprovers{UserIDs: []int64{7}}
	payload, _ := json.Marshal(wf)
	must(s.DB.Table("workflows").Where("id = ?", "wf").Update("payload", payload).Error)

	decisions := map[string]domain.BundleImportDecision{
		"workflow/wf": {Action: domain.BundleActionOverwrite},
		"agent/a1":    {Action: domain.BundleActionOverwrite},
	}
	plan := planImport(t, s, importTestBundle(t, nil), decisions, nil)
	want := map[string]bool{
		"workflow/" + domain.BundleRequirementNotifications:     false,
		"workflow/" + domain.BundleRequirementProjectCredential: false,
		"workflow/" + domain.BundleRequirementApprovers:         false,
		"agent/" + domain.BundleRequirementExecutor:             false,
	}
	for _, req := range plan.Requirements {
		key := req.AssetType + "/" + req.Kind
		if _, ok := want[key]; ok && strings.Contains(req.Detail, "overwrite removes the target's") {
			want[key] = true
		}
	}
	for key, ok := range want {
		if !ok {
			t.Errorf("missing requirement %s; requirements = %+v", key, plan.Requirements)
		}
	}
}

// A transaction MySQL rolled back as a deadlock victim is rerun, and the
// rerun writes every asset once.
func TestImportBundleRetriesDeadlockVictim(t *testing.T) {
	s := importTestStore(t)
	b := importTestBundle(t, nil)
	plan := planImport(t, s, b, nil, map[string]string{b.Manifest.Secrets[0].Ref: "Bearer fresh"})
	if !plan.OK {
		t.Fatalf("plan = %+v", plan.Items)
	}
	before := importTableCounts(t, s)
	failures := 0
	const name = "test:bundle_import_deadlock"
	if err := s.DB.Callback().Create().Before("gorm:create").Register(name, func(db *gorm.DB) {
		if db.Statement.Table == "rules" && failures < 2 {
			failures++
			_ = db.AddError(&mysqldriver.MySQLError{Number: 1213, Message: "Deadlock found when trying to get lock"})
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.DB.Callback().Create().Remove(name) })
	result, err := s.ImportBundle(plan.Writes)
	if err != nil || failures != 2 {
		t.Fatalf("import after deadlocks: err=%v failures=%d", err, failures)
	}
	if len(result.Created) != 6 {
		t.Fatalf("result = %+v", result)
	}
	after := importTableCounts(t, s)
	for table, n := range map[string]int64{"rules": 1, "agents": 1, "skills": 1, "skill_files": 1, "mcp_servers": 1, "workflows": 2} {
		if after[table]-before[table] != n {
			t.Errorf("%s rows %d -> %d, want +%d", table, before[table], after[table], n)
		}
	}
}
