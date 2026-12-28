package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

// An overwrite drops the target LOOP's notifications, so it needs the
// notification rights a LOOP save that removes them needs. In an open
// project anyone may write, but only members manage notifications.
func TestBundleImportLoopOverwriteNeedsNotificationAccess(t *testing.T) {
	env := newBundleTestEnv(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(env.s.PutWorkflow(domain.WorkflowDefinition{ID: "wf-notify", Name: "Notify", ProjectID: "open", Version: 1, SandboxProfileID: repo.GenericDockerSandboxID,
		Nodes: []domain.WorkflowNode{{ID: "ok", Name: "OK", Type: "approval", TaskPrompt: "Check it", MaxAttempts: 1}}}))
	b := env.exportBundle(`{"items":[{"type":"workflow","id":"wf-notify"}]}`)
	target := domain.BundleImportTarget{ProjectID: "open", AutoSelectSandbox: true}
	decisions := map[string]domain.BundleImportDecision{"workflow/wf-notify": {Action: domain.BundleActionOverwrite}}
	status := func(login string) string {
		t.Helper()
		w := env.post(login, "/api/bundles/import/preview", importBody(t, b, target, decisions, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s preview: %d %s", login, w.Code, w.Body.String())
		}
		return bundlePlanItem(t, decodePlan(t, w), domain.BundleAssetWorkflow, "wf-notify").Status
	}
	if got := status("outsider"); got != domain.BundleImportOverwrite {
		t.Fatalf("without notifications an open-project writer may overwrite: %s", got)
	}
	wf, _ := env.s.Workflow("wf-notify")
	wf.Notifications = []domain.NotificationBinding{{BotID: "bot-open", Events: []string{"failed"}}}
	payload, _ := json.Marshal(wf)
	must(env.s.DB.Table("workflows").Where("id = ?", "wf-notify").Update("payload", payload).Error)
	if got := status("outsider"); got != domain.BundleImportForbidden {
		t.Fatalf("outsider overwriting a LOOP with notifications = %s, want forbidden", got)
	}
	if got := status("admin"); got != domain.BundleImportOverwrite {
		t.Fatalf("admin = %s, want overwrite", got)
	}
	w := env.post("outsider", "/api/bundles/import", importBody(t, b, target, decisions, nil))
	if w.Code != http.StatusConflict {
		t.Fatalf("commit by outsider: %d %s", w.Code, w.Body.String())
	}
	if got, _ := env.s.Workflow("wf-notify"); len(got.Notifications) != 1 {
		t.Fatalf("notifications removed by a refused import: %+v", got.Notifications)
	}
}
