package domain

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

// Review eea02b62 F1: the streaming scan counts what BundleLimitError counts,
// matches field names like encoding/json and bounds nesting.
func TestScanBundleShapeCountsWithoutDecoding(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.Skills[0].Files = map[string]string{"a.md": "x", "b.md": "y"}
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	shape, err := ScanBundleShape(raw)
	if err != nil {
		t.Fatal(err)
	}
	if shape.AssetCount() != 6 || shape.NonMCPAssets() != 5 || shape.Files != len(b.Files) || shape.InlineFiles != 2 ||
		shape.ManifestAssets != len(b.Manifest.Assets) || shape.ManifestFiles != len(b.Manifest.Files) || shape.Secrets != len(b.Manifest.Secrets) {
		t.Fatalf("shape = %+v", shape)
	}
	if shape.LimitError() != "" {
		t.Fatalf("limit error = %q", shape.LimitError())
	}
	upper, err := ScanBundleShape([]byte(`{"Assets":{"Workflows":[{},{}],"MCPSERVERS":[{}]}}`))
	if err != nil || upper.AssetCount() != 3 || upper.NonMCPAssets() != 2 {
		t.Fatalf("case-insensitive keys: %+v %v", upper, err)
	}
	many := `{"assets":{"workflows":[` + strings.Repeat("{},", BundleImportMaxAssets) + `{}]}}`
	if shape, err := ScanBundleShape([]byte(many)); err != nil || shape.LimitError() == "" {
		t.Fatalf("too many assets: %+v %v", shape, err)
	}
	deep := strings.Repeat("[", bundleScanMaxDepth+2) + strings.Repeat("]", bundleScanMaxDepth+2)
	if _, err := ScanBundleShape([]byte(`{"assets":` + deep + `}`)); err == nil {
		t.Fatal("deep nesting accepted")
	}
	for _, bad := range []string{`{"assets":`, `{} {}`, `{"assets":[}`} {
		if _, err := ScanBundleShape([]byte(bad)); err == nil {
			t.Fatalf("%s accepted", bad)
		}
	}
}

// Review eea02b62 F2: the secret destination follows the transport.
func TestPlanBundleImportStdioSecretDestination(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.MCPServers[0].Transport = "stdio"
	b.Assets.MCPServers[0].Command = "sh"
	b.Assets.MCPServers[0].Args = []string{"-c", "run"}
	b.Assets.MCPServers[0].Headers = nil
	b.Assets.MCPServers[0].Environment = map[string]string{"TOKEN": "${secret:my-token}"}
	b.Manifest.Secrets = nil
	plan := PlanBundleImport(b, planTestState(), nil, nil)
	var details []string
	for _, req := range plan.Requirements {
		if req.Kind == BundleRequirementMCPCredential {
			details = append(details, req.Detail)
		}
	}
	if len(details) != 1 || !strings.Contains(details[0], "my-token") || !strings.Contains(details[0], "the command sh -c run") ||
		strings.Contains(details[0], "gh.example") {
		t.Fatalf("requirements = %v", details)
	}
	if w := plan.Writes.MCPServers; len(w) != 1 || w[0].Def.URL != "" {
		t.Fatalf("stdio server keeps its URL: %+v", w)
	}
	http := planTestBundle(t)
	http.Assets.MCPServers[0].AuthType = "credential"
	plan = PlanBundleImport(http, planTestState(), nil, nil)
	found := false
	for _, req := range plan.Requirements {
		found = found || (req.Kind == BundleRequirementMCPCredential && strings.Contains(req.Detail, "sent to https://gh.example/mcp"))
	}
	if !found {
		t.Fatalf("http destination missing: %+v", plan.Requirements)
	}
}

// Review eea02b62 F4: an overwrite of a market install keeps its marketId
// when the bundle server is the same market item, and is refused otherwise.
func TestPlanBundleImportMarketMCPOverwrite(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.MCPServers[0].MarketID = "github"
	state := planTestState()
	ref := BundleItemRef{BundleAssetMCP, "gh"}
	existing := MCPServerDefinition{ID: "github-project-pB", Key: "gh", MarketID: "github", Scope: "project", ProjectID: "pB", Transport: "http", URL: "https://gh.example/mcp"}
	state.Existing[ref] = BundleTargetAsset{ID: existing.ID, ProjectID: "pB", Writable: true, Definition: existing}
	decisions := map[string]BundleImportDecision{"mcp/gh": {Action: BundleActionOverwrite}}
	plan := PlanBundleImport(b, state, decisions, nil)
	if item := planItem(t, plan, BundleAssetMCP, "gh"); item.Status != BundleImportOverwrite {
		t.Fatalf("same market item: %+v", item)
	}
	if w := plan.Writes.MCPServers; len(w) != 1 || w[0].Def.MarketID != "github" || w[0].Def.ID != existing.ID {
		t.Fatalf("market identity lost: %+v", w)
	}
	b.Assets.MCPServers[0].MarketID = ""
	plan = PlanBundleImport(b, state, decisions, nil)
	if item := planItem(t, plan, BundleAssetMCP, "gh"); plan.OK || item.Status != BundleImportForbidden {
		t.Fatalf("custom server over a market install: %+v", item)
	}
	// A custom existing server is overwritten as a custom one.
	existing.MarketID = ""
	state.Existing[ref] = BundleTargetAsset{ID: existing.ID, ProjectID: "pB", Writable: true, Definition: existing}
	b.Assets.MCPServers[0].MarketID = "github"
	plan = PlanBundleImport(b, state, decisions, nil)
	if w := plan.Writes.MCPServers; !plan.OK || len(w) != 1 || w[0].Def.MarketID != "" {
		t.Fatalf("custom overwrite: ok=%v %+v", plan.OK, w)
	}
}

// Review eea02b62 F5: skip is refused for a template-only role that a written
// LOOP uses.
func TestPlanBundleImportTemplateRoleSkip(t *testing.T) {
	b := planTestBundle(t)
	state := planTestState()
	ref := BundleItemRef{BundleAssetAgent, "a1"}
	state.Reserved[ref] = true
	decisions := map[string]BundleImportDecision{"agent/a1": {Action: BundleActionSkip}}
	plan := PlanBundleImport(b, state, decisions, nil)
	if item := planItem(t, plan, BundleAssetAgent, "a1"); plan.OK || item.Status != BundleImportInvalid || !strings.Contains(strings.Join(item.Reasons, " "), "rename") {
		t.Fatalf("template-only role skip: ok=%v %+v", plan.OK, item)
	}
	// A template role installed in the target can be skipped.
	state.Available[ref] = true
	plan = PlanBundleImport(b, state, decisions, nil)
	if item := planItem(t, plan, BundleAssetAgent, "a1"); item.Status != BundleImportSkip {
		t.Fatalf("installed template role skip: %+v", item)
	}
}

// Review eea02b62 F6: a skill's source is never imported, installed skills
// are read-only, and inline files get the file checks.
func TestPlanBundleImportSkillSourceAndInlineFiles(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.Skills[0].Source = &SkillSource{Provider: SkillSourceSkillHub}
	plan := PlanBundleImport(b, planTestState(), nil, nil)
	if w := plan.Writes.Skills; !plan.OK || len(w) != 1 || w[0].Def.Source != nil {
		t.Fatalf("source kept: ok=%v %+v", plan.OK, w)
	}
	state := planTestState()
	ref := BundleItemRef{BundleAssetSkill, "s1"}
	state.Existing[ref] = BundleTargetAsset{ID: "s1", ProjectID: "pB", Writable: true,
		Definition: SkillDefinition{ID: "s1", ProjectID: "pB", Source: &SkillSource{Provider: SkillSourceSkillHub}}}
	plan = PlanBundleImport(b, state, map[string]BundleImportDecision{"skill/s1": {Action: BundleActionOverwrite}}, nil)
	if item := planItem(t, plan, BundleAssetSkill, "s1"); item.Status != BundleImportForbidden {
		t.Fatalf("overwrite of an installed skill: %+v", item)
	}
	for name, files := range map[string]map[string]string{
		"path":      {"../../x": "boom"},
		"duplicate": {"bin/tool": "text"},
		"size":      {"big.md": strings.Repeat("x", int(SkillFileMaxBytes)+1)},
	} {
		bad := planTestBundle(t)
		bad.Assets.Skills[0].Files = files
		plan := PlanBundleImport(bad, planTestState(), nil, nil)
		if item := planItem(t, plan, BundleAssetSkill, "s1"); plan.OK || item.Status != BundleImportInvalid {
			t.Fatalf("%s: %+v", name, item)
		}
	}
}

// Review eea02b62 F9: IDs with surrounding spaces are rejected, never
// panicking on rename.
func TestPlanBundleImportRejectsSpacedIDs(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.Workflows[1].ID = " wf-child"
	b.Assets.Agents[0].ID = " a1"
	if msg := BundleIDError(b); !strings.Contains(msg, `" wf-child"`) || !strings.Contains(msg, `" a1"`) {
		t.Fatalf("BundleIDError = %q", msg)
	}
	decisions := map[string]BundleImportDecision{
		"workflow/ wf-child": {Action: BundleActionRename, NewID: "x"},
		"agent/ a1":          {Action: BundleActionRename, NewID: "y"},
	}
	plan := PlanBundleImport(b, planTestState(), decisions, nil)
	if plan.OK {
		t.Fatalf("plan ok with spaced IDs: %+v", plan.Items)
	}
	for _, typ := range []string{BundleAssetWorkflow, BundleAssetAgent} {
		id := " wf-child"
		if typ == BundleAssetAgent {
			id = " a1"
		}
		if item := planItem(t, plan, typ, id); item.Status != BundleImportInvalid {
			t.Fatalf("%s: %+v", typ, item)
		}
	}
	if BundleIDError(planTestBundle(t)) != "" {
		t.Fatal("clean bundle rejected")
	}
}

// Review 52a0adaa F1: encoding/json folds keys with Unicode case folding
// (U+017F long s folds to "s"); the scan counts such keys like the decoder.
func TestScanBundleShapeFoldsKeysLikeTheDecoder(t *testing.T) {
	raw := []byte(`{"aſſets":{"ruleſ":[{"id":"r1"}],"ſkills":[{"id":"s1"}],"mcpſervers":[{"id":"m"}]}}`)
	shape, err := ScanBundleShape(raw)
	if err != nil {
		t.Fatal(err)
	}
	var b Bundle
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatal(err)
	}
	decoded := len(b.Assets.Rules) + len(b.Assets.Skills)
	if decoded != 2 || len(b.Assets.MCPServers) != 1 {
		t.Fatalf("decoder: %+v", b.Assets)
	}
	if shape.NonMCPAssets() != decoded || shape.Assets["mcpservers"] != 1 {
		t.Fatalf("scan = %+v, decoded %d non-MCP assets", shape, decoded)
	}
}

// Review 52a0adaa F2: every manifest entry maps to one asset or file, within
// the upload size limits, before any file content is decoded.
func TestBundleManifestErrorRejectsDuplicateAndStrayEntries(t *testing.T) {
	if msg := BundleManifestError(planTestBundle(t)); msg != "" {
		t.Fatalf("exported bundle rejected: %s", msg)
	}
	cases := map[string]func(b *Bundle){
		"duplicate file": func(b *Bundle) {
			for i := 0; i < 200; i++ {
				b.Manifest.Files = append(b.Manifest.Files, b.Manifest.Files[0])
			}
		},
		"duplicate asset": func(b *Bundle) { b.Manifest.Assets = append(b.Manifest.Assets, b.Manifest.Assets[0]) },
		"file of a missing asset": func(b *Bundle) {
			f := b.Manifest.Files[0]
			f.AssetID = "nope"
			b.Manifest.Files = append(b.Manifest.Files, f)
		},
		"file of a role": func(b *Bundle) {
			f := b.Manifest.Files[0]
			f.AssetType, f.AssetID = BundleAssetAgent, "a1"
			b.Manifest.Files = append(b.Manifest.Files, f)
		},
		"declared size over the limit": func(b *Bundle) { b.Manifest.Files[0].Size = SkillFileMaxBytes + 1 },
		"encoded content over the limit": func(b *Bundle) {
			f := b.Manifest.Files[0]
			b.Files[BundleFileKey(f.AssetType, f.AssetID, f.Path)] = strings.Repeat("A", int(BundleBase64Size(SkillFileMaxBytes))+4)
		},
		"total over the limit": func(b *Bundle) {
			for i := 0; i < 7; i++ {
				f := b.Manifest.Files[0]
				f.Path = fmt.Sprintf("big/%d", i)
				f.Size = SkillFileMaxBytes
				b.Manifest.Files = append(b.Manifest.Files, f)
			}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			b := planTestBundle(t)
			b.Manifest.Files = slices.Clone(b.Manifest.Files)
			b.Manifest.Assets = slices.Clone(b.Manifest.Assets)
			b.Files = maps.Clone(b.Files)
			mutate(&b)
			if msg := BundleManifestError(b); msg == "" {
				t.Fatal("accepted")
			}
		})
	}
}

// Review 52a0adaa F3: the plan carries at most BundleImportMaxWarnings
// secret warnings, then one line saying more were left out (review 28a25e8d
// F3: the scan stops at the cap, so the rest is not counted).
func TestPlanBundleImportCapsWarnings(t *testing.T) {
	b := planTestBundle(t)
	line := "use token ghp_" + strings.Repeat("a", 30)
	b.Assets.Agents[0].Prompt = strings.Repeat(line+"\n", BundleImportMaxWarnings+50)
	plan := PlanBundleImport(b, planTestState(), nil, nil)
	if len(plan.Warnings) != BundleImportMaxWarnings+1 || !strings.Contains(plan.Warnings[BundleImportMaxWarnings], "more possible secrets not listed") {
		t.Fatalf("%d warnings, last %q", len(plan.Warnings), plan.Warnings[len(plan.Warnings)-1])
	}
}
