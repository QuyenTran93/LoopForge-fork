package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

// Review 52a0adaa F1: a key encoding/json folds to "assets" (U+017F long s)
// cannot carry roles, rules, skills or LOOPs past the project check: a
// personal MCP import with such a key is a 400 and nothing is written.
func TestBundleImportFoldedAssetsKeyNeedsProject(t *testing.T) {
	env := newBundleTestEnv(t)
	b := env.exportBundle(`{"items":[{"type":"rule","id":"rule-style"}]}`)
	b.Assets.Rules[0].ID, b.Manifest.Assets[0].ID = "rule-folded", "rule-folded"
	b = resealBundle(t, b)
	raw := importBody(t, b, domain.BundleImportTarget{MCPScope: domain.BundleMCPScopePersonal, Shared: true}, nil, nil)
	folded := bytes.Replace(raw, []byte(`"assets":{`), []byte(`"aſſets":{`), 1)
	if bytes.Equal(raw, folded) {
		t.Fatal("assets key not found")
	}
	for _, path := range []string{"/api/bundles/import/preview", "/api/bundles/import"} {
		w := env.post("outsider", path, folded)
		if w.Code != http.StatusBadRequest || !strings.Contains(decodeBundleError(t, w).Message, "projectId") {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
	if _, ok := env.s.Rule("rule-folded"); ok {
		t.Fatal("a projectless rule was imported")
	}
}

// Review 52a0adaa F2: duplicate manifest file entries are a 400 before any
// file is decoded or planned.
func TestBundleImportRejectsDuplicateManifestFiles(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	b := env.exportBundle(`{"items":[{"type":"skill","id":"skill-tool"}]}`)
	if len(b.Manifest.Files) == 0 {
		t.Fatal("exported skill has no files")
	}
	for range 200 {
		b.Manifest.Files = append(b.Manifest.Files, b.Manifest.Files[0])
	}
	b = resealBundle(t, b)
	w := env.post("owner", "/api/bundles/import/preview", importBody(t, b, domain.BundleImportTarget{ProjectID: "proj-b"}, nil, nil))
	if w.Code != http.StatusBadRequest || !strings.Contains(decodeBundleError(t, w).Message, "more than once") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

// Review 52a0adaa F3: the slots are released before the response is written,
// so clients that never read their plan do not block other imports.
func TestBundleImportReleasesSlotsBeforeTheResponse(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	setBundleImportTimings(t, 50*time.Millisecond, time.Minute)
	body := importBody(t, env.exportBundle(`{"items":[{"type":"rule","id":"rule-style"}]}`), domain.BundleImportTarget{ProjectID: "proj-b"}, nil, nil)

	inWrite := make(chan struct{}, bundleImportConcurrency)
	unblock := make(chan struct{})
	done := make(chan struct{}, bundleImportConcurrency)
	logins := []string{"admin", "viewer"}
	// viewer is not a writer of proj-b; give it a project it may import into.
	env.importTargetProject("proj-v")
	viewer, _ := env.s.UserByLoginName("viewer")
	if p, ok := env.s.Project("proj-v"); ok {
		p.OwnerID = viewer.ID
		p.Members = nil
		if err := env.s.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}
	for i := range bundleImportConcurrency {
		target := "proj-b"
		if logins[i] == "viewer" {
			target = "proj-v"
		}
		r := httptest.NewRequest("POST", "http://localhost/api/bundles/import/preview", bytes.NewReader(bytes.Replace(body, []byte(`"proj-b"`), []byte(`"`+target+`"`), 1)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://localhost")
		r.AddCookie(env.cookies[logins[i]])
		go func() {
			env.h.ServeHTTP(&stalledResponseWriter{ResponseRecorder: httptest.NewRecorder(), inWrite: inWrite, unblock: unblock}, r)
			done <- struct{}{}
		}()
	}
	t.Cleanup(func() {
		close(unblock)
		for range bundleImportConcurrency {
			<-done
		}
	})
	for range bundleImportConcurrency {
		select {
		case <-inWrite:
		case <-time.After(10 * time.Second):
			t.Fatal("the previews never reached their response")
		}
	}
	if w := env.post("owner", "/api/bundles/import/preview", body); w.Code != http.StatusOK {
		t.Fatalf("preview beside unread responses: %d %s", w.Code, w.Body.String())
	}
}

// stalledResponseWriter blocks the first body write until unblock closes, as
// a client that does not read its response.
type stalledResponseWriter struct {
	*httptest.ResponseRecorder
	inWrite chan struct{}
	unblock chan struct{}
	started bool
}

func (w *stalledResponseWriter) Write(p []byte) (int, error) {
	if !w.started {
		w.started = true
		w.inWrite <- struct{}{}
		<-w.unblock
	}
	return w.ResponseRecorder.Write(p)
}

// Review 52a0adaa F6: bodies are read under a read slot, one per caller: a
// caller whose import body is still arriving gets 503 for a second import,
// while other callers are not blocked.
func TestBundleImportBoundsBodiesPerCaller(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	setBundleImportTimings(t, 50*time.Millisecond, time.Minute)
	body := importBody(t, env.exportBundle(`{"items":[{"type":"rule","id":"rule-style"}]}`), domain.BundleImportTarget{ProjectID: "proj-b"}, nil, nil)

	pr, pw := io.Pipe()
	r := httptest.NewRequest("POST", "http://localhost/api/bundles/import", pr)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://localhost")
	r.AddCookie(env.cookies["owner"])
	done := make(chan struct{})
	go func() {
		env.h.ServeHTTP(httptest.NewRecorder(), r)
		close(done)
	}()
	go func() { _, _ = pw.Write(body[:len(body)/2]) }()
	t.Cleanup(func() {
		_ = pw.CloseWithError(io.ErrUnexpectedEOF)
		<-done
	})
	deadline := time.Now().Add(5 * time.Second)
	for len(bundleImportReadSlots) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	w := env.post("owner", "/api/bundles/import/preview", body)
	if w.Code != http.StatusServiceUnavailable || decodeBundleError(t, w).Code != domain.BundleErrImportBusy {
		t.Fatalf("second import of the same caller: %d %s", w.Code, w.Body.String())
	}
	if w := env.post("admin", "/api/bundles/import/preview", body); w.Code != http.StatusOK {
		t.Fatalf("other caller: %d %s", w.Code, w.Body.String())
	}
}

// Review 52a0adaa F7: an imported LOOP gets the preview checks of a LOOP
// save (built-in CLI, valid source path) and is stored with the preview build
// node, as a save stores it.
func TestBundleImportValidatesLOOPPreview(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	target := domain.BundleImportTarget{ProjectID: "proj-b", AutoSelectSandbox: true}
	rename := map[string]domain.BundleImportDecision{"workflow/wf-child": {Action: domain.BundleActionRename, NewID: "wf-child-b"}}
	withPreview := func(p domain.PreviewContract) domain.Bundle {
		b := env.exportBundle(`{"items":[{"type":"workflow","id":"wf-child"}]}`)
		b.Assets.Workflows[0].Preview = &p
		return resealBundle(t, b)
	}
	for name, p := range map[string]domain.PreviewContract{
		"unsupported CLI": {Enabled: true, Kind: "static", ExecutorID: "nope"},
		"source path":     {Enabled: true, Kind: "static", SourcePath: "../../etc"},
	} {
		b := withPreview(p)
		before := catalogRowCounts(t, env.s)
		plan := decodePlan(t, env.post("owner", "/api/bundles/import/preview", importBody(t, b, target, rename, nil)))
		if wf := bundlePlanItem(t, plan, domain.BundleAssetWorkflow, "wf-child"); plan.OK || wf.Status != domain.BundleImportInvalid {
			t.Fatalf("%s: ok=%v %+v", name, plan.OK, wf)
		}
		if w := env.post("owner", "/api/bundles/import", importBody(t, b, target, rename, nil)); w.Code != http.StatusConflict {
			t.Fatalf("%s commit: %d %s", name, w.Code, w.Body.String())
		}
		if after := catalogRowCounts(t, env.s); !mapsEqual(before, after) {
			t.Fatalf("%s: rows changed %v -> %v", name, before, after)
		}
	}
	b := withPreview(domain.PreviewContract{Enabled: true, Kind: "static"})
	all := map[string]domain.BundleImportDecision{
		"workflow/wf-child": {Action: domain.BundleActionRename, NewID: "wf-child-b"},
		"agent/agent-dev":   {Action: domain.BundleActionRename, NewID: "agent-dev-b"},
		"rule/rule-style":   {Action: domain.BundleActionRename, NewID: "rule-style-b"},
		"skill/skill-tool":  {Action: domain.BundleActionRename, NewID: "skill-tool-b"},
	}
	w := env.post("owner", "/api/bundles/import", importBody(t, b, target, all, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("valid preview: %d %s", w.Code, w.Body.String())
	}
	var row struct{ Payload []byte }
	if err := env.s.DB.Table("workflows").Select("payload").Where("id = ?", "wf-child-b").Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	var stored domain.WorkflowDefinition
	if err := json.Unmarshal(row.Payload, &stored); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, n := range stored.Nodes {
		found = found || domain.IsPreviewBuildNode(n.ID)
	}
	if !found {
		t.Fatalf("stored LOOP has no preview build node: %+v", stored.Nodes)
	}
}
