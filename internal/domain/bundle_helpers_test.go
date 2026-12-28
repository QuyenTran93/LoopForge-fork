package domain

import (
	"errors"
	"testing"
)

func TestBundleMCPIDFallsBackToStoredID(t *testing.T) {
	if got := BundleMCPID(MCPServerDefinition{ID: "  srv-1 "}); got != "srv-1" {
		t.Fatalf("BundleMCPID without key = %q, want srv-1", got)
	}
	if got := BundleMCPID(MCPServerDefinition{ID: "srv-1", Key: "github"}); got != "github" {
		t.Fatalf("BundleMCPID with key = %q, want github", got)
	}
}

func TestVerifyBundleReportsMissingAssetAndBadFile(t *testing.T) {
	b, err := BuildBundle(testBundleSources(), BuildBundleOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Manifest.Assets) == 0 {
		t.Fatal("fixture bundle has no assets")
	}
	// Drop an asset body and corrupt a file, then re-seal the checksum so
	// only the per-asset/per-file hashes can catch it.
	b.Manifest.Assets = append(b.Manifest.Assets, BundleAssetRef{Type: BundleAssetRule, ID: "ghost", SHA256: "00"})
	b.Manifest.Files = append(b.Manifest.Files, BundleFileRef{AssetType: BundleAssetSkill, AssetID: "ghost", Path: "x.bin", Size: 1, SHA256: "00"})
	if b.Files == nil {
		b.Files = map[string]string{}
	}
	b.Files[BundleFileKey(BundleAssetSkill, "ghost", "x.bin")] = "not base64!"
	if b.Checksum, err = BundleChecksum(b); err != nil {
		t.Fatal(err)
	}
	err = VerifyBundle(b)
	var be *BundleError
	if !errors.As(err, &be) || be.Code != BundleErrAssetChecksumMismatch {
		t.Fatalf("VerifyBundle = %v, want %s", err, BundleErrAssetChecksumMismatch)
	}
	if be.Error() == "" || len(be.Details) != 2 {
		t.Fatalf("details = %+v, want the missing asset and the bad file", be.Details)
	}
	if be.Details[0].AssetID != "ghost" || be.Details[1].Path != "x.bin" {
		t.Fatalf("details = %+v", be.Details)
	}
}
