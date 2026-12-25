package domain

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

// Review 28a25e8d F9: a skip of a rule that matches a generic template only
// by case points references at the template's own spelling, which run-time
// template lookups match exactly.
func TestPlanBundleImportSkipUsesTemplateIDSpelling(t *testing.T) {
	b := planTestBundle(t)
	ref := BundleItemRef{BundleAssetRule, "r1"}
	state := planTestState()
	state.Reserved[ref] = true
	state.TemplateIDs = map[BundleItemRef]string{ref: "R1"}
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
}

// Review 28a25e8d F9: a reference to a template outside the bundle is also
// rewritten to the template's spelling.
func TestPlanBundleImportExternalTemplateRefUsesTemplateIDSpelling(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.Agents = slices.Clone(b.Assets.Agents)
	b.Assets.Agents[0].Skills = []string{"s1", "tpl-skill"}
	ext := BundleItemRef{BundleAssetSkill, "tpl-skill"}
	state := planTestState()
	state.Reserved[ext] = true
	state.TemplateIDs = map[BundleItemRef]string{ext: "TPL-Skill"}
	plan := PlanBundleImport(b, state, nil, nil)
	if !plan.OK {
		t.Fatalf("plan = %+v", plan.Items)
	}
	if got := plan.Writes.Agents[0].Def.Skills; !slices.Equal(got, []string{"s1", "TPL-Skill"}) {
		t.Fatalf("role skills = %v", got)
	}
}

// Review 28a25e8d F10: with R1 overwritten and r1 skipped (both map to the
// stored r1), the overwrite writes R1's content, not r1's.
func TestPlanBundleImportWritesChosenCaseVariant(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.Rules = append(slices.Clone(b.Assets.Rules), RuleDefinition{ID: "R1", Name: "Upper", Content: "upper content"})
	state := planTestState()
	for _, id := range []string{"r1", "R1"} {
		ref := BundleItemRef{BundleAssetRule, id}
		state.Existing[ref] = BundleTargetAsset{ID: "r1", ProjectID: "pB", Writable: true,
			Definition: RuleDefinition{ID: "r1", Name: "Old", ProjectID: "pB"}}
		state.Available[ref] = true
	}
	decisions := map[string]BundleImportDecision{
		"rule/R1": {Action: BundleActionOverwrite},
		"rule/r1": {Action: BundleActionSkip},
	}
	plan := PlanBundleImport(b, state, decisions, nil)
	if !plan.OK {
		t.Fatalf("plan = %+v", plan.Items)
	}
	if len(plan.Writes.Rules) != 1 {
		t.Fatalf("rules = %+v", plan.Writes.Rules)
	}
	if got := plan.Writes.Rules[0].Def; got.ID != "r1" || got.Content != "upper content" || got.Name != "Upper" {
		t.Fatalf("written rule = %+v", got)
	}
}

// Review 28a25e8d F11: a reference that differs only by case from a bundled
// asset resolves to it, as the source catalog resolved it.
func TestPlanBundleImportMatchesReferencesIgnoringCase(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.Agents = slices.Clone(b.Assets.Agents)
	b.Assets.Agents[0].Rules = []string{"R1"}
	b.Assets.Agents[0].MCPServers = []string{"GH"}
	b.Assets.Workflows = slices.Clone(b.Assets.Workflows)
	b.Assets.Workflows[0].Nodes = slices.Clone(b.Assets.Workflows[0].Nodes)
	b.Assets.Workflows[0].Nodes[0].AgentID = "A1"
	b.Assets.Workflows[0].Nodes[1].SOPWorkflowID = "WF-Child"

	for _, ref := range BundleImportCandidates(b, nil) {
		if ref.ID == "R1" || ref.ID == "A1" || ref.ID == "WF-Child" || ref.ID == "GH" {
			t.Fatalf("candidate %s should resolve to the bundled asset", ref)
		}
	}
	plan := PlanBundleImport(b, planTestState(), nil, nil)
	if !plan.OK {
		t.Fatalf("plan = %+v", plan.Items)
	}
	if got := plan.Writes.Agents[0].Def.Rules; !slices.Equal(got, []string{"r1"}) {
		t.Fatalf("role rules = %v", got)
	}
	if got := plan.Writes.Agents[0].Def.MCPServers; !slices.Equal(got, []string{"gh"}) {
		t.Fatalf("role MCP servers = %v", got)
	}
	for _, wf := range plan.Writes.Workflows {
		if wf.Def.ID != "wf" {
			continue
		}
		if wf.Def.Nodes[0].AgentID != "a1" || wf.Def.Nodes[1].SOPWorkflowID != "wf-child" {
			t.Fatalf("LOOP nodes = %+v", wf.Def.Nodes)
		}
	}

	// Renaming r1 now also renames the case-variant reference.
	plan = PlanBundleImport(b, planTestState(), map[string]BundleImportDecision{"rule/r1": {Action: BundleActionRename, NewID: "r1-copy"}}, nil)
	if got := plan.Writes.Agents[0].Def.Rules; !slices.Equal(got, []string{"r1-copy"}) {
		t.Fatalf("role rules after rename = %v", got)
	}
}

// Review 28a25e8d F12: a cancel stops the scan of one long line promptly.
func TestScanBundleTextStopsOnCancelWithinLongLine(t *testing.T) {
	line := strings.Repeat("a", 24<<20)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	scanBundleTextLimit(ctx, BundleItemRef{BundleAssetRule, "r1"}, "content", line, 0)
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("cancelled scan took %s", d)
	}
}

// Review 28a25e8d F12: chunked scanning still finds secrets anywhere in a
// long line, including one that straddles a chunk boundary.
func TestScanBundleTextFindsSecretsInLongLine(t *testing.T) {
	token := "ghp_" + strings.Repeat("A", 36)
	for _, at := range []int{0, bundleScanChunkBytes - 10, 3*bundleScanChunkBytes + 7} {
		line := strings.Repeat(" ", at) + token + strings.Repeat(" ", 2*bundleScanChunkBytes)
		got := scanBundleTextLimit(context.Background(), BundleItemRef{BundleAssetRule, "r1"}, "content", line, 0)
		if len(got) != 1 || got[0].Kind != "github-token" {
			t.Fatalf("token at %d: findings = %+v", at, got)
		}
	}
}
