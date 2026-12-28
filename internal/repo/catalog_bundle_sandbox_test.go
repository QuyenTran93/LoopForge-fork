package repo

import (
	"errors"
	"testing"

	"agentflow/internal/domain"
)

// Plan D4: sandboxes in the closure and in the import transaction.

func TestBundleClosureIncludeSandbox(t *testing.T) {
	s := importTestStore(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.PutProject(domain.Project{ID: "pA", Name: "A"}))
	must(s.PutSandbox(domain.SandboxProfile{ID: "SB-A", Name: "A", ProjectID: "pA", Driver: domain.SandboxDriverNative}))
	must(s.PutSandbox(domain.SandboxProfile{ID: "sb-b", Name: "B", ProjectID: "pB", Driver: domain.SandboxDriverNative}))
	must(s.PutAgent(domain.AgentDefinition{ID: "a1", Name: "Dev", ProjectID: "pA", ExecutorID: "mock", Prompt: "x"}))
	node := []domain.WorkflowNode{{ID: "dev", Name: "Dev", Type: "agent", AgentID: "a1", MaxAttempts: 1}}
	must(s.PutWorkflow(domain.WorkflowDefinition{ID: "wf-a", Name: "A", ProjectID: "pA", SandboxProfileID: "SB-A", Nodes: node}))
	must(s.PutWorkflow(domain.WorkflowDefinition{ID: "wf-default", Name: "D", ProjectID: "pA", SandboxProfileID: DefaultSandboxProfileID, Nodes: node}))
	// A LOOP whose stored sandbox another project owns (not shared): not visible.
	wf := domain.WorkflowDefinition{ID: "wf-foreign", Name: "F", ProjectID: "pA", SandboxProfileID: "sb-b", Nodes: node}
	must(upsert(s.DB, "workflows", map[string]any{"id": wf.ID, "name": wf.Name, "payload": mustJSON(wf)}))

	roots := []domain.BundleItemRef{{Type: domain.BundleAssetWorkflow, ID: "wf-a"}, {Type: domain.BundleAssetWorkflow, ID: "wf-default"}, {Type: domain.BundleAssetWorkflow, ID: "wf-foreign"}}
	src, err := s.BundleClosure(roots, BundleClosureOptions{})
	must(err)
	if len(src.Sandboxes) != 0 {
		t.Fatalf("sandboxes without includeSandbox = %+v", src.Sandboxes)
	}
	src, err = s.BundleClosure(roots, BundleClosureOptions{IncludeSandbox: true})
	must(err)
	if len(src.Sandboxes) != 1 || src.Sandboxes[0].ID != "SB-A" {
		t.Fatalf("sandboxes = %+v", src.Sandboxes)
	}
	dep := domain.BundleDependency{Type: domain.BundleAssetSandbox, ID: "SB-A"}
	if deps := src.DependsOn[roots[0]]; len(deps) != 2 || deps[1] != dep {
		t.Fatalf("wf-a dependsOn = %+v", deps)
	}
	// The caller cannot read it: left out.
	src, err = s.BundleClosure(roots[:1], BundleClosureOptions{IncludeSandbox: true, SandboxVisible: func(domain.SandboxProfile) bool { return false }})
	must(err)
	if len(src.Sandboxes) != 0 {
		t.Fatalf("invisible sandbox included: %+v", src.Sandboxes)
	}
	// The platform default cannot be a root.
	_, err = s.BundleClosure([]domain.BundleItemRef{{Type: domain.BundleAssetSandbox, ID: DefaultSandboxProfileID}}, BundleClosureOptions{})
	var be *domain.BundleError
	if !errors.As(err, &be) || be.Code != domain.BundleErrInvalidRequest {
		t.Fatalf("default root = %v", err)
	}
	b, err := domain.BuildBundle(mustClosure(t, s, roots, BundleClosureOptions{IncludeSandbox: true}), domain.BuildBundleOptions{})
	must(err)
	for _, w := range b.Assets.Workflows {
		want := map[string]string{"wf-a": "SB-A"}[w.ID]
		if w.SandboxProfileID != want {
			t.Fatalf("LOOP %s sandbox = %q, want %q", w.ID, w.SandboxProfileID, want)
		}
	}
}

func mustClosure(t *testing.T, s *Store, roots []domain.BundleItemRef, opts BundleClosureOptions) domain.BundleSources {
	t.Helper()
	src, err := s.BundleClosure(roots, opts)
	if err != nil {
		t.Fatal(err)
	}
	return src
}

func sandboxImportPlan(t *testing.T, s *Store, b domain.Bundle, decisions map[string]domain.BundleImportDecision) domain.BundleImportPlan {
	t.Helper()
	opts := BundleTargetOptions{ProjectID: "pB", MCPScope: domain.BundleMCPScopeProject}
	state := mustBundleTargetState(t, s, domain.BundleImportCandidates(b, decisions), opts)
	for ref, asset := range state.Existing {
		asset.Writable = true
		state.Existing[ref] = asset
	}
	return domain.PlanBundleImport(b, state, decisions, map[string]string{"sandbox.sb.environment.K": "v"})
}

// AC5: the sandbox is written in the import transaction before the LOOP that
// uses it, and a failure of the LOOP rolls the sandbox back.
func TestImportBundleSandboxAtomic(t *testing.T) {
	s := importTestStore(t)
	b := importTestBundle(t, func(src *domain.BundleSources) {
		src.Workflows[0].SandboxProfileID = "sb"
		src.Workflows[1].SandboxProfileID = "sb"
		src.Sandboxes = []domain.SandboxProfile{{ID: "sb", Name: "SB", Driver: domain.SandboxDriverDocker,
			Dockerfile: &domain.SandboxDockerfile{Content: "FROM alpine", Files: map[string]string{"a.sh": "echo"}}, Environment: map[string]string{"K": "x"}}}
	})
	plan := sandboxImportPlan(t, s, b, nil)
	if !plan.OK || len(plan.Writes.Sandboxes) != 1 {
		t.Fatalf("plan = %+v", plan.Items)
	}
	broken := plan.Writes
	broken.Workflows = append([]domain.BundleImportWrite[domain.WorkflowDefinition]{}, plan.Writes.Workflows...)
	broken.Workflows[len(broken.Workflows)-1].Def.Name = "" // fails the LOOP save check
	if _, err := s.ImportBundle(broken); err == nil {
		t.Fatal("broken import succeeded")
	}
	if _, ok := s.Sandbox("sb"); ok {
		t.Fatal("the sandbox was written although the LOOP failed")
	}
	result, err := s.ImportBundle(plan.Writes)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := s.Sandbox("sb")
	if !ok || got.ProjectID != "pB" || got.Environment["K"] != "v" || got.Dockerfile.Files["a.sh"] != "echo" {
		t.Fatalf("sandbox = %+v", got)
	}
	if wf, _ := s.Workflow("wf"); wf.SandboxProfileID != "sb" {
		t.Fatalf("LOOP = %+v", wf)
	}
	created := false
	for _, it := range result.Created {
		created = created || it.Type == domain.BundleAssetSandbox
	}
	if !created {
		t.Fatalf("result = %+v", result)
	}
	// A second import of the same bundle conflicts; an overwrite replaces
	// the sandbox, and a sandbox changed since the plan is a conflict.
	again := sandboxImportPlan(t, s, b, nil)
	if again.OK {
		t.Fatal("re-import without decisions is OK")
	}
	all := map[string]domain.BundleImportDecision{}
	for _, it := range again.Items {
		all[it.Type+"/"+it.ID] = domain.BundleImportDecision{Action: domain.BundleActionOverwrite}
	}
	over := sandboxImportPlan(t, s, b, all)
	if !over.OK {
		t.Fatalf("overwrite plan = %+v", over.Items)
	}
	changed := got
	changed.Name = "edited meanwhile"
	if err := s.PutSandbox(changed); err != nil {
		t.Fatal(err)
	}
	_, err = s.ImportBundle(over.Writes)
	var be *domain.BundleError
	if !errors.As(err, &be) || be.Code != domain.BundleErrConflict {
		t.Fatalf("stale overwrite = %v", err)
	}
	over = sandboxImportPlan(t, s, b, all)
	result, err = s.ImportBundle(over.Writes)
	if err != nil {
		t.Fatal(err)
	}
	if after, _ := s.Sandbox("sb"); after.Name != "SB" {
		t.Fatalf("overwritten sandbox = %+v", after)
	}
	overwritten := false
	for _, it := range result.Overwritten {
		overwritten = overwritten || (it.Type == domain.BundleAssetSandbox && it.RevisionID == "")
	}
	if !overwritten {
		t.Fatalf("result = %+v", result)
	}
}

// A failed read of a LOOP's sandbox fails the export instead of silently
// leaving the sandbox out; without includeSandbox (and no sandbox selected)
// the sandbox is not read at all. LOOPs sharing a sandbox bring it once.
func TestBundleClosureSandboxLookupFailsClosed(t *testing.T) {
	s := importTestStore(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.PutProject(domain.Project{ID: "pA", Name: "A"}))
	must(s.PutSandbox(domain.SandboxProfile{ID: "sb-ok", Name: "OK", ProjectID: "pA", Driver: domain.SandboxDriverNative}))
	must(s.PutAgent(domain.AgentDefinition{ID: "a1", Name: "Dev", ProjectID: "pA", ExecutorID: "mock", Prompt: "x"}))
	node := []domain.WorkflowNode{{ID: "dev", Name: "Dev", Type: "agent", AgentID: "a1", MaxAttempts: 1}}
	must(s.PutWorkflow(domain.WorkflowDefinition{ID: "wf-1", Name: "1", ProjectID: "pA", SandboxProfileID: "sb-ok", Nodes: node}))
	must(s.PutWorkflow(domain.WorkflowDefinition{ID: "wf-2", Name: "2", ProjectID: "pA", SandboxProfileID: "sb-ok", Nodes: node}))
	shared := []domain.BundleItemRef{{Type: domain.BundleAssetWorkflow, ID: "wf-1"}, {Type: domain.BundleAssetWorkflow, ID: "wf-2"}}
	src, err := s.BundleClosure(shared, BundleClosureOptions{IncludeSandbox: true})
	must(err)
	if len(src.Sandboxes) != 1 || src.Sandboxes[0].ID != "sb-ok" {
		t.Fatalf("shared sandbox = %+v", src.Sandboxes)
	}

	must(upsert(s.DB, "sandboxes", map[string]any{"id": "sb-bad", "name": "Bad", "payload": []byte("{not json")}))
	bad := domain.WorkflowDefinition{ID: "wf-bad", Name: "Bad", ProjectID: "pA", SandboxProfileID: "sb-bad", Nodes: node}
	must(upsert(s.DB, "workflows", map[string]any{"id": bad.ID, "name": bad.Name, "payload": mustJSON(bad)}))
	roots := []domain.BundleItemRef{{Type: domain.BundleAssetWorkflow, ID: "wf-bad"}}
	if _, err := s.BundleClosure(roots, BundleClosureOptions{IncludeSandbox: true}); err == nil {
		t.Fatal("corrupt LOOP sandbox exported without error")
	}
	if _, err := s.BundleClosure(roots, BundleClosureOptions{}); err != nil {
		t.Fatalf("without includeSandbox the sandbox is not read: %v", err)
	}
}
