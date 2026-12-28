package httpapi

import (
	"net/http"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

// Review 28a25e8d F4: an import that overwrites a role prompt or a rule
// content records the asset history, as a role or rule save does.
func TestBundleImportOverwriteRecordsAssetEdits(t *testing.T) {
	env := newBundleTestEnv(t)
	b := env.exportBundle(`{"items":[{"type":"workflow","id":"wf-child"}]}`)
	if len(b.Assets.Agents) == 0 || len(b.Assets.Rules) == 0 {
		t.Fatalf("fixture: %d roles, %d rules", len(b.Assets.Agents), len(b.Assets.Rules))
	}
	agentID, ruleID := b.Assets.Agents[0].ID, b.Assets.Rules[0].ID
	oldAgent, _ := env.s.Agent(agentID)
	oldRule, _ := env.s.Rule(ruleID)
	b.Assets.Agents[0].Prompt = "Imported prompt."
	b.Assets.Rules[0].Content = "Imported rule."
	b = resealBundle(t, b)
	decisions := map[string]domain.BundleImportDecision{}
	for _, item := range b.Manifest.Assets {
		decisions[item.Type+"/"+item.ID] = domain.BundleImportDecision{Action: domain.BundleActionOverwrite}
	}
	target := domain.BundleImportTarget{ProjectID: "proj-confidential", SandboxProfileID: repo.TestNativeSandboxID}
	if w := env.post("owner", "/api/bundles/import", importBody(t, b, target, decisions, nil)); w.Code != http.StatusOK {
		t.Fatalf("commit: %d %s", w.Code, w.Body.String())
	}
	check := func(kind, id, before, after string) {
		t.Helper()
		vers := env.s.AssetVersions(kind, id)
		if len(vers) < 2 || vers[0].Content != after || vers[len(vers)-1].Content != before {
			t.Fatalf("%s %s versions = %+v", kind, id, vers)
		}
	}
	check(domain.EvoAssetAgent, agentID, oldAgent.Prompt, "Imported prompt.")
	check(domain.EvoAssetRule, ruleID, oldRule.Content, "Imported rule.")
}

// Review 28a25e8d F2: a rule or skill without a name is not written, even
// as an overwrite.
func TestBundleImportRejectsEmptyRuleName(t *testing.T) {
	env := newBundleTestEnv(t)
	b := env.exportBundle(`{"items":[{"type":"rule","id":"rule-style"}]}`)
	b.Assets.Rules[0].Name = ""
	b = resealBundle(t, b)
	decisions := map[string]domain.BundleImportDecision{"rule/rule-style": {Action: domain.BundleActionOverwrite}}
	before := catalogRowCounts(t, env.s)
	w := env.post("owner", "/api/bundles/import", importBody(t, b, domain.BundleImportTarget{ProjectID: "proj-confidential"}, decisions, nil))
	if w.Code != http.StatusConflict {
		t.Fatalf("commit: %d %s", w.Code, w.Body.String())
	}
	if item := bundlePlanItem(t, decodeBlockedPlan(t, w), domain.BundleAssetRule, "rule-style"); item.Status != domain.BundleImportInvalid {
		t.Fatalf("item = %+v", item)
	}
	if after := catalogRowCounts(t, env.s); !mapsEqual(before, after) {
		t.Fatalf("rows changed: %v -> %v", before, after)
	}
	if stored, _ := env.s.Rule("rule-style"); stored.Name == "" {
		t.Fatal("the stored rule lost its name")
	}
}
