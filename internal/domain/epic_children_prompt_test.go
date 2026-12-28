package domain

import "testing"

const testEpicPrompt = "Epic work\n\n" + EpicChildrenPromptHeading +
	"\n- #11 Login [status: done] — MR: app: https://git.example.com/team/app/-/merge_requests/4 (merged)" +
	"\n- #12 Docs [status: done] — MR: https://github.com/acme/app/pull/7 (opened); https://git.example.com/team/lib/-/merge_requests/6 (unknown)" +
	"\n- #13 Todo [status: todo] — no MR" +
	"\n\nHandoff from previous LOOP steps on this requirement: https://git.example.com/team/app/-/merge_requests/99"

func TestEpicChildMRKeys(t *testing.T) {
	keys := EpicChildMRKeys(testEpicPrompt)
	for _, mr := range []struct {
		project string
		iid     int
	}{{"team/app", 4}, {"github:acme/app", 7}, {"team/lib", 6}, {"TEAM/App", 4}} {
		if !IsEpicChildMR(keys, mr.project, mr.iid) {
			t.Fatalf("%s#%d not recognised as a child MR: %v", mr.project, mr.iid, keys)
		}
	}
	if IsEpicChildMR(keys, "team/app", 99) {
		t.Fatalf("an MR after the child block must not count as a child MR: %v", keys)
	}
	if keys := EpicChildMRKeys("plain prompt https://git.example.com/team/app/-/merge_requests/4"); keys != nil || IsEpicChildMR(keys, "team/app", 4) {
		t.Fatalf("prompt without a child block: %v", keys)
	}
}

// F1: an epic run quotes its children's MRs (e.g. in the epic MR body); they
// must never be resolved as the epic's own delivery MR.
func TestResolveRunDeliveryMRsSkipsEpicChildMRs(t *testing.T) {
	run := Run{
		Input: testEpicPrompt,
		Repositories: []RepositoryContext{
			{RepositoryID: "app", Name: "app", GongfengProjectID: "team/app", WorkBranch: "epic/x"},
			{RepositoryID: "lib", Name: "lib", GongfengProjectID: "team/lib", WorkBranch: "epic/x"},
		},
		Artifacts: []Artifact{
			{Name: "mr-body", NodeID: "mr", Content: "Epic MR https://git.example.com/team/app/-/merge_requests/20\nIncludes https://git.example.com/team/app/-/merge_requests/4 and https://git.example.com/team/lib/-/merge_requests/6"},
			{Name: "closeout", Content: "child https://git.example.com/team/app/-/merge_requests/4"},
		},
	}
	got := ResolveRunDeliveryMRs(run, func(RepositoryContext) (DeliveryMR, bool) { return DeliveryMR{}, false })
	if len(got) != 1 || got[0].Project != "team/app" || got[0].IID != 20 {
		t.Fatalf("epic run must resolve only its own MR, got %+v", got)
	}

	legacy := Run{Input: testEpicPrompt, Artifacts: []Artifact{
		{Name: "mr-body", Content: "https://git.example.com/team/lib/-/merge_requests/6 https://github.com/acme/app/pull/7"},
	}}
	if got := ResolveRunDeliveryMRs(legacy, nil); len(got) != 0 {
		t.Fatalf("child MRs only: want none, got %+v", got)
	}
	legacy.Artifacts = nil
	legacy.Telemetry = []TelemetryEvent{
		{Attributes: map[string]any{"url": "https://git.example.com/team/app/-/merge_requests/4"}},
		{Attributes: map[string]any{"url": "https://git.example.com/team/app/-/merge_requests/21"}},
	}
	if got := ResolveRunDeliveryMRs(legacy, nil); len(got) != 1 || got[0].IID != 21 {
		t.Fatalf("telemetry must skip child MRs, got %+v", got)
	}
}
