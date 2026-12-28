package domain

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// Review 28a25e8d F14: a line over the long-line threshold gets the same
// findings as the whole-line match of a short line.
func TestScanBundleTextLongLineMatchesWholeLine(t *testing.T) {
	pad := strings.Repeat(" ", bundleScanLongLine)
	ref := BundleItemRef{BundleAssetRule, "r1"}
	cases := []struct {
		name string
		line string
	}{
		// The leftmost match is prose; the literal later on is still found
		// (review 4d816afc F15).
		{"prose first", "token: requiredvalue" + pad + "token: abc12345678"},
		{"prose only", "token: requiredvalue" + pad + "token: alsorequired"},
		// The value's digit lies past the old chunk boundary.
		{"value over boundary", strings.Repeat(" ", bundleScanLongLine-20) + "password=" + strings.Repeat("a", 64<<10) + "1"},
		// No word boundary before AKIA, wherever an old chunk began.
		{"no word boundary", strings.Repeat("x", bundleScanLongLine-(64<<10)) + "AKIAABCDEFGHIJKLMNOP" + pad},
		{"secret far in", pad + pad + "Bearer abcdefghijklmnopqrstuvwxyz0123"},
	}
	for _, c := range cases {
		want := ""
		for _, p := range bundleSecretPatterns {
			if bundleScanMatchAny(p, p.re.FindAllStringSubmatch(c.line, -1)) {
				want = p.kind
				break
			}
		}
		got := scanBundleTextLimit(context.Background(), ref, "content", c.line, 0)
		gotKind := ""
		if len(got) > 0 {
			gotKind = got[0].Kind
		}
		if gotKind != want || len(got) > 1 {
			t.Fatalf("%s: findings = %+v, want kind %q", c.name, got, want)
		}
	}
}

// Review 28a25e8d F15: cancellation is checked by bytes scanned, so many
// medium lines stop soon after a cancel, not only every few thousand lines.
func TestScanBundleTextCancelChecksByBytes(t *testing.T) {
	line := "token: abc12345678 " + strings.Repeat("a", 16<<10)
	text := strings.Repeat(line+"\n", 200)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got := scanBundleTextLimit(ctx, BundleItemRef{BundleAssetRule, "r1"}, "content", text, 0)
	if len(got) > 2 {
		t.Fatalf("cancelled scan kept going: %d findings", len(got))
	}
	if got := scanBundleTextLimit(context.Background(), BundleItemRef{BundleAssetRule, "r1"}, "content", text, 0); len(got) != 200 {
		t.Fatalf("full scan findings = %d", len(got))
	}
}

// Review 28a25e8d F16: a skip of a template ID whose stored asset the target
// project cannot see points references at the template's spelling.
func TestPlanBundleImportSkipHiddenStoredUsesTemplateIDSpelling(t *testing.T) {
	b := planTestBundle(t)
	ref := BundleItemRef{BundleAssetRule, "r1"}
	state := planTestState()
	state.Reserved[ref] = true
	state.TemplateIDs = map[BundleItemRef]string{ref: "R1"}
	state.Existing[ref] = BundleTargetAsset{ID: "r1", ProjectID: "pOther", Definition: RuleDefinition{ID: "r1", ProjectID: "pOther"}}
	plan := PlanBundleImport(b, state, map[string]BundleImportDecision{"rule/r1": {Action: BundleActionSkip}}, nil)
	if !plan.OK {
		t.Fatalf("plan = %+v", plan.Items)
	}
	if item := planItem(t, plan, BundleAssetRule, "r1"); item.TargetID != "R1" {
		t.Fatalf("skip target = %q", item.TargetID)
	}
	if got := plan.Writes.Agents[0].Def.Rules; !slices.Equal(got, []string{"R1"}) {
		t.Fatalf("role rules = %v", got)
	}

	// A visible stored asset still wins, with its stored spelling.
	state.Existing[ref] = BundleTargetAsset{ID: "r1", ProjectID: "pB", Definition: RuleDefinition{ID: "r1", ProjectID: "pB"}}
	state.Available[ref] = true
	plan = PlanBundleImport(b, state, map[string]BundleImportDecision{"rule/r1": {Action: BundleActionSkip}}, nil)
	if item := planItem(t, plan, BundleAssetRule, "r1"); item.TargetID != "r1" {
		t.Fatalf("visible skip target = %q", item.TargetID)
	}
}

// Review 28a25e8d F16: a reference to a template outside the bundle uses the
// template's spelling when a stored asset with that ID is not visible.
func TestPlanBundleImportExternalTemplateRefHiddenStored(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.Agents = slices.Clone(b.Assets.Agents)
	b.Assets.Agents[0].Skills = []string{"s1", "tpl-skill"}
	ext := BundleItemRef{BundleAssetSkill, "tpl-skill"}
	state := planTestState()
	state.Reserved[ext] = true
	state.TemplateIDs = map[BundleItemRef]string{ext: "TPL-Skill"}
	state.Existing[ext] = BundleTargetAsset{ID: "tpl-skill", ProjectID: "pOther", Definition: SkillDefinition{ID: "tpl-skill", ProjectID: "pOther"}}
	plan := PlanBundleImport(b, state, nil, nil)
	if !plan.OK {
		t.Fatalf("plan = %+v", plan.Items)
	}
	if got := plan.Writes.Agents[0].Def.Skills; !slices.Equal(got, []string{"s1", "TPL-Skill"}) {
		t.Fatalf("role skills = %v", got)
	}
}
