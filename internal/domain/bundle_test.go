package domain

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func testBundleSources() BundleSources {
	wf := WorkflowDefinition{ID: "wf", Name: "LOOP", Version: 1, Status: "published", ProjectID: "p1", Nodes: []WorkflowNode{
		{ID: "a", Name: "A", Type: "agent", AgentID: "dev"},
	}}
	agent := AgentDefinition{ID: "dev", Name: "Dev", ProjectID: "p1", Prompt: "do it", Skills: []string{"sk"}, MCPServers: []string{"mcp-custom-gh-project-p1"}}
	skill := SkillDefinition{ID: "sk", Name: "Skill", ProjectID: "p1", FileRefs: []SkillFileRef{{Path: "bin/tool", Size: 4, Mode: 0o755}}}
	mcp := MCPServerDefinition{ID: "mcp-custom-gh-project-p1", Key: "gh", Name: "GitHub", Scope: "project", ProjectID: "p1", Transport: "http", URL: "https://example.test/mcp",
		Headers: map[string]string{"Authorization": "Bearer abc", "X-Ref": "${secret:GH}"}, Environment: map[string]string{"B": "1", "A": "2"}}
	return BundleSources{
		Roots:      []BundleItemRef{{BundleAssetWorkflow, "wf"}},
		Workflows:  []WorkflowDefinition{wf},
		Agents:     []AgentDefinition{agent},
		Skills:     []SkillDefinition{skill},
		MCPServers: []MCPServerDefinition{mcp},
		DependsOn: map[BundleItemRef][]BundleDependency{
			{BundleAssetWorkflow, "wf"}: {{Type: BundleAssetAgent, ID: "dev"}},
			{BundleAssetAgent, "dev"}:   {{Type: BundleAssetSkill, ID: "sk"}, {Type: BundleAssetMCP, ID: "gh"}, {Type: BundleAssetRule, ID: "gone"}},
		},
		MCPAliases: map[string]map[string]string{"dev": {"mcp-custom-gh-project-p1": "gh"}},
		Files: map[BundleItemRef]map[string][]byte{
			{BundleAssetSkill, "sk"}: {"bin/tool": {0x00, 0xff, 0x10, 0x7f}},
		},
	}
}

func TestBuildBundleEnvelopeChecksumAndFiles(t *testing.T) {
	b, err := BuildBundle(testBundleSources(), BuildBundleOptions{ExportedAt: time.Unix(10, 0)})
	if err != nil {
		t.Fatal(err)
	}
	if b.FormatVersion != 1 || b.Kind != "loopforge.bundle" {
		t.Fatalf("envelope = %d %q", b.FormatVersion, b.Kind)
	}
	if sum, _ := BundleChecksum(b); sum != b.Checksum || b.Checksum == "" {
		t.Fatalf("checksum = %q want %q", b.Checksum, sum)
	}
	if err := VerifyBundle(b); err != nil {
		t.Fatalf("verify fresh bundle: %v", err)
	}
	raw, _ := base64.StdEncoding.DecodeString(b.Files["skill/sk/bin/tool"])
	if !bytes.Equal(raw, []byte{0x00, 0xff, 0x10, 0x7f}) {
		t.Fatalf("file bytes = %v", raw)
	}
	if len(b.Manifest.Files) != 1 || b.Manifest.Files[0].Mode != 0o755 || b.Manifest.Files[0].Size != 4 {
		t.Fatalf("file manifest = %+v", b.Manifest.Files)
	}
	deps := map[string][]BundleDependency{}
	for _, a := range b.Manifest.Assets {
		deps[a.Type+"/"+a.ID] = a.DependsOn
		if a.Type == BundleAssetWorkflow && !a.Root {
			t.Fatal("workflow should be the root")
		}
	}
	agentDeps := deps["agent/dev"]
	if len(agentDeps) != 3 || agentDeps[0].External || agentDeps[1].External || !agentDeps[2].External {
		t.Fatalf("agent deps = %+v", agentDeps)
	}
	if got := b.Assets.Agents[0].MCPServers; len(got) != 1 || got[0] != "gh" {
		t.Fatalf("agent mcp refs = %v", got)
	}
}

func TestBundleChecksumStableAcrossJSONKeyOrderAndRoundTrip(t *testing.T) {
	b, err := BuildBundle(testBundleSources(), BuildBundleOptions{ExportedAt: time.Unix(10, 0)})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.MarshalIndent(b, "", "  ")
	// Reverse the key order of every object to emulate another serializer.
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatal(err)
	}
	reordered := reverseJSONKeys(generic)
	var back Bundle
	if err := json.Unmarshal([]byte(reordered), &back); err != nil {
		t.Fatal(err)
	}
	if err := VerifyBundle(back); err != nil {
		t.Fatalf("verify after reorder: %v", err)
	}
	if sum, _ := BundleChecksum(back); sum != b.Checksum {
		t.Fatalf("checksum changed after reorder: %s vs %s", sum, b.Checksum)
	}
}

func reverseJSONKeys(v any) string {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		// descending order
		for i := 0; i < len(keys); i++ {
			for j := i + 1; j < len(keys); j++ {
				if keys[j] > keys[i] {
					keys[i], keys[j] = keys[j], keys[i]
				}
			}
		}
		out := "{"
		for i, k := range keys {
			if i > 0 {
				out += ","
			}
			kb, _ := json.Marshal(k)
			out += string(kb) + ":" + reverseJSONKeys(x[k])
		}
		return out + "}"
	case []any:
		out := "["
		for i, item := range x {
			if i > 0 {
				out += ","
			}
			out += reverseJSONKeys(item)
		}
		return out + "]"
	default:
		raw, _ := json.Marshal(x)
		return string(raw)
	}
}

func TestVerifyBundleRejectsTampering(t *testing.T) {
	fresh := func() Bundle {
		b, err := BuildBundle(testBundleSources(), BuildBundleOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	code := func(err error) string {
		var be *BundleError
		if !errors.As(err, &be) {
			return ""
		}
		return be.Code
	}
	b := fresh()
	b.FormatVersion = 2
	if got := code(VerifyBundle(b)); got != BundleErrFormatUnsupported {
		t.Fatalf("format: %q", got)
	}
	b = fresh()
	b.Assets.Agents[0].Prompt = "changed"
	if got := code(VerifyBundle(b)); got != BundleErrChecksumMismatch {
		t.Fatalf("checksum: %q", got)
	}
	// Edited asset with a recomputed bundle checksum: the asset hash catches it.
	b = fresh()
	b.Assets.Agents[0].Prompt = "changed"
	b.Checksum, _ = BundleChecksum(b)
	err := VerifyBundle(b)
	var be *BundleError
	if !errors.As(err, &be) || be.Code != BundleErrAssetChecksumMismatch || len(be.Details) != 1 || be.Details[0].AssetID != "dev" {
		t.Fatalf("asset hash: %v %+v", err, be)
	}
	b = fresh()
	b.Files["skill/sk/bin/tool"] = base64.StdEncoding.EncodeToString([]byte("evil"))
	b.Checksum, _ = BundleChecksum(b)
	if !errors.As(VerifyBundle(b), &be) || be.Code != BundleErrAssetChecksumMismatch || be.Details[0].Path != "bin/tool" {
		t.Fatalf("file hash: %+v", be)
	}
}

func TestBuildBundleRejectsSecretInFreeText(t *testing.T) {
	src := testBundleSources()
	src.Agents[0].Prompt = "use token ghp_" + "abcdefghijklmnopqrstuvwxyz0123 to push"
	_, err := BuildBundle(src, BuildBundleOptions{})
	var be *BundleError
	if !errors.As(err, &be) || be.Code != BundleErrSecretDetected {
		t.Fatalf("err = %v", err)
	}
	if len(be.Findings) != 1 || be.Findings[0].AssetType != "agent" || be.Findings[0].AssetID != "dev" || be.Findings[0].Field != "prompt" {
		t.Fatalf("findings = %+v", be.Findings)
	}
}
