package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

// Review 893f45a1 F26: errors for a bundle that cannot be decoded or has an
// unknown kind do not repeat the rejected value in full.
func TestBundleImportErrorsDoNotEchoLargeValues(t *testing.T) {
	env := newBundleTestEnv(t)
	big := strings.Repeat("x", 1<<20)
	target := domain.BundleImportTarget{ProjectID: "open", AutoSelectSandbox: true}
	cases := map[string]struct {
		bundle map[string]any
		code   string
	}{
		"bad updatedAt": {map[string]any{"kind": domain.BundleKind, "formatVersion": domain.BundleFormatVersion,
			"assets": map[string]any{"workflows": []any{map[string]any{"id": "wf", "name": "W", "updatedAt": big}}}}, domain.BundleErrInvalidRequest},
		"unknown kind": {map[string]any{"kind": big, "formatVersion": domain.BundleFormatVersion}, domain.BundleErrFormatUnsupported},
	}
	for name, tc := range cases {
		w := env.post("admin", "/api/bundles/import/preview", importBody(t, tc.bundle, target, nil, nil))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String()[:min(w.Body.Len(), 512)])
		}
		var be domain.BundleError
		if err := json.Unmarshal(w.Body.Bytes(), &be); err != nil {
			t.Fatal(err)
		}
		if be.Code != tc.code || len(be.Message) > domain.BundleImportMaxMessageBytes+8 {
			t.Fatalf("%s: code %q, message of %d bytes", name, be.Code, len(be.Message))
		}
	}
}
