package domain

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

// Review 52a0adaa F2: two distinct manifest entries that name one
// Bundle.Files key (an ID or path with "/") are rejected before any content
// is decoded.
func TestBundleManifestErrorRejectsSharedContentKey(t *testing.T) {
	b := planTestBundle(t)
	b.Manifest.Files = slices.Clone(b.Manifest.Files)
	b.Files = maps.Clone(b.Files)
	b.Assets.Skills = append(slices.Clone(b.Assets.Skills), SkillDefinition{ID: "s1/bin", Name: "Other"})
	f := b.Manifest.Files[0] // skill s1, path bin/tool
	if f.AssetID != "s1" || f.Path != "bin/tool" {
		t.Fatalf("fixture changed: %+v", f)
	}
	f.AssetID, f.Path = "s1/bin", "tool" // same key: skill/s1/bin/tool
	b.Manifest.Files = append(b.Manifest.Files, f)
	msg := BundleManifestError(b)
	if !strings.Contains(msg, "share the content key") {
		t.Fatalf("BundleManifestError = %q", msg)
	}
}

// Review 52a0adaa F10: ${secret:NAME} requirement lines are deduplicated per
// field, key and secret before their text is built, capped per server, and
// name a truncated destination; oversized MCP URLs and commands are rejected.
func TestPlanBundleImportBoundsMCPCredentialRequirements(t *testing.T) {
	b := planTestBundle(t)
	b.Manifest.Requirements = nil
	server := &b.Assets.MCPServers[0]
	server.URL = "https://gh.example/" + strings.Repeat("p", 1000)
	server.Headers = map[string]string{"X-Env": strings.Repeat("${secret:GH}", 1000)}
	var many strings.Builder
	for i := range BundleImportMaxMCPSecretLines + 5 {
		fmt.Fprintf(&many, "${secret:S%d}", i)
	}
	server.Environment = map[string]string{"ENV": many.String()}
	plan := PlanBundleImport(b, planTestState(), nil, nil)
	var details []string
	for _, req := range plan.Requirements {
		if req.Kind == BundleRequirementMCPCredential && req.AssetID == "gh" {
			details = append(details, req.Detail)
		}
	}
	joined := strings.Join(details, "\n")
	if strings.Count(joined, "saved secret GH") != 1 {
		t.Fatalf("GH listed %d times", strings.Count(joined, "saved secret GH"))
	}
	if len(details) != BundleImportMaxMCPSecretLines+1 || !strings.Contains(details[len(details)-1], "6 more saved secrets") {
		t.Fatalf("%d lines, last %q", len(details), details[len(details)-1])
	}
	for _, d := range details {
		if len(d) > 600 {
			t.Fatalf("requirement text of %d bytes: %.120s…", len(d), d)
		}
	}

	if msg := BundleMCPSizeError(planTestBundle(t)); msg != "" {
		t.Fatalf("exported bundle rejected: %s", msg)
	}
	long := planTestBundle(t)
	long.Assets.MCPServers[0].URL = "https://gh.example/" + strings.Repeat("p", BundleImportMaxMCPURLBytes)
	if msg := BundleMCPSizeError(long); !strings.Contains(msg, "URL") {
		t.Fatalf("long URL: %q", msg)
	}
	long = planTestBundle(t)
	long.Assets.MCPServers[0].Transport, long.Assets.MCPServers[0].URL = "stdio", ""
	long.Assets.MCPServers[0].Command = "run"
	long.Assets.MCPServers[0].Args = []string{strings.Repeat("a", BundleImportMaxMCPCommandBytes)}
	if msg := BundleMCPSizeError(long); !strings.Contains(msg, "command") {
		t.Fatalf("long command: %q", msg)
	}
}

// A bundle secret used by several placeholders is reported missing once.
func TestResolveBundleSecretsReportsEachMissingRefOnce(t *testing.T) {
	b := planTestBundle(t)
	b.Manifest.Secrets = []BundleSecretRef{{Ref: "tok", AssetType: BundleAssetMCP, AssetID: "gh", Field: "headers", Name: "Authorization"}}
	b.Assets.MCPServers[0].Headers = map[string]string{"Authorization": "${bundle-secret:tok} ${bundle-secret:tok}"}
	missing := ResolveBundleSecrets(&b.Assets.MCPServers[0], "gh", BundleSecretBindings(b.Manifest.Secrets), nil)
	if len(missing) != 1 || missing[0] != "tok" {
		t.Fatalf("missing = %v", missing)
	}
}
