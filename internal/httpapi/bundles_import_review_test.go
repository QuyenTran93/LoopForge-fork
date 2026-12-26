package httpapi

import (
	"net/http"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

// Review eea02b62 F1: access is checked on the raw bundle, before the item
// limits and before the bundle is decoded: a non-writer gets 403 even for a
// bundle over the limits; a writer gets the limit error.
func TestBundleImportChecksAccessBeforeDecoding(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	huge := []byte(`{"target":{"projectId":"proj-b"},"bundle":{"formatVersion":1,"assets":{"workflows":[` +
		strings.Repeat("{},", domain.BundleImportMaxAssets) + `{}]}}}`)
	for _, login := range []string{"viewer", "outsider"} {
		w := env.post(login, "/api/bundles/import/preview", huge)
		if w.Code != http.StatusForbidden || decodeBundleError(t, w).Code != domain.BundleErrForbidden {
			t.Fatalf("%s: %d %s", login, w.Code, w.Body.String())
		}
	}
	w := env.post("owner", "/api/bundles/import/preview", huge)
	if w.Code != http.StatusBadRequest || !strings.Contains(decodeBundleError(t, w).Message, "more than") {
		t.Fatalf("owner: %d %s", w.Code, w.Body.String())
	}
	// A personal MCP import may not carry other assets, counted on the raw bundle.
	personal := []byte(`{"target":{"mcpScope":"personal"},"bundle":{"formatVersion":1,"assets":{"Rules":[{}]}}}`)
	if w := env.post("outsider", "/api/bundles/import/preview", personal); w.Code != http.StatusBadRequest {
		t.Fatalf("personal with a rule: %d %s", w.Code, w.Body.String())
	}
	if w := env.post("owner", "/api/bundles/import/preview", []byte(`{"target":{"projectId":"proj-b"},"bundle":{"assets":[}}`)); w.Code != http.StatusBadRequest {
		t.Fatalf("malformed bundle: %d %s", w.Code, w.Body.String())
	}
}

// Review eea02b62 F8: an undecided MCP conflict reports the conflict only.
func TestBundleImportMCPConflictHasNoFalseReason(t *testing.T) {
	env := newBundleTestEnv(t)
	b := env.exportBundle(`{"items":[{"type":"mcp","id":"` + trackerMCPID + `"}]}`)
	plan := decodePlan(t, env.post("owner", "/api/bundles/import/preview", importBody(t, b, domain.BundleImportTarget{ProjectID: "proj-confidential"}, nil, nil)))
	item := bundlePlanItem(t, plan, domain.BundleAssetMCP, "tracker")
	if item.Status != domain.BundleImportConflict || len(item.Reasons) != 1 || strings.Contains(item.Reasons[0], "requires id and name") {
		t.Fatalf("conflict item = %+v", item)
	}
}

// Review eea02b62 F9: asset IDs with surrounding spaces are a 400.
func TestBundleImportRejectsSpacedIDs(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	b := env.exportBundle(`{"items":[{"type":"rule","id":"rule-style"}]}`)
	b.Assets.Rules[0].ID = " rule-style"
	b.Manifest.Assets[0].ID = " rule-style"
	b = resealBundle(t, b)
	w := env.post("owner", "/api/bundles/import/preview", importBody(t, b, domain.BundleImportTarget{ProjectID: "proj-b"}, nil, nil))
	if w.Code != http.StatusBadRequest || !strings.Contains(decodeBundleError(t, w).Message, "spaces") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}
