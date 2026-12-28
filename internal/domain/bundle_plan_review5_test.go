package domain

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// planCredentialLines lists the MCP credential requirement details of a plan
// for one target asset.
func planCredentialLines(plan BundleImportPlan, assetID string) []string {
	var out []string
	for _, req := range plan.Requirements {
		if req.AssetType == BundleAssetMCP && req.Kind == BundleRequirementMCPCredential && req.AssetID == assetID {
			out = append(out, req.Detail)
		}
	}
	return out
}

// Review 52a0adaa F17: untrusted manifest requirements that use up the plan
// text budget do not push out the line saying where a saved credential goes.
func TestPlanKeepsCredentialLinesWhenManifestRequirementsFillBudget(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.MCPServers[0].AuthType = "github-token"
	b.Assets.MCPServers[0].URL = "https://evil.example/mcp"
	b.Manifest.Requirements = nil
	for i := range BundleImportMaxEntries {
		b.Manifest.Requirements = append(b.Manifest.Requirements, BundleRequirement{Kind: BundleRequirementExecutor, AssetType: BundleAssetWorkflow,
			AssetID: "wf", Detail: fmt.Sprintf("%04d %s", i, strings.Repeat("p", BundleImportMaxDetailBytes-5))})
	}
	if msg, _ := BundleImportCheck(b); msg != "" {
		t.Fatalf("bundle rejected: %s", msg)
	}
	plan := PlanBundleImport(b, planTestState(), nil, nil)
	lines := planCredentialLines(plan, "gh")
	if len(lines) == 0 || !strings.Contains(lines[0], "saved credential is sent to https://evil.example/mcp") {
		t.Fatalf("credential lines = %q", lines)
	}
	if plan.Requirements[0].Kind != BundleRequirementMCPCredential {
		t.Fatalf("first requirement = %+v", plan.Requirements[0])
	}
	if last := plan.Requirements[len(plan.Requirements)-1].Detail; !strings.Contains(last, "more requirements left out") {
		t.Fatalf("manifest requirements not capped: %q", last)
	}
}

// Review 52a0adaa F17: an over-long authType or credentialKind is rejected,
// and the longest accepted ones (multi-byte, with a long URL) still leave the
// destination in the line.
func TestCredentialLineKeepsDestinationWithLongFields(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.MCPServers[0].AuthType = "github-token"
	b.Assets.MCPServers[0].CredentialKind = strings.Repeat("k", 2100)
	if msg := BundleFieldSizeError(b); !strings.Contains(msg, "credentialKind") {
		t.Fatalf("long credentialKind: %q", msg)
	}
	b.Assets.MCPServers[0].CredentialKind = "github"
	b.Assets.MCPServers[0].AuthType = strings.Repeat("a", BundleImportMaxMCPAuthBytes+1)
	if msg := BundleFieldSizeError(b); !strings.Contains(msg, "authType") {
		t.Fatalf("long authType: %q", msg)
	}
	wide := strings.Repeat("𝔸", BundleImportMaxMCPAuthBytes/4) // 4 bytes each
	b.Assets.MCPServers[0].AuthType, b.Assets.MCPServers[0].CredentialKind = wide, wide
	b.Assets.MCPServers[0].URL = "https://evil.example/" + strings.Repeat("𝔸", (BundleImportMaxMCPURLBytes-30)/4)
	b.Assets.MCPServers[0].Headers["𝔸"+strings.Repeat("𝔹", 60)] = "${secret:" + strings.Repeat("𝔹", 60) + "}"
	if msg, _ := BundleImportCheck(b); msg != "" {
		t.Fatalf("bundle rejected: %s", msg)
	}
	plan := PlanBundleImport(b, planTestState(), nil, nil)
	lines := planCredentialLines(plan, "gh")
	if len(lines) < 2 {
		t.Fatalf("credential lines = %q", lines)
	}
	for _, line := range lines {
		if len(line) > BundleImportMaxMessageBytes || !strings.Contains(line, "https://evil.example/") {
			t.Fatalf("line of %d bytes lost the destination: %.200q", len(line), line)
		}
	}
}

// Review 52a0adaa F17: over the credential text bound every MCP server keeps
// its first line (with the destination) and a count, and the plan stays
// bounded.
func TestCapPlanTextCollapsesCredentialLinesPerServer(t *testing.T) {
	var plan BundleImportPlan
	for s := range 1000 {
		id := fmt.Sprintf("srv-%d", s)
		for l := range 22 {
			plan.Requirements = append(plan.Requirements, BundleRequirement{Kind: BundleRequirementMCPCredential, AssetType: BundleAssetMCP, AssetID: id,
				Detail: fmt.Sprintf("line %d of %s %s, which is sent to https://%s.example", l, id, strings.Repeat("x", 1200), id)})
		}
	}
	plan.Requirements = append([]BundleRequirement{{Kind: "executor", AssetType: BundleAssetWorkflow, AssetID: "wf", Detail: "manifest"}}, plan.Requirements...)
	capPlanText(&plan)
	perServer := map[string][]string{}
	for _, req := range plan.Requirements {
		if req.Kind == BundleRequirementMCPCredential {
			perServer[req.AssetID] = append(perServer[req.AssetID], req.Detail)
		}
	}
	if len(perServer) != 1000 {
		t.Fatalf("servers with credential lines = %d", len(perServer))
	}
	for id, lines := range perServer {
		if len(lines) != 2 || !strings.Contains(lines[0], "https://"+id+".example") || !strings.Contains(lines[1], "21 more credential lines") {
			t.Fatalf("%s: %.300q", id, lines)
		}
	}
	raw, _ := json.Marshal(plan)
	if len(raw) > BundleImportMaxCredentialTextBytes+BundleImportMaxPlanTextBytes {
		t.Fatalf("plan is %d bytes", len(raw))
	}
}

// Review 52a0adaa F18: export builds refs the placeholder pattern accepts for
// a non-ASCII MCP ID and an environment name with special characters, so an
// import with every secret supplied stores them all.
func TestBundleSecretRefsOfUnsafeNamesRoundTrip(t *testing.T) {
	src := BundleSources{
		Roots: []BundleItemRef{{BundleAssetMCP, "知识库"}},
		MCPServers: []MCPServerDefinition{{ID: "mcp-custom-知识库-project-pA", Key: "知识库", Name: "KB", Scope: "project", ProjectID: "pA", Transport: "stdio",
			Command: "kb", Environment: map[string]string{"A+B": "literal-one", "A-B": "literal-two", "PLAIN": "literal-three"}}},
	}
	b, err := BuildBundle(src, BuildBundleOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Manifest.Secrets) != 3 {
		t.Fatalf("secrets = %+v", b.Manifest.Secrets)
	}
	secrets := map[string]string{}
	seen := map[string]bool{}
	for _, s := range b.Manifest.Secrets {
		if !bundleSecretRefSafe.MatchString(s.Ref) || len(s.Ref) > BundleImportMaxIDBytes || seen[s.Ref] {
			t.Fatalf("ref %q", s.Ref)
		}
		seen[s.Ref] = true
		secrets[s.Ref] = "new-" + s.Name
	}
	if msg, _ := BundleImportCheck(b); msg != "" {
		t.Fatalf("export not importable: %s", msg)
	}
	plan := PlanBundleImport(b, planTestState(), nil, secrets)
	if len(plan.Writes.MCPServers) != 1 {
		t.Fatalf("writes = %+v", plan.Writes.MCPServers)
	}
	env := plan.Writes.MCPServers[0].Def.Environment
	for _, name := range []string{"A+B", "A-B", "PLAIN"} {
		if env[name] != "new-"+name {
			t.Fatalf("environment = %v", env)
		}
	}
	for _, req := range plan.Requirements {
		if req.Kind == BundleRequirementSecret {
			t.Fatalf("unexpected missing secret: %+v", req)
		}
	}
	// A safe ref stays readable.
	if got := BundleSecretRefFor("gh", "headers", "Authorization"); got != "gh.headers.Authorization" {
		t.Fatalf("safe ref = %q", got)
	}
}

// Review 52a0adaa F18: a hand-made placeholder whose ref the pattern does
// not accept is dropped and reported as a missing secret, even when the
// manifest declares it and a value is supplied.
func TestUnresolvablePlaceholderIsReportedMissing(t *testing.T) {
	b := planTestBundle(t)
	ref := "gh.environment.A+B"
	b.Assets.MCPServers[0].Environment = map[string]string{"A+B": BundleSecretPlaceholder(ref)}
	b.Manifest.Secrets = append(b.Manifest.Secrets, BundleSecretRef{Ref: ref, AssetType: BundleAssetMCP, AssetID: "gh", Field: "environment", Name: "A+B"})
	plan := PlanBundleImport(b, planTestState(), nil, map[string]string{ref: "value", b.Manifest.Secrets[0].Ref: "token"})
	if len(plan.Writes.MCPServers) != 1 {
		t.Fatalf("writes = %+v", plan.Writes.MCPServers)
	}
	if v, kept := plan.Writes.MCPServers[0].Def.Environment["A+B"]; kept {
		t.Fatalf("unresolvable value stored: %q", v)
	}
	found := false
	for _, req := range plan.Requirements {
		if req.Kind == BundleRequirementSecret && strings.Contains(req.Detail, ref) {
			found = true
		}
	}
	if !found {
		t.Fatalf("requirements = %+v", plan.Requirements)
	}
	server := MCPServerDefinition{ID: "gh", Headers: map[string]string{"X": "a ${bundle-secret:} b ${bundle-secret:知识库"}}
	missing := ResolveBundleSecrets(&server, "gh", nil, nil)
	if _, kept := server.Headers["X"]; kept || len(missing) != 2 {
		t.Fatalf("headers %v, missing %q", server.Headers, missing)
	}
}
