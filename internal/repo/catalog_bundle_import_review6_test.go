package repo

import (
	"errors"
	"testing"

	"agentflow/internal/domain"
)

// Review 28a25e8d F2: ImportBundle repeats the planner's name check, so a
// direct caller cannot store a rule or skill without a name.
func TestImportBundleRejectsEmptyRuleAndSkillNames(t *testing.T) {
	for _, kind := range []string{domain.BundleAssetRule, domain.BundleAssetSkill} {
		t.Run(kind, func(t *testing.T) {
			s := importTestStore(t)
			plan := planImport(t, s, importTestBundle(t, nil), nil, nil)
			if !plan.OK {
				t.Fatalf("plan = %+v", plan.Items)
			}
			if kind == domain.BundleAssetRule {
				plan.Writes.Rules[0].Def.Name = " "
			} else {
				plan.Writes.Skills[0].Def.Name = ""
			}
			before := importTableCounts(t, s)
			_, err := s.ImportBundle(plan.Writes)
			var be *domain.BundleError
			if !errors.As(err, &be) || be.Code != domain.BundleErrImportInvalid || be.Items[0].Type != kind {
				t.Fatalf("err = %v", err)
			}
			after := importTableCounts(t, s)
			for table, n := range before {
				if after[table] != n {
					t.Errorf("%s rows %d -> %d", table, n, after[table])
				}
			}
		})
	}
}

// Review 28a25e8d F1: generic template IDs are reserved whatever their case.
func TestBundleTemplateIDsFoldCase(t *testing.T) {
	s := importTestStore(t)
	if err := s.PutGenericTemplate(GenericTemplate{
		Workflow: domain.WorkflowDefinition{ID: "tpl-loop", Name: "T", SandboxProfileID: TestNativeSandboxID},
		Agents:   []domain.AgentDefinition{{ID: "tpl-role", Name: "R"}},
		Rules:    []domain.RuleDefinition{{ID: "tpl-rule", Name: "R"}},
		Skills:   []domain.SkillDefinition{{ID: "tpl-skill", Name: "S"}},
	}); err != nil {
		t.Fatal(err)
	}
	refs := []domain.BundleItemRef{
		{Type: domain.BundleAssetAgent, ID: "TPL-Role"}, {Type: domain.BundleAssetRule, ID: "Tpl-Rule"},
		{Type: domain.BundleAssetSkill, ID: "TPL-SKILL"}, {Type: domain.BundleAssetAgent, ID: "other"},
	}
	got, err := s.bundleTemplateIDs(refs)
	if err != nil {
		t.Fatal(err)
	}
	// Review 28a25e8d F9: each reserved ref maps to the template's own ID.
	for i, want := range []string{"tpl-role", "tpl-rule", "tpl-skill"} {
		if got[refs[i]] != want {
			t.Errorf("%s -> %q, want %q", refs[i], got[refs[i]], want)
		}
	}
	if _, ok := got[refs[3]]; ok {
		t.Error("a non-template ID is reserved")
	}
	state := mustBundleTargetState(t, s, refs, BundleTargetOptions{ProjectID: "p1", MCPScope: domain.BundleMCPScopeProject})
	if !state.Reserved[refs[1]] || state.TemplateIDs[refs[1]] != "tpl-rule" {
		t.Errorf("state reserved=%v templateID=%q", state.Reserved[refs[1]], state.TemplateIDs[refs[1]])
	}
}
