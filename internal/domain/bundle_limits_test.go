package domain

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Review 52a0adaa F14: over-long IDs, names, references and manifest fields
// are rejected before planning, and the error does not echo them whole.
func TestBundleFieldSizeErrorRejectsLongFields(t *testing.T) {
	long := strings.Repeat("x", BundleImportMaxIDBytes+1)
	longName := strings.Repeat("n", BundleImportMaxNameBytes+1)
	cases := map[string]func(b *Bundle){
		"asset ID":   func(b *Bundle) { b.Assets.Rules[0].ID = long },
		"asset name": func(b *Bundle) { b.Assets.Agents[0].Name = longName },
		"MCP ID":     func(b *Bundle) { b.Assets.MCPServers[0].ID = long },
		"MCP key":    func(b *Bundle) { b.Assets.MCPServers[0].Key = long },
		"reference":  func(b *Bundle) { b.Assets.Agents[0].Skills = []string{long} },
		"node ID":    func(b *Bundle) { b.Assets.Workflows[0].Nodes[0].ID = long },
		"inline file": func(b *Bundle) {
			b.Assets.Skills[0].Files = map[string]string{strings.Repeat("p", BundleImportMaxPathBytes+1): "x"}
		},
		"manifest asset": func(b *Bundle) { b.Manifest.Assets[0].Name = longName },
		"manifest file":  func(b *Bundle) { b.Manifest.Files[0].Path = strings.Repeat("p", BundleImportMaxPathBytes+1) },
		"secret ref":     func(b *Bundle) { b.Manifest.Secrets[0].Ref = long },
		"requirement": func(b *Bundle) {
			b.Manifest.Requirements = append(b.Manifest.Requirements, BundleRequirement{Kind: "x", AssetType: "agent", AssetID: "a1", Detail: strings.Repeat("d", BundleImportMaxDetailBytes+1)})
		},
		"role model":  func(b *Bundle) { b.Assets.Agents[0].Model = strings.Repeat(" ", BundleImportMaxSettingBytes+1) },
		"role effort": func(b *Bundle) { b.Assets.Agents[0].Effort = strings.Repeat(" ", BundleImportMaxSettingBytes+1) },
		"role runner": func(b *Bundle) {
			b.Assets.Agents[0].ExecutionRunnerID = strings.Repeat("r", BundleImportMaxSettingBytes+1)
		},
		"node runner": func(b *Bundle) {
			b.Assets.Workflows[0].Nodes[0].ExecutionRunnerID = strings.Repeat("r", BundleImportMaxSettingBytes+1)
		},
		"preview model": func(b *Bundle) {
			b.Assets.Workflows[0].Preview = &PreviewContract{Enabled: true, Model: strings.Repeat(" ", BundleImportMaxSettingBytes+1)}
		},
		"preview source": func(b *Bundle) {
			b.Assets.Workflows[0].Preview = &PreviewContract{Enabled: true, SourcePath: strings.Repeat("p", BundleImportMaxPathBytes+1)}
		},
		"edge when": func(b *Bundle) {
			b.Assets.Workflows[0].Edges = append(b.Assets.Workflows[0].Edges, WorkflowEdge{ID: "e-long", When: strings.Repeat(" ", BundleImportMaxSettingBytes+1)})
		},
		"edge condition value": func(b *Bundle) {
			b.Assets.Workflows[0].Edges = append(b.Assets.Workflows[0].Edges, WorkflowEdge{ID: "e-long",
				Condition: &WorkflowCondition{Type: "route", Values: []string{strings.Repeat("v", BundleImportMaxConditionValueBytes+1)}}})
		},
		"header value": func(b *Bundle) {
			b.Assets.MCPServers[0].Headers = map[string]string{"X": strings.Repeat("v", BundleImportMaxMCPValueBytes+1)}
		},
		"header name": func(b *Bundle) {
			b.Assets.MCPServers[0].Headers = map[string]string{strings.Repeat("h", BundleImportMaxMCPKeyBytes+1): "v"}
		},
		"header total": func(b *Bundle) {
			env := map[string]string{}
			for i := range 5 {
				env[fmt.Sprintf("E%d", i)] = strings.Repeat("v", BundleImportMaxMCPValueBytes)
			}
			b.Assets.MCPServers[0].Environment = env
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			b := cloneTestBundle(t, planTestBundle(t))
			if msg := BundleFieldSizeError(b); msg != "" {
				t.Fatalf("fixture rejected: %s", msg)
			}
			mutate(&b)
			msg, tooLarge := BundleImportCheck(b)
			if msg == "" || !tooLarge {
				t.Fatalf("BundleImportCheck = %q, %v", msg, tooLarge)
			}
			if len(msg) > 400 {
				t.Fatalf("error echoes the field: %d bytes", len(msg))
			}
		})
	}
}

func TestBundleImportCheckAcceptsExport(t *testing.T) {
	if msg, _ := BundleImportCheck(planTestBundle(t)); msg != "" {
		t.Fatalf("BundleImportCheck = %q", msg)
	}
}

// Review 52a0adaa F15: the manifest secret and requirement counts are part
// of the shared check, so export applies them too.
func TestBundleLimitErrorCountsSecretsAndRequirements(t *testing.T) {
	b := planTestBundle(t)
	b.Manifest.Requirements = make([]BundleRequirement, BundleImportMaxEntries+1)
	if msg := BundleLimitError(b); !strings.Contains(msg, "requirements") {
		t.Fatalf("BundleLimitError = %q", msg)
	}
	b = planTestBundle(t)
	b.Manifest.Secrets = make([]BundleSecretRef, BundleImportMaxEntries+1)
	if msg := BundleLimitError(b); !strings.Contains(msg, "secrets") {
		t.Fatalf("BundleLimitError = %q", msg)
	}
}

func TestBundleRequestSizeError(t *testing.T) {
	long := strings.Repeat("x", BundleImportMaxIDBytes+1)
	for name, tc := range map[string]struct {
		d map[string]BundleImportDecision
		s map[string]string
	}{
		"newId":        {d: map[string]BundleImportDecision{"agent/a1": {Action: "rename", NewID: long}}},
		"decision key": {d: map[string]BundleImportDecision{"agent/" + long + strings.Repeat("y", 40): {Action: "skip"}}},
		"secret ref":   {s: map[string]string{long: "v"}},
		"secret value": {s: map[string]string{"r": strings.Repeat("v", BundleImportMaxSecretBytes+1)}},
	} {
		if msg := BundleRequestSizeError(tc.d, tc.s); msg == "" || len(msg) > 300 {
			t.Errorf("%s: BundleRequestSizeError = %q", name, msg)
		}
	}
	if msg := BundleRequestSizeError(map[string]BundleImportDecision{"agent/a1": {Action: "rename", NewID: "a2"}}, map[string]string{"r": "v"}); msg != "" {
		t.Fatalf("valid request rejected: %s", msg)
	}
}

// Review 52a0adaa F10: a header whose provided secrets would expand it past
// the value bound marks the server invalid, and the value is never built.
func TestPlanBundleImportBoundsSecretExpansion(t *testing.T) {
	b := planTestBundle(t)
	ref := b.Manifest.Secrets[0].Ref
	if b.Manifest.Secrets[0].Name != "Authorization" {
		t.Fatalf("fixture changed: %+v", b.Manifest.Secrets)
	}
	b.Assets.MCPServers[0].Headers["Authorization"] = strings.Repeat("${bundle-secret:"+ref+"}", 100)
	secret := strings.Repeat("s", BundleImportMaxSecretBytes)
	plan := PlanBundleImport(b, planTestState(), nil, map[string]string{ref: secret})
	item := planItem(t, plan, BundleAssetMCP, "gh")
	if item.Status != BundleImportInvalid || !strings.Contains(strings.Join(item.Reasons, "\n"), "once the provided secrets are filled in") {
		t.Fatalf("item = %+v", item)
	}
	if plan.OK {
		t.Fatal("plan OK")
	}
	for _, w := range plan.Writes.MCPServers {
		if v := w.Def.Headers["Authorization"]; len(v) > BundleImportMaxMCPValueBytes {
			t.Fatalf("expanded value of %d bytes built", len(v))
		}
	}
	// The resolver refuses it on its own as well.
	server := MCPServerDefinition{ID: "gh", Headers: map[string]string{"Authorization": strings.Repeat("${bundle-secret:"+ref+"}", 100)}}
	missing := ResolveBundleSecrets(&server, "gh", BundleSecretBindings(b.Manifest.Secrets), map[string]string{ref: secret})
	if _, kept := server.Headers["Authorization"]; kept || !slices.Equal(missing, []string{ref}) {
		t.Fatalf("headers %d bytes, missing %v", len(server.Headers["Authorization"]), missing)
	}
}

// Review 52a0adaa F10: the reasons, requirements and warnings of a plan are
// truncated per line and capped in total.
func TestCapPlanTextBoundsTotal(t *testing.T) {
	plan := BundleImportPlan{Items: make([]BundleImportItem, 1000)}
	for i := range plan.Items {
		plan.Items[i].Reasons = []string{strings.Repeat("r", 5000), strings.Repeat("q", 1500)}
	}
	for range 3000 {
		plan.Requirements = append(plan.Requirements, BundleRequirement{Kind: "secret", AssetType: "mcp", AssetID: "gh", Detail: strings.Repeat("d", 1000)})
	}
	plan.Warnings = []string{"w"}
	capPlanText(&plan)
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > BundleImportMaxPlanTextBytes+200<<10 {
		t.Fatalf("plan is %d bytes", len(raw))
	}
	for _, r := range plan.Items[0].Reasons {
		if len(r) > BundleImportMaxMessageBytes+len("…") {
			t.Fatalf("reason of %d bytes", len(r))
		}
	}
	last := plan.Items[len(plan.Items)-1].Reasons
	if len(last) != 1 || !strings.Contains(last[0], "2 more reasons left out") {
		t.Fatalf("last item reasons = %q", last)
	}
	if got := plan.Requirements[len(plan.Requirements)-1].Detail; !strings.Contains(got, "3000 more requirements left out") {
		t.Fatalf("last requirement = %q", got)
	}
	if !strings.Contains(plan.Warnings[0], "1 more warnings left out") {
		t.Fatalf("warnings = %q", plan.Warnings)
	}
}

func TestBundleTruncateBytesKeepsUTF8(t *testing.T) {
	got := bundleTruncateBytes(strings.Repeat("é", 10), 5)
	if got != "éé…" {
		t.Fatalf("bundleTruncateBytes = %q", got)
	}
}

func cloneTestBundle(t *testing.T, b Bundle) Bundle {
	t.Helper()
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	var out Bundle
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
