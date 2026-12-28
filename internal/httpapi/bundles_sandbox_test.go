package httpapi

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

// Plan D4: sandbox profiles travel in bundles.

const sbDockerfile = "FROM alpine:3.20\nCOPY scripts/setup.sh /setup.sh\nRUN sh /setup.sh\n"

func (e *bundleTestEnv) putSandboxLOOP(sandbox domain.SandboxProfile, wfID, agentID string) {
	e.t.Helper()
	must := func(err error) {
		e.t.Helper()
		if err != nil {
			e.t.Fatal(err)
		}
	}
	must(e.s.PutSandbox(sandbox))
	must(e.s.PutAgent(domain.AgentDefinition{ID: agentID, Name: agentID, ProjectID: sandbox.ProjectID, ExecutorID: "mock", Prompt: "Do the step."}))
	must(e.s.PutWorkflow(domain.WorkflowDefinition{ID: wfID, Name: wfID, ProjectID: sandbox.ProjectID, SandboxProfileID: sandbox.ID,
		Nodes: []domain.WorkflowNode{{ID: "dev", Name: "Dev", Type: "agent", AgentID: agentID, MaxAttempts: 1}}}))
}

func decodeBundle(t *testing.T, raw []byte) domain.Bundle {
	t.Helper()
	var b domain.Bundle
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatal(err)
	}
	if err := domain.VerifyBundle(b); err != nil {
		t.Fatalf("verify: %v", err)
	}
	return b
}

func hasRequirement(reqs []domain.BundleRequirement, kind, assetType, assetID string) bool {
	return slices.ContainsFunc(reqs, func(r domain.BundleRequirement) bool {
		return r.Kind == kind && r.AssetType == assetType && r.AssetID == assetID
	})
}

// AC1, AC3, AC6: a LOOP exported with includeSandbox brings its docker
// sandbox (Dockerfile and build-context files verbatim, environment as
// placeholders) and imports into an empty project with no target sandbox
// chosen; the LOOP then uses the imported sandbox.
func TestBundleSandboxDockerRoundTripWithLOOP(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-sb-b")
	files := map[string]string{"scripts/setup.sh": "echo setup\n"}
	env.putSandboxLOOP(domain.SandboxProfile{ID: "sb-docker", Name: "Docker build", ProjectID: "proj-confidential", Driver: domain.SandboxDriverDocker,
		Dockerfile: &domain.SandboxDockerfile{Content: sbDockerfile, Files: files}, Environment: map[string]string{"EXTRA_PATH": "/opt/source-only"},
		MemoryMiB: 512}, "wf-sb", "sb-agent")

	// Without includeSandbox the LOOP keeps a sandbox requirement.
	w := env.export("owner", `{"items":[{"type":"workflow","id":"wf-sb"}]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("export: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), `"sandboxes"`) {
		t.Fatal("a bundle without sandboxes must not carry the sandboxes key")
	}
	plain := decodeBundle(t, w.Body.Bytes())
	if !hasRequirement(plain.Manifest.Requirements, domain.BundleRequirementSandbox, domain.BundleAssetWorkflow, "wf-sb") || plain.Assets.Workflows[0].SandboxProfileID != "" {
		t.Fatalf("plain export = %+v %+v", plain.Manifest.Requirements, plain.Assets.Workflows[0])
	}

	w = env.export("owner", `{"items":[{"type":"workflow","id":"wf-sb"}],"includeSandbox":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("export with sandbox: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "/opt/source-only") {
		t.Fatal("the bundle carries a real sandbox environment value")
	}
	b := decodeBundle(t, w.Body.Bytes())
	if len(b.Assets.Sandboxes) != 1 {
		t.Fatalf("sandboxes = %+v", b.Assets.Sandboxes)
	}
	sb := b.Assets.Sandboxes[0]
	if sb.ID != "sb-docker" || sb.ProjectID != "" || sb.Shared || sb.DockerfileID != "" || sb.Dockerfile == nil ||
		sb.Dockerfile.Content != sbDockerfile || sb.Dockerfile.Files["scripts/setup.sh"] != files["scripts/setup.sh"] {
		t.Fatalf("sandbox asset = %+v", sb)
	}
	const ref = "sandbox.sb-docker.environment.EXTRA_PATH"
	if sb.Environment["EXTRA_PATH"] != domain.BundleSecretPlaceholder(ref) ||
		!slices.ContainsFunc(b.Manifest.Secrets, func(s domain.BundleSecretRef) bool {
			return s.Ref == ref && s.AssetType == domain.BundleAssetSandbox && s.Field == "environment"
		}) {
		t.Fatalf("environment = %+v secrets = %+v", sb.Environment, b.Manifest.Secrets)
	}
	if b.Assets.Workflows[0].SandboxProfileID != "sb-docker" || hasRequirement(b.Manifest.Requirements, domain.BundleRequirementSandbox, domain.BundleAssetWorkflow, "wf-sb") {
		t.Fatalf("LOOP = %+v requirements = %+v", b.Assets.Workflows[0], b.Manifest.Requirements)
	}
	if !hasRequirement(b.Manifest.Requirements, domain.BundleRequirementSandbox, domain.BundleAssetSandbox, "sb-docker") {
		t.Fatalf("resource limits requirement missing: %+v", b.Manifest.Requirements)
	}
	for _, a := range b.Manifest.Assets {
		if a.Type == domain.BundleAssetWorkflow && !slices.Contains(a.DependsOn, domain.BundleDependency{Type: domain.BundleAssetSandbox, ID: "sb-docker"}) {
			t.Fatalf("LOOP dependsOn = %+v", a.DependsOn)
		}
	}

	// IDs are global, so the assets are renamed into project B; no target
	// sandbox is chosen: the LOOP uses the bundled one.
	decisions := map[string]domain.BundleImportDecision{
		"workflow/wf-sb":    {Action: domain.BundleActionRename, NewID: "wf-sb-b"},
		"agent/sb-agent":    {Action: domain.BundleActionRename, NewID: "sb-agent-b"},
		"sandbox/sb-docker": {Action: domain.BundleActionRename, NewID: "sb-docker-b"},
	}
	body := importBody(t, b, domain.BundleImportTarget{ProjectID: "proj-sb-b"}, decisions, map[string]string{ref: "/opt/target"})
	plan := decodePlan(t, env.post("owner", "/api/bundles/import/preview", body))
	if !plan.OK {
		t.Fatalf("preview = %+v", plan.Items)
	}
	w = env.post("owner", "/api/bundles/import", body)
	if w.Code != http.StatusOK {
		t.Fatalf("import: %d %s", w.Code, w.Body.String())
	}
	got, ok := env.s.Sandbox("sb-docker-b")
	if !ok || got.ProjectID != "proj-sb-b" || got.Shared || got.Dockerfile == nil || got.Dockerfile.Content != sbDockerfile ||
		got.Dockerfile.Files["scripts/setup.sh"] != files["scripts/setup.sh"] || got.Environment["EXTRA_PATH"] != "/opt/target" || got.MemoryMiB != 512 {
		t.Fatalf("imported sandbox = %+v", got)
	}
	if err := domain.ValidateSandboxAssets(got); err != nil {
		t.Fatal(err)
	}
	wf, ok := env.s.Workflow("wf-sb-b")
	if !ok || wf.ProjectID != "proj-sb-b" || wf.SandboxProfileID != "sb-docker-b" || wf.AutoSelectSandbox {
		t.Fatalf("imported LOOP = %+v", wf)
	}
	// The source sandbox is untouched.
	if src, _ := env.s.Sandbox("sb-docker"); src.ProjectID != "proj-confidential" || src.Environment["EXTRA_PATH"] != "/opt/source-only" {
		t.Fatalf("source sandbox = %+v", src)
	}
}

// AC2: a native sandbox exports its environment as placeholders only; a
// secret not provided on import drops the key and is listed as a requirement.
func TestBundleSandboxNativeEnvironmentPlaceholders(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-sb-n")
	const value = "native-real-value-42"
	if err := env.s.PutSandbox(domain.SandboxProfile{ID: "sb-native", Name: "Native", ProjectID: "proj-confidential", Driver: domain.SandboxDriverNative,
		Environment: map[string]string{"TOKEN": value, "REF": "${secret:PLATFORM_TOKEN}", "EMPTY": ""}}); err != nil {
		t.Fatal(err)
	}
	w := env.export("owner", `{"items":[{"type":"sandbox","id":"sb-native"}]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("export: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), value) {
		t.Fatal("the bundle carries the native environment value")
	}
	b := decodeBundle(t, w.Body.Bytes())
	sb := b.Assets.Sandboxes[0]
	if sb.Dockerfile != nil || sb.Environment["TOKEN"] != domain.BundleSecretPlaceholder("sandbox.sb-native.environment.TOKEN") ||
		sb.Environment["REF"] != "${secret:PLATFORM_TOKEN}" || len(b.Manifest.Secrets) != 1 || !b.Manifest.Assets[0].Root {
		t.Fatalf("native asset = %+v secrets = %+v", sb, b.Manifest.Secrets)
	}

	decisions := map[string]domain.BundleImportDecision{"sandbox/sb-native": {Action: domain.BundleActionRename, NewID: "sb-native-n"}}
	w = env.post("owner", "/api/bundles/import", importBody(t, b, domain.BundleImportTarget{ProjectID: "proj-sb-n"}, decisions, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("import: %d %s", w.Code, w.Body.String())
	}
	var result domain.BundleImportResult
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !hasRequirement(result.Requirements, domain.BundleRequirementSecret, domain.BundleAssetSandbox, "sb-native-n") {
		t.Fatalf("requirements = %+v", result.Requirements)
	}
	got, _ := env.s.Sandbox("sb-native-n")
	if _, kept := got.Environment["TOKEN"]; kept || got.Environment["REF"] != "${secret:PLATFORM_TOKEN}" || got.ProjectID != "proj-sb-n" {
		t.Fatalf("imported native sandbox = %+v", got)
	}
	for k, v := range got.Environment {
		if strings.Contains(v, "bundle-secret") {
			t.Fatalf("placeholder stored in %s", k)
		}
	}
}

// AC4: a literal secret in the Dockerfile or a build-context file fails the
// export with its location; an oversized Dockerfile fails with a limit error.
func TestBundleSandboxExportSecretAndLimit(t *testing.T) {
	env := newBundleTestEnv(t)
	if err := env.s.PutSandbox(domain.SandboxProfile{ID: "sb-leak", Name: "Leak", ProjectID: "proj-confidential", Driver: domain.SandboxDriverDocker,
		Dockerfile: &domain.SandboxDockerfile{Content: "FROM alpine\nENV GH=ghp_" + strings.Repeat("a", 30) + "\n",
			Files: map[string]string{"conf/app.env": "password=hunter2secret9"}}}); err != nil {
		t.Fatal(err)
	}
	w := env.export("owner", `{"items":[{"type":"sandbox","id":"sb-leak"}]}`)
	be := decodeBundleError(t, w)
	if w.Code != http.StatusUnprocessableEntity || be.Code != domain.BundleErrSecretDetected {
		t.Fatalf("leak: %d %s", w.Code, w.Body.String())
	}
	fields := map[string]bool{}
	for _, f := range be.Findings {
		if f.AssetType != domain.BundleAssetSandbox || f.AssetID != "sb-leak" {
			t.Fatalf("finding = %+v", f)
		}
		fields[f.Field] = true
	}
	if !fields["dockerfile.content"] || !fields["dockerfile.files.conf/app.env"] {
		t.Fatalf("findings = %+v", be.Findings)
	}

	if err := env.s.PutSandbox(domain.SandboxProfile{ID: "sb-huge", Name: "Huge", ProjectID: "proj-confidential", Driver: domain.SandboxDriverDocker,
		Dockerfile: &domain.SandboxDockerfile{Content: "FROM alpine\n#" + strings.Repeat("x", domain.BundleSandboxMaxFileBytes)}}); err != nil {
		t.Fatal(err)
	}
	// A sandbox over its size bounds gets its own code naming the sandbox,
	// the file and the limit, so the page can say it in its language.
	w = env.export("owner", `{"items":[{"type":"sandbox","id":"sb-huge"}]}`)
	be = decodeBundleError(t, w)
	if w.Code != http.StatusRequestEntityTooLarge || be.Code != domain.BundleErrSandboxTooLarge ||
		be.SandboxLimit == nil || *be.SandboxLimit != (domain.BundleSandboxLimit{SandboxID: "sb-huge", Kind: domain.BundleSandboxLimitDockerfile, Limit: domain.BundleSandboxMaxFileBytes}) {
		t.Fatalf("huge: %d %s", w.Code, w.Body.String())
	}
	if err := env.s.PutSandbox(domain.SandboxProfile{ID: "sb-bigfile", Name: "Big file", ProjectID: "proj-confidential", Driver: domain.SandboxDriverDocker,
		Dockerfile: &domain.SandboxDockerfile{Content: "FROM alpine\n", Files: map[string]string{"data/big.txt": strings.Repeat("x", domain.BundleSandboxMaxFileBytes+1)}}}); err != nil {
		t.Fatal(err)
	}
	w = env.export("owner", `{"items":[{"type":"sandbox","id":"sb-bigfile"}]}`)
	be = decodeBundleError(t, w)
	if w.Code != http.StatusRequestEntityTooLarge || be.Code != domain.BundleErrSandboxTooLarge ||
		be.SandboxLimit == nil || *be.SandboxLimit != (domain.BundleSandboxLimit{SandboxID: "sb-bigfile", Kind: domain.BundleSandboxLimitFile, Path: "data/big.txt", Limit: domain.BundleSandboxMaxFileBytes}) {
		t.Fatalf("big file: %d %s", w.Code, w.Body.String())
	}
}

// The platform default sandbox never travels: as a root it is refused, as a
// LOOP's sandbox it stays a requirement. A sandbox the caller cannot read is
// refused as a root.
func TestBundleSandboxDefaultAndAccess(t *testing.T) {
	env := newBundleTestEnv(t)
	w := env.export("owner", `{"items":[{"type":"sandbox","id":"`+repo.DefaultSandboxProfileID+`"}]}`)
	if w.Code != http.StatusBadRequest || decodeBundleError(t, w).Code != domain.BundleErrInvalidRequest {
		t.Fatalf("default root: %d %s", w.Code, w.Body.String())
	}
	// wf-main uses the platform default sandbox.
	b := env.exportBundle(`{"items":[{"type":"workflow","id":"wf-main"}],"includeSandbox":true,"includeDependencies":false}`)
	if len(b.Assets.Sandboxes) != 0 || !hasRequirement(b.Manifest.Requirements, domain.BundleRequirementSandbox, domain.BundleAssetWorkflow, "wf-main") {
		t.Fatalf("default sandbox exported: %+v %+v", b.Assets.Sandboxes, b.Manifest.Requirements)
	}
	if err := env.s.PutSandbox(domain.SandboxProfile{ID: "sb-private", Name: "Private", ProjectID: "proj-confidential", Driver: domain.SandboxDriverNative}); err != nil {
		t.Fatal(err)
	}
	if w = env.export("outsider", `{"items":[{"type":"sandbox","id":"sb-private"}]}`); w.Code != http.StatusForbidden {
		t.Fatalf("outsider: %d %s", w.Code, w.Body.String())
	}
}

// AC5: import into the source project: the sandbox conflicts; overwrite
// replaces it, skip points the LOOP at the stored one, a reserved ID cannot be
// created, and a read-only member cannot import.
func TestBundleSandboxImportDecisions(t *testing.T) {
	env := newBundleTestEnv(t)
	env.putSandboxLOOP(domain.SandboxProfile{ID: "sb-dec", Name: "Decide", ProjectID: "proj-confidential", Driver: domain.SandboxDriverDocker,
		Dockerfile: &domain.SandboxDockerfile{Content: sbDockerfile}}, "wf-dec", "dec-agent")
	b := env.exportBundle(`{"items":[{"type":"workflow","id":"wf-dec"}],"includeSandbox":true}`)
	target := domain.BundleImportTarget{ProjectID: "proj-confidential"}
	status := func(plan domain.BundleImportPlan, typ, id string) domain.BundleImportItem {
		for _, it := range plan.Items {
			if it.Type == typ && it.ID == id {
				return it
			}
		}
		t.Fatalf("no item %s/%s in %+v", typ, id, plan.Items)
		return domain.BundleImportItem{}
	}
	plan := decodePlan(t, env.post("owner", "/api/bundles/import/preview", importBody(t, b, target, nil, nil)))
	if plan.OK || status(plan, "sandbox", "sb-dec").Status != domain.BundleImportConflict {
		t.Fatalf("conflict plan = %+v", plan.Items)
	}

	// Overwrite the sandbox and the LOOP; the role is skipped.
	changed := b
	changed.Assets.Sandboxes = slices.Clone(b.Assets.Sandboxes)
	sb := changed.Assets.Sandboxes[0]
	sb.Dockerfile = &domain.SandboxDockerfile{Content: sbDockerfile + "RUN echo v2\n"}
	changed.Assets.Sandboxes[0] = sb
	rehash(t, &changed)
	decisions := map[string]domain.BundleImportDecision{
		"sandbox/sb-dec":  {Action: domain.BundleActionOverwrite},
		"workflow/wf-dec": {Action: domain.BundleActionOverwrite},
		"agent/dec-agent": {Action: domain.BundleActionSkip},
	}
	body := importBody(t, changed, target, decisions, nil)
	if w := env.post("viewer", "/api/bundles/import", body); w.Code != http.StatusForbidden {
		t.Fatalf("viewer import: %d %s", w.Code, w.Body.String())
	}
	plan = decodePlan(t, env.post("owner", "/api/bundles/import/preview", body))
	if !plan.OK || status(plan, "sandbox", "sb-dec").Status != domain.BundleImportOverwrite {
		t.Fatalf("overwrite plan = %+v", plan.Items)
	}
	if w := env.post("owner", "/api/bundles/import", body); w.Code != http.StatusOK {
		t.Fatalf("overwrite: %d %s", w.Code, w.Body.String())
	}
	if got, _ := env.s.Sandbox("sb-dec"); got.Dockerfile == nil || !strings.Contains(got.Dockerfile.Content, "v2") || got.ProjectID != "proj-confidential" {
		t.Fatalf("overwritten sandbox = %+v", got)
	}

	// Skip the sandbox, rename the LOOP: the LOOP points at the stored one.
	decisions = map[string]domain.BundleImportDecision{
		"sandbox/sb-dec":  {Action: domain.BundleActionSkip},
		"workflow/wf-dec": {Action: domain.BundleActionRename, NewID: "wf-dec-2"},
		"agent/dec-agent": {Action: domain.BundleActionSkip},
	}
	if w := env.post("owner", "/api/bundles/import", importBody(t, b, target, decisions, nil)); w.Code != http.StatusOK {
		t.Fatalf("skip: %d %s", w.Code, w.Body.String())
	}
	if wf, _ := env.s.Workflow("wf-dec-2"); wf.SandboxProfileID != "sb-dec" {
		t.Fatalf("LOOP after skip = %+v", wf)
	}

	// Renaming onto the platform default ID is reserved.
	decisions = map[string]domain.BundleImportDecision{
		"sandbox/sb-dec":  {Action: domain.BundleActionRename, NewID: repo.DefaultSandboxProfileID},
		"workflow/wf-dec": {Action: domain.BundleActionRename, NewID: "wf-dec-3"},
		"agent/dec-agent": {Action: domain.BundleActionSkip},
	}
	plan = decodePlan(t, env.post("owner", "/api/bundles/import/preview", importBody(t, b, target, decisions, nil)))
	if plan.OK || status(plan, "sandbox", "sb-dec").Status != domain.BundleImportReserved {
		t.Fatalf("reserved plan = %+v", plan.Items)
	}

	// A target sandbox chosen by the importer wins over the bundled one.
	decisions = map[string]domain.BundleImportDecision{
		"sandbox/sb-dec":  {Action: domain.BundleActionRename, NewID: "sb-dec-4"},
		"workflow/wf-dec": {Action: domain.BundleActionRename, NewID: "wf-dec-4"},
		"agent/dec-agent": {Action: domain.BundleActionSkip},
	}
	target.SandboxProfileID = repo.TestNativeSandboxID
	if w := env.post("owner", "/api/bundles/import", importBody(t, b, target, decisions, nil)); w.Code != http.StatusOK {
		t.Fatalf("chosen sandbox: %d %s", w.Code, w.Body.String())
	}
	if wf, _ := env.s.Workflow("wf-dec-4"); wf.SandboxProfileID != repo.TestNativeSandboxID {
		t.Fatalf("LOOP with chosen sandbox = %+v", wf)
	}
	if _, ok := env.s.Sandbox("sb-dec-4"); !ok {
		t.Fatal("the bundled sandbox is still imported")
	}
}

// rehash recomputes the asset and bundle checksums after a test edits a
// bundle.
func rehash(t *testing.T, b *domain.Bundle) {
	t.Helper()
	index := map[domain.BundleItemRef]any{}
	for _, v := range b.Assets.Sandboxes {
		index[domain.BundleItemRef{Type: domain.BundleAssetSandbox, ID: v.ID}] = v
	}
	b.Manifest.Assets = slices.Clone(b.Manifest.Assets)
	for i, a := range b.Manifest.Assets {
		if v, ok := index[domain.BundleItemRef{Type: a.Type, ID: a.ID}]; ok {
			sum, err := domain.BundleAssetSHA256(v)
			if err != nil {
				t.Fatal(err)
			}
			b.Manifest.Assets[i].SHA256 = sum
		}
	}
	sum, err := domain.BundleChecksum(*b)
	if err != nil {
		t.Fatal(err)
	}
	b.Checksum = sum
}

// F3, F4: a bundle mixing a LOOP with a bundled sandbox and one without
// imports with keepBundledSandbox (the fallback only applies to the LOOP
// without one), and an unavailable target sandbox is refused even for the
// LOOP whose sandbox is in the bundle.
func TestBundleSandboxMixedLOOPsAndUnavailableTarget(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-sb-mix")
	env.putSandboxLOOP(domain.SandboxProfile{ID: "sb-mix", Name: "Native", ProjectID: "proj-confidential", Driver: domain.SandboxDriverNative}, "wf-mix", "mix-agent")
	if err := env.s.PutWorkflow(domain.WorkflowDefinition{ID: "wf-plain", Name: "wf-plain", ProjectID: "proj-confidential", AutoSelectSandbox: true,
		Nodes: []domain.WorkflowNode{{ID: "dev", Name: "Dev", Type: "agent", AgentID: "mix-agent", MaxAttempts: 1}}}); err != nil {
		t.Fatal(err)
	}
	w := env.export("owner", `{"items":[{"type":"workflow","id":"wf-mix"},{"type":"workflow","id":"wf-plain"}],"includeSandbox":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("export: %d %s", w.Code, w.Body.String())
	}
	b := decodeBundle(t, w.Body.Bytes())
	decisions := map[string]domain.BundleImportDecision{
		"workflow/wf-mix":   {Action: domain.BundleActionRename, NewID: "wf-mix-b"},
		"workflow/wf-plain": {Action: domain.BundleActionRename, NewID: "wf-plain-b"},
		"agent/mix-agent":   {Action: domain.BundleActionRename, NewID: "mix-agent-b"},
		"sandbox/sb-mix":    {Action: domain.BundleActionRename, NewID: "sb-mix-b"},
	}
	// Nothing chosen: the LOOP without a bundled sandbox is blocked.
	plan := decodePlan(t, env.post("owner", "/api/bundles/import/preview", importBody(t, b, domain.BundleImportTarget{ProjectID: "proj-sb-mix"}, decisions, nil)))
	if plan.OK {
		t.Fatalf("preview without a fallback = %+v", plan.Items)
	}
	// F4: an unavailable target sandbox is refused, also for the bundled LOOP.
	plan = decodePlan(t, env.post("owner", "/api/bundles/import/preview", importBody(t, b,
		domain.BundleImportTarget{ProjectID: "proj-sb-mix", SandboxProfileID: "does-not-exist", KeepBundledSandbox: true}, decisions, nil)))
	for _, item := range plan.Items {
		if item.Type == domain.BundleAssetWorkflow && item.Status != domain.BundleImportMissing {
			t.Fatalf("LOOP with an unavailable target sandbox = %+v", item)
		}
	}
	// F3: keepBundledSandbox with a fallback imports both LOOPs.
	body := importBody(t, b, domain.BundleImportTarget{ProjectID: "proj-sb-mix", AutoSelectSandbox: true, KeepBundledSandbox: true}, decisions, nil)
	if plan := decodePlan(t, env.post("owner", "/api/bundles/import/preview", body)); !plan.OK {
		t.Fatalf("preview = %+v", plan.Items)
	}
	if w := env.post("owner", "/api/bundles/import", body); w.Code != http.StatusOK {
		t.Fatalf("import: %d %s", w.Code, w.Body.String())
	}
	if wf, ok := env.s.Workflow("wf-mix-b"); !ok || wf.SandboxProfileID != "sb-mix-b" || wf.AutoSelectSandbox {
		t.Fatalf("bundled LOOP = %+v", wf)
	}
	if wf, ok := env.s.Workflow("wf-plain-b"); !ok || wf.SandboxProfileID != "" || !wf.AutoSelectSandbox {
		t.Fatalf("other LOOP = %+v", wf)
	}
}

// A credential in Docker's legacy "ENV NAME value" form is a secret too; a
// $ reference is not.
func TestBundleSandboxExportSpaceSeparatedEnvSecret(t *testing.T) {
	env := newBundleTestEnv(t)
	if err := env.s.PutSandbox(domain.SandboxProfile{ID: "sb-env-leak", Name: "Leak", ProjectID: "proj-confidential", Driver: domain.SandboxDriverDocker,
		Dockerfile: &domain.SandboxDockerfile{Content: "FROM alpine\nENV API_TOKEN 9f8e7d6c5b4a3210\n"}}); err != nil {
		t.Fatal(err)
	}
	w := env.export("owner", `{"items":[{"type":"sandbox","id":"sb-env-leak"}]}`)
	be := decodeBundleError(t, w)
	if w.Code != http.StatusUnprocessableEntity || be.Code != domain.BundleErrSecretDetected || len(be.Findings) != 1 ||
		be.Findings[0].Field != "dockerfile.content" || be.Findings[0].Line != 2 {
		t.Fatalf("ENV NAME value: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "9f8e7d6c5b4a3210") {
		t.Fatal("the secret must not be echoed")
	}
	if err := env.s.PutSandbox(domain.SandboxProfile{ID: "sb-env-ref", Name: "Ref", ProjectID: "proj-confidential", Driver: domain.SandboxDriverDocker,
		Dockerfile: &domain.SandboxDockerfile{Content: "FROM alpine\nARG API_TOKEN\nENV API_TOKEN $API_TOKEN\nenv DB_PASSWORD ${DB_PASSWORD}\n"}}); err != nil {
		t.Fatal(err)
	}
	if w := env.export("owner", `{"items":[{"type":"sandbox","id":"sb-env-ref"}]}`); w.Code != http.StatusOK {
		t.Fatalf("ENV NAME $REF: %d %s", w.Code, w.Body.String())
	}
}

// The Dockerfile bounds are checked before the bundle is built: an oversized
// sandbox is refused as too large without being secret-scanned.
func TestBundleSandboxExportSizeCheckedBeforeBuild(t *testing.T) {
	env := newBundleTestEnv(t)
	if err := env.s.PutSandbox(domain.SandboxProfile{ID: "sb-huge-leak", Name: "Huge", ProjectID: "proj-confidential", Driver: domain.SandboxDriverDocker,
		Dockerfile: &domain.SandboxDockerfile{Content: "FROM alpine\nENV GH=ghp_" + strings.Repeat("a", 30) + "\n#" + strings.Repeat("x", domain.BundleSandboxMaxFileBytes)}}); err != nil {
		t.Fatal(err)
	}
	w := env.export("owner", `{"items":[{"type":"sandbox","id":"sb-huge-leak"}]}`)
	be := decodeBundleError(t, w)
	if w.Code != http.StatusRequestEntityTooLarge || be.Code != domain.BundleErrSandboxTooLarge || be.SandboxLimit == nil ||
		*be.SandboxLimit != (domain.BundleSandboxLimit{SandboxID: "sb-huge-leak", Kind: domain.BundleSandboxLimitDockerfile, Limit: domain.BundleSandboxMaxFileBytes}) {
		t.Fatalf("huge with secret: %d %s", w.Code, w.Body.String())
	}
}

// Overwriting a shared sandbox as unshared is blocked while a shared LOOP
// uses it.
func TestBundleSandboxImportUnshareGuard(t *testing.T) {
	env := newBundleTestEnv(t)
	if err := env.s.PutSandbox(domain.SandboxProfile{ID: "sb-shared", Name: "Shared", ProjectID: "proj-confidential", Shared: true, Driver: domain.SandboxDriverNative}); err != nil {
		t.Fatal(err)
	}
	b := env.exportBundle(`{"items":[{"type":"sandbox","id":"sb-shared"}]}`)
	wf := domain.WorkflowDefinition{ID: "wf-shared-sb", Name: "Shared", ProjectID: "proj-confidential", Shared: true, SandboxProfileID: "sb-shared",
		Nodes: []domain.WorkflowNode{{ID: "dev", Name: "Dev", Type: "agent", AgentID: "agent-dev", MaxAttempts: 1}}}
	if err := env.s.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	decisions := map[string]domain.BundleImportDecision{"sandbox/sb-shared": {Action: domain.BundleActionOverwrite}}
	target := domain.BundleImportTarget{ProjectID: "proj-confidential"}
	w := env.post("owner", "/api/bundles/import", importBody(t, b, target, decisions, nil))
	if w.Code != http.StatusConflict {
		t.Fatalf("unsharing a sandbox used by a shared LOOP: %d %s", w.Code, w.Body.String())
	}
	item := bundlePlanItem(t, decodeBlockedPlan(t, w), domain.BundleAssetSandbox, "sb-shared")
	if item.Status != domain.BundleImportForbidden || !strings.Contains(strings.Join(item.Reasons, " "), "shared LOOP") {
		t.Fatalf("plan item = %+v", item)
	}
	if stored, _ := env.s.Sandbox("sb-shared"); !stored.Shared {
		t.Fatal("the sandbox must stay shared")
	}
	target.Shared = true
	if w := env.post("owner", "/api/bundles/import", importBody(t, b, target, decisions, nil)); w.Code != http.StatusOK {
		t.Fatalf("shared overwrite: %d %s", w.Code, w.Body.String())
	}
}
