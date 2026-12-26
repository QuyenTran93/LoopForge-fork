package domain

import (
	"strings"
	"testing"
)

// Review 893f45a1 F24: one role or one LOOP node declares at most
// BundleImportMaxArtifactsPerOwner artifacts.
func TestBundleLimitErrorCapsArtifactsPerOwner(t *testing.T) {
	many := func(n int) []ArtifactContract {
		out := make([]ArtifactContract, n)
		for i := range out {
			out[i] = ArtifactContract{Name: "a"}
		}
		return out
	}
	role := Bundle{Assets: BundleAssets{Agents: []AgentDefinition{{ID: "r", Name: "R", ArtifactOutputs: many(BundleImportMaxArtifactsPerOwner + 1)}}}}
	if msg := BundleLimitError(role); !strings.Contains(msg, `role "r" declares more than 1000 artifacts`) {
		t.Fatalf("role: %q", msg)
	}
	loop := Bundle{Assets: BundleAssets{Workflows: []WorkflowDefinition{{ID: "wf", Name: "W",
		Nodes: []WorkflowNode{{ID: "n", Type: "agent", AgentID: "r", ArtifactOutputs: many(BundleImportMaxArtifactsPerOwner + 1)}}}}}}
	if msg := BundleLimitError(loop); !strings.Contains(msg, `a node of LOOP "wf" declares more than 1000 artifacts`) {
		t.Fatalf("LOOP node: %q", msg)
	}
	if msg, tooLarge := BundleImportCheck(loop); msg == "" || !tooLarge {
		t.Fatalf("BundleImportCheck = %q, %v", msg, tooLarge)
	}
	ok := Bundle{Assets: BundleAssets{Agents: []AgentDefinition{{ID: "r", Name: "R", ArtifactOutputs: many(BundleImportMaxArtifactsPerOwner)}}}}
	if msg := BundleLimitError(ok); msg != "" {
		t.Fatalf("at the bound: %q", msg)
	}
}

// Review 893f45a1 F26: an unknown kind is quoted truncated.
func TestVerifyBundleQuotesKindTruncated(t *testing.T) {
	err := VerifyBundle(Bundle{Kind: strings.Repeat("k", 1<<16), FormatVersion: BundleFormatVersion})
	if err == nil || len(err.Error()) > 512 {
		t.Fatalf("err of %d bytes", len(err.Error()))
	}
}
