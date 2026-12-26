package domain

import (
	"encoding/json"
	"strings"
	"testing"
)

// Review 893f45a1 F1: every array element and map entry counts toward one
// cap, at any depth, so no nested list (role bindings, node lists, MCP
// arguments or headers) lets a small body decode into millions of values.
// Struct fields do not count, and export counts the same way.
func TestBundleShapeCapsAllNestedCollections(t *testing.T) {
	over := BundleImportMaxCollectionItems + 1
	for name, raw := range map[string]string{
		"role hooks":   `{"assets":{"agents":[{"id":"a","hooks":[` + strings.Repeat("{},", over-1) + `{}]}]}}`,
		"node lists":   `{"assets":{"workflows":[{"id":"w","nodes":[{"knowledgeRefs":[` + strings.Repeat("{},", over-1) + `{}]}]}]}}`,
		"mcp args":     `{"assets":{"mcpServers":[{"id":"m","args":[` + strings.Repeat(`"",`, over-1) + `""]}]}}`,
		"unknown keys": `{"assets":{"rules":[{"id":"r","extra":[` + strings.Repeat("[],", over-1) + `[]]}]}}`,
	} {
		shape, err := ScanBundleShape([]byte(raw))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.Contains(shape.LimitError(), "list items and map entries") {
			t.Fatalf("%s: items=%d limit=%q", name, shape.CollectionItems, shape.LimitError())
		}
	}
	var headers strings.Builder
	headers.WriteString(`{"assets":{"mcpServers":[{"id":"m","headers":{`)
	for i := 0; i < over; i++ {
		if i > 0 {
			headers.WriteByte(',')
		}
		headers.WriteString(`"h` + itoa(i) + `":""`)
	}
	headers.WriteString(`}}]}}`)
	if shape, err := ScanBundleShape([]byte(headers.String())); err != nil || shape.LimitError() == "" {
		t.Fatalf("map entries: items=%d err=%v", shape.CollectionItems, err)
	}

	// Struct fields are not items; the typed count of export agrees with the
	// scan of the encoding.
	b := planTestBundle(t)
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	shape, err := ScanBundleShape(raw)
	if err != nil {
		t.Fatal(err)
	}
	if shape.LimitError() != "" || shape.CollectionItems == 0 || shape.CollectionItems != bundleCollectionItems(b) {
		t.Fatalf("scan=%d typed=%d limit=%q", shape.CollectionItems, bundleCollectionItems(b), shape.LimitError())
	}
	b.Assets.MCPServers[0].Args = make([]string, BundleImportMaxCollectionItems)
	if msg := BundleLimitError(b); !strings.Contains(msg, "list items and map entries") {
		t.Fatalf("BundleLimitError = %q", msg)
	}
}

func itoa(i int) string {
	b, _ := json.Marshal(i)
	return string(b)
}

// Review 893f45a1 F13: a LOOP created by an import starts without the source
// instance's template version; an overwrite keeps the target's.
func TestPlanBundleImportResetsSourceTemplateVersion(t *testing.T) {
	b := planTestBundle(t)
	for i := range b.Assets.Workflows {
		b.Assets.Workflows[i].SourceTemplateVersion = 7
	}
	state := planTestState()
	wfRef := BundleItemRef{BundleAssetWorkflow, "wf"}
	state.Existing[wfRef] = BundleTargetAsset{ID: "wf", ProjectID: "pB", Writable: true,
		Definition: WorkflowDefinition{ID: "wf", ProjectID: "pB", SourceTemplateVersion: 3}}
	plan := PlanBundleImport(b, state, map[string]BundleImportDecision{BundleDecisionKey(wfRef): {Action: BundleActionOverwrite}}, nil)
	got := map[string]int{}
	for _, w := range plan.Writes.Workflows {
		got[w.Def.ID] = w.Def.SourceTemplateVersion
	}
	if got["wf"] != 3 || got["wf-child"] != 0 {
		t.Fatalf("template versions = %v, want wf=3 (overwrite) wf-child=0 (created)", got)
	}
}
