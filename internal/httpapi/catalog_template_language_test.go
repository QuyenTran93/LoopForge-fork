package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func templateLanguageRequest(t *testing.T, f cvBHTTPFixture, method, path, lang string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var raw []byte
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-LoopForge-Language", lang)
	req = authedRequest(t, req, f.user)
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	return rec
}

// Saving a built-in LOOP or role answers with the same localized view the
// editor loaded, while the stored template keeps its zh source text.
func TestSavingBuiltInTemplateReturnsLocalizedView(t *testing.T) {
	for _, lang := range []string{"en", "vi"} {
		t.Run(lang, func(t *testing.T) {
			t.Setenv("AGENTFLOW_PLATFORM_ADMINS", "example-admin")
			f := cvBNewHTTPFixture(t)
			if err := repo.SeedTestGenericTemplates(f.s); err != nil {
				t.Fatal(err)
			}
			if err := f.s.PutUser(domain.User{LoginName: "example-admin", ChineseName: "Admin"}); err != nil {
				t.Fatal(err)
			}
			admin, _ := f.s.UserByLoginName("example-admin")
			f.user = admin
			id := repo.GenericBackendDeliveryWorkflowID
			before, _ := f.s.GenericTemplateByWorkflow(id)

			rec := templateLanguageRequest(t, f, http.MethodGet, "/api/workflows/"+id+"/agents", lang, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("agents = %d: %s", rec.Code, rec.Body.String())
			}
			var shownAgents []domain.AgentDefinition
			if err := json.Unmarshal(rec.Body.Bytes(), &shownAgents); err != nil || len(shownAgents) == 0 {
				t.Fatalf("agents body: %v %s", err, rec.Body.String())
			}
			shownAgent := shownAgents[0]
			if shownAgent.Name == before.Agents[0].Name {
				t.Fatalf("role name not localized for %s: %q", lang, shownAgent.Name)
			}
			rec = templateLanguageRequest(t, f, http.MethodPut, "/api/workflows/"+id+"/agents", lang, shownAgent)
			if rec.Code != http.StatusOK {
				t.Fatalf("save role = %d: %s", rec.Code, rec.Body.String())
			}
			var savedAgent domain.AgentDefinition
			if err := json.Unmarshal(rec.Body.Bytes(), &savedAgent); err != nil {
				t.Fatal(err)
			}
			if savedAgent.Name != shownAgent.Name || savedAgent.Description != shownAgent.Description || savedAgent.Prompt != shownAgent.Prompt {
				t.Fatalf("role save response not localized: name %q want %q", savedAgent.Name, shownAgent.Name)
			}
			after, _ := f.s.GenericTemplateByWorkflow(id)
			if after.Agents[0].Name != before.Agents[0].Name {
				t.Fatalf("stored role name = %q, want zh source %q", after.Agents[0].Name, before.Agents[0].Name)
			}

			rec = templateLanguageRequest(t, f, http.MethodGet, "/api/workflows/"+id, lang, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("workflow = %d: %s", rec.Code, rec.Body.String())
			}
			var shown domain.WorkflowDefinition
			if err := json.Unmarshal(rec.Body.Bytes(), &shown); err != nil {
				t.Fatal(err)
			}
			localizedAny := shown.Name != before.Workflow.Name || shown.Description != before.Workflow.Description
			for i := range shown.Nodes {
				if i < len(before.Workflow.Nodes) && shown.Nodes[i].Name != before.Workflow.Nodes[i].Name {
					localizedAny = true
				}
			}
			if !localizedAny {
				t.Fatalf("workflow view not localized for %s", lang)
			}
			rec = templateLanguageRequest(t, f, http.MethodPut, "/api/workflows", lang, shown)
			if rec.Code != http.StatusOK {
				t.Fatalf("save workflow = %d: %s", rec.Code, rec.Body.String())
			}
			var saved domain.WorkflowDefinition
			if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil {
				t.Fatal(err)
			}
			if saved.Name != shown.Name || saved.Description != shown.Description {
				t.Fatalf("workflow save response not localized: %q want %q", saved.Name, shown.Name)
			}
			for i := range saved.Nodes {
				if i < len(shown.Nodes) && saved.Nodes[i].Name != shown.Nodes[i].Name {
					t.Fatalf("node %d name = %q want %q", i, saved.Nodes[i].Name, shown.Nodes[i].Name)
				}
			}
			stored, _ := f.s.Workflow(id)
			if stored.Name != before.Workflow.Name || stored.Description != before.Workflow.Description {
				t.Fatalf("stored workflow name = %q, want zh source %q", stored.Name, before.Workflow.Name)
			}
			for i := range stored.Nodes {
				if i < len(before.Workflow.Nodes) && stored.Nodes[i].Name != before.Workflow.Nodes[i].Name {
					t.Fatalf("stored node %d name = %q, want zh source %q", i, stored.Nodes[i].Name, before.Workflow.Nodes[i].Name)
				}
			}

			rec = templateLanguageRequest(t, f, http.MethodPost, "/api/workflows/"+id+"/publish", lang, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("publish = %d: %s", rec.Code, rec.Body.String())
			}
			var published domain.WorkflowDefinition
			if err := json.Unmarshal(rec.Body.Bytes(), &published); err != nil {
				t.Fatal(err)
			}
			if published.Name != shown.Name || published.Description != shown.Description {
				t.Fatalf("publish response name = %q want %q", published.Name, shown.Name)
			}
			for i := range published.Nodes {
				if i < len(shown.Nodes) && published.Nodes[i].Name != shown.Nodes[i].Name {
					t.Fatalf("published node %d name = %q want %q", i, published.Nodes[i].Name, shown.Nodes[i].Name)
				}
			}
		})
	}
}
