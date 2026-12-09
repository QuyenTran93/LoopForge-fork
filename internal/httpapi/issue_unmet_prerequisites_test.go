package httpapi

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

type unmetPrerequisitesView struct {
	ID                 string                     `json:"id"`
	UnmetPrerequisites []domain.IssuePrerequisite `json:"unmetPrerequisites"`
}

func TestIssueViewsReportUnmetPrerequisites(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.PutProject(domain.Project{ID: "unmet", Name: "Unmet", OwnerID: 1}); err != nil {
		t.Fatal(err)
	}
	e := engine.New(st, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces")))
	h := New(st, e, tracker.NewService(), "", "")
	create := func(body map[string]any) map[string]any {
		body["projectId"], body["kind"] = "unmet", "requirement"
		return requestJSON[map[string]any](t, h, http.MethodPost, "/api/issues", body, http.StatusOK)
	}
	setStatus := func(id, status string) {
		t.Helper()
		issue, ok := st.Issue(id)
		if !ok {
			t.Fatalf("issue %s missing", id)
		}
		issue.Status = status
		if err := st.PutIssue(issue); err != nil {
			t.Fatal(err)
		}
	}
	decode := func(raw any) unmetPrerequisitesView {
		t.Helper()
		data, err := json.Marshal(raw)
		if err != nil {
			t.Fatal(err)
		}
		var v unmetPrerequisitesView
		if err := json.Unmarshal(data, &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	detail := func(id string) map[string]any {
		t.Helper()
		body := requestEmptyJSON[map[string]any](t, h, http.MethodGet, "/api/issues/"+id, http.StatusOK)
		issue, _ := body["issue"].(map[string]any)
		if issue == nil {
			t.Fatalf("detail without issue: %v", body)
		}
		return issue
	}
	listed := func(path, id string) map[string]any {
		t.Helper()
		var items []any
		if path == "/api/issues" {
			items = requestEmptyJSON[[]any](t, h, http.MethodGet, path, http.StatusOK)
		} else {
			page := requestEmptyJSON[map[string]any](t, h, http.MethodGet, path, http.StatusOK)
			items, _ = page["items"].([]any)
		}
		for _, item := range items {
			if m, _ := item.(map[string]any); m != nil && m["id"] == id {
				return m
			}
		}
		t.Fatalf("%s does not list %s", path, id)
		return nil
	}
	wantDependency := func(where string, raw map[string]any, depID string) {
		t.Helper()
		v := decode(raw)
		if len(v.UnmetPrerequisites) != 1 || v.UnmetPrerequisites[0].ID != depID || v.UnmetPrerequisites[0].Relation != domain.IssuePrerequisiteDependency {
			t.Fatalf("%s: unmetPrerequisites = %+v, want [{id:%s relation:dependency}]", where, v.UnmetPrerequisites, depID)
		}
	}
	wantNoKey := func(where string, raw map[string]any) {
		t.Helper()
		if _, ok := raw["unmetPrerequisites"]; ok {
			t.Fatalf("%s: unexpected unmetPrerequisites key: %v", where, raw["unmetPrerequisites"])
		}
	}

	plain := create(map[string]any{"title": "Independent"})
	wantNoKey("POST plain", plain)
	plainID := plain["id"].(string)
	wantNoKey("detail plain", detail(plainID))
	wantNoKey("list plain", listed("/api/issues", plainID))
	wantNoKey("page plain", listed("/api/issues?limit=100", plainID))

	a := create(map[string]any{"title": "A"})
	aID := a["id"].(string)
	b := create(map[string]any{"title": "B", "dependsOn": []string{aID}})
	bID := b["id"].(string)
	wantDependency("POST B", b, aID)
	wantDependency("detail B", detail(bID), aID)
	wantDependency("list B", listed("/api/issues", bID), aID)
	wantDependency("page B", listed("/api/issues?limit=100", bID), aID)
	put := requestJSON[map[string]any](t, h, http.MethodPut, "/api/issues", map[string]any{"id": bID, "title": "B v2"}, http.StatusOK)
	wantDependency("PUT B", put, aID)

	setStatus(aID, "done")
	wantNoKey("detail B after A done", detail(bID))
	wantNoKey("list B after A done", listed("/api/issues", bID))

	setStatus(aID, "cancelled")
	wantDependency("detail B after A cancelled", detail(bID), aID)
	wantDependency("page B after A cancelled", listed("/api/issues?limit=100", bID), aID)

	if err := st.DeleteIssue(aID); err != nil {
		t.Fatal(err)
	}
	wantNoKey("detail B after A deleted", detail(bID))
	wantNoKey("list B after A deleted", listed("/api/issues", bID))

	parent := create(map[string]any{"title": "Parent"})
	parentID := parent["id"].(string)
	child := create(map[string]any{"title": "Child", "parentId": parentID})
	childID := child["id"].(string)
	wantNoKey("child without prerequisites", child)
	for where, raw := range map[string]map[string]any{
		"detail parent": detail(parentID),
		"list parent":   listed("/api/issues", parentID),
		"page parent":   listed("/api/issues?limit=100", parentID),
	} {
		v := decode(raw)
		if len(v.UnmetPrerequisites) != 1 || v.UnmetPrerequisites[0].ID != childID || v.UnmetPrerequisites[0].Relation != domain.IssuePrerequisiteChild {
			t.Fatalf("%s: unmetPrerequisites = %+v, want [{id:%s relation:child}]", where, v.UnmetPrerequisites, childID)
		}
	}
	wantNoKey("list plain unchanged", listed("/api/issues", plainID))
}
