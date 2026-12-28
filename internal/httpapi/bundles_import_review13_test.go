package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/locale"
)

// Review 893f45a1 F19: the missing-model reason of an imported role follows
// the request language.
func TestBundleImportMissingModelReasonFollowsLanguage(t *testing.T) {
	env := newBundleTestEnv(t)
	if err := env.s.PutAgent(domain.AgentDefinition{ID: "role-oc", Name: "OC", ProjectID: "open", ExecutorID: "opencode", Prompt: "p"}); err != nil {
		t.Fatal(err)
	}
	b := env.exportBundle(`{"items":[{"type":"agent","id":"role-oc"}]}`)
	if err := env.s.DeleteAgent("role-oc"); err != nil {
		t.Fatal(err)
	}
	target := domain.BundleImportTarget{ProjectID: "open"}
	for lang, want := range map[string]string{"en": "OpenCode requires a model", "zh": "OpenCode 需要指定模型"} {
		r := httptest.NewRequest("POST", "http://localhost/api/bundles/import/preview", strings.NewReader(string(importBody(t, b, target, nil, nil))))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://localhost")
		r.Header.Set("Accept-Language", lang)
		r.AddCookie(env.cookies["admin"])
		w := httptest.NewRecorder()
		env.h.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s preview: %d %s", lang, w.Code, w.Body.String())
		}
		item := bundlePlanItem(t, decodePlan(t, w), domain.BundleAssetAgent, "role-oc")
		reasons := strings.Join(item.Reasons, " ")
		if item.Status != domain.BundleImportInvalid || !strings.Contains(reasons, want) || (lang == "en" && locale.ContainsHan(reasons)) {
			t.Fatalf("%s item = %+v", lang, item)
		}
	}
}
