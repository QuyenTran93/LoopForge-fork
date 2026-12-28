package domain

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// Review 28a25e8d F1: target IDs compare case-insensitively, like the
// MySQL ID columns: two bundle assets that differ only by case are one row.
func TestPlanBundleImportFoldsCaseOfTargetIDs(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.Rules = append(slices.Clone(b.Assets.Rules), RuleDefinition{ID: "r2", Name: "Other", Content: "x"})
	decisions := map[string]BundleImportDecision{"rule/r2": {Action: BundleActionRename, NewID: "R1"}}
	plan := PlanBundleImport(b, planTestState(), decisions, nil)
	for _, id := range []string{"r1", "r2"} {
		if item := planItem(t, plan, BundleAssetRule, id); item.Status != BundleImportInvalid {
			t.Fatalf("rule %s = %+v", id, item)
		}
	}
	if plan.OK {
		t.Fatal("r1 and R1 are one row: the plan must not be OK")
	}
}

// Review 28a25e8d F1: an overwrite or skip of a stored asset whose ID is
// spelled differently keeps the stored ID, and references point at it.
func TestPlanBundleImportUsesStoredIDSpelling(t *testing.T) {
	b := planTestBundle(t)
	ref := BundleItemRef{BundleAssetRule, "r1"}
	state := planTestState()
	state.Existing[ref] = BundleTargetAsset{ID: "R1", ProjectID: "pB", Writable: true,
		Definition: RuleDefinition{ID: "R1", Name: "Old", ProjectID: "pB"}}
	state.Available[ref] = true

	plan := PlanBundleImport(b, state, map[string]BundleImportDecision{"rule/r1": {Action: BundleActionOverwrite}}, nil)
	if item := planItem(t, plan, BundleAssetRule, "r1"); item.Status != BundleImportOverwrite || item.TargetID != "R1" {
		t.Fatalf("overwrite item = %+v", item)
	}
	if len(plan.Writes.Rules) != 1 || plan.Writes.Rules[0].Def.ID != "R1" {
		t.Fatalf("overwrite must keep the stored ID: %+v", plan.Writes.Rules)
	}
	if got := plan.Writes.Agents[0].Def.Rules; !slices.Equal(got, []string{"R1"}) {
		t.Fatalf("role rules after overwrite = %v", got)
	}

	plan = PlanBundleImport(b, state, map[string]BundleImportDecision{"rule/r1": {Action: BundleActionSkip}}, nil)
	if !plan.OK || len(plan.Writes.Rules) != 0 {
		t.Fatalf("skip: ok=%v %+v", plan.OK, plan.Items)
	}
	if got := plan.Writes.Agents[0].Def.Rules; !slices.Equal(got, []string{"R1"}) {
		t.Fatalf("role rules after skip = %v", got)
	}
}

// Review 28a25e8d F2: rules and skills need a name, as on a save.
func TestPlanBundleImportRejectsEmptyRuleAndSkillNames(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.Rules = slices.Clone(b.Assets.Rules)
	b.Assets.Rules[0].Name = ""
	b.Assets.Skills = slices.Clone(b.Assets.Skills)
	b.Assets.Skills[0].Name = "  "
	plan := PlanBundleImport(b, planTestState(), nil, nil)
	for _, ref := range []BundleItemRef{{BundleAssetRule, "r1"}, {BundleAssetSkill, "s1"}} {
		item := planItem(t, plan, ref.Type, ref.ID)
		if item.Status != BundleImportInvalid || !strings.Contains(strings.Join(item.Reasons, " "), "name is required") {
			t.Fatalf("%s = %+v", ref, item)
		}
	}
	if plan.OK {
		t.Fatal("plan with unnamed rule and skill is OK")
	}
}

// Review 28a25e8d F5: a rule or skill ID ending in .md cannot be referenced
// by a role (a role save strips the suffix), so it is not a valid target ID.
func TestPlanBundleImportRejectsMDSuffixIDs(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.Rules = append(slices.Clone(b.Assets.Rules), RuleDefinition{ID: "style.md", Name: "Style", Content: "x"})
	plan := PlanBundleImport(b, planTestState(), nil, nil)
	if item := planItem(t, plan, BundleAssetRule, "style.md"); item.Status != BundleImportInvalid {
		t.Fatalf("created style.md = %+v", item)
	}

	b = planTestBundle(t)
	for _, ref := range []BundleItemRef{{BundleAssetRule, "r1"}, {BundleAssetSkill, "s1"}} {
		plan = PlanBundleImport(b, planTestState(), map[string]BundleImportDecision{
			BundleDecisionKey(ref): {Action: BundleActionRename, NewID: "style.md"}}, nil)
		if item := planItem(t, plan, ref.Type, ref.ID); item.Status != BundleImportInvalid {
			t.Fatalf("%s renamed to style.md = %+v", ref, item)
		}
	}
	// Other asset types keep any ID a save accepts.
	plan = PlanBundleImport(b, planTestState(), map[string]BundleImportDecision{
		"agent/a1": {Action: BundleActionRename, NewID: "dev.md"}}, nil)
	if item := planItem(t, plan, BundleAssetAgent, "a1"); item.Status != BundleImportRename {
		t.Fatalf("agent renamed to dev.md = %+v", item)
	}
}

// Review 28a25e8d F6: names and file paths fit their columns (255 and 512
// characters), not only the byte bounds.
func TestBundleFieldSizeErrorUsesColumnSizes(t *testing.T) {
	cases := map[string]func(b *Bundle){
		"rule name": func(b *Bundle) { b.Assets.Rules[0].Name = strings.Repeat("n", BundleImportMaxStoredNameRunes+1) },
		"multi-byte name": func(b *Bundle) {
			b.Assets.Agents[0].Name = strings.Repeat("名", BundleImportMaxStoredNameRunes+1)
		},
		"inline file": func(b *Bundle) {
			b.Assets.Skills[0].Files = map[string]string{strings.Repeat("p", BundleImportMaxStoredPathRunes+1): "x"}
		},
		"manifest file": func(b *Bundle) {
			b.Manifest.Files[0].Path = strings.Repeat("p", BundleImportMaxStoredPathRunes+1)
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			b := cloneTestBundle(t, planTestBundle(t))
			mutate(&b)
			if msg := BundleFieldSizeError(b); msg == "" || !strings.Contains(msg, "characters") {
				t.Fatalf("BundleFieldSizeError = %q", msg)
			}
		})
	}
	b := cloneTestBundle(t, planTestBundle(t))
	b.Assets.Rules[0].Name = strings.Repeat("n", BundleImportMaxStoredNameRunes)
	b.Manifest.Files[0].Path = strings.Repeat("p", BundleImportMaxStoredPathRunes)
	if msg := BundleFieldSizeError(b); msg != "" {
		t.Fatalf("at the column size: %s", msg)
	}
}

// Review 28a25e8d F3: the secret scan stops at the warning cap, also inside
// one long text, and ends when the request ends.
func TestBundleImportWarningsStopAtCapAndContext(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.Agents = slices.Clone(b.Assets.Agents)
	line := "use token ghp_" + strings.Repeat("a", 30)
	b.Assets.Agents[0].Prompt = strings.Repeat(line+"\n", 10*BundleImportMaxWarnings)
	findings, err := scanBundleSecrets(context.Background(), b, nil, BundleImportMaxWarnings+1)
	if err != nil || len(findings) != BundleImportMaxWarnings+1 {
		t.Fatalf("capped scan: %d findings, %v", len(findings), err)
	}
	warnings, err := BundleImportWarnings(context.Background(), b)
	if err != nil || len(warnings) != BundleImportMaxWarnings+1 || !strings.Contains(warnings[BundleImportMaxWarnings], "not listed") {
		t.Fatalf("warnings: %d, %v", len(warnings), err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := BundleImportWarnings(ctx, b); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled scan err = %v", err)
	}
	// The plan carries the warnings it was given.
	plan := PlanBundleImportWithWarnings(b, planTestState(), nil, nil, []string{"given"})
	if !slices.Equal(plan.Warnings, []string{"given"}) {
		t.Fatalf("plan warnings = %v", plan.Warnings)
	}
}
