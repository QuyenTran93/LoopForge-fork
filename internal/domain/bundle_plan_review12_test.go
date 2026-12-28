package domain

import (
	"encoding/json"
	"strings"
	"testing"
)

// Review 893f45a1 F14: run-only LOOP fields (sopCheckpoint nests whole LOOPs
// the item count does not see) refuse the bundle during the scan, before any
// decode; null is accepted and an exported LOOP never carries them.
func TestBundleScanRefusesRunOnlyLOOPFields(t *testing.T) {
	deep := `{"workflow":{"id":"w"}}`
	for i := 0; i < 200; i++ {
		deep = `{"workflow":{"id":"w","sopCheckpoint":` + deep + `}}`
	}
	for name, raw := range map[string]string{
		"nested sopCheckpoint": `{"assets":{"workflows":[{"id":"w","sopCheckpoint":` + deep + `}]}}`,
		"empty sopCheckpoint":  `{"assets":{"workflows":[{"id":"w","sopCheckpoint":{}}]}}`,
		"groupHistory":         `{"assets":{"workflows":[{"id":"w","groupHistory":[]}]}}`,
		"folded key":           `{"assets":{"workflows":[{"id":"w","SOPCHECKPOINT":{}}]}}`,
		"sandboxSnapshot":      `{"assets":{"workflows":[{"id":"w","sandboxSnapshot":{"id":"x"}}]}}`,
	} {
		if _, err := ScanBundleShape([]byte(raw)); err == nil || !strings.Contains(err.Error(), "belongs to a run") {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	if _, err := ScanBundleShape([]byte(`{"assets":{"workflows":[{"id":"w","sopCheckpoint":null,"groupHistory":null}]}}`)); err != nil {
		t.Fatalf("null run-only fields: %v", err)
	}
	// Only LOOP definitions are checked: a rule may have an unrelated key of
	// the same name.
	if _, err := ScanBundleShape([]byte(`{"assets":{"rules":[{"id":"r","groupHistory":[]}]}}`)); err != nil {
		t.Fatalf("rule key: %v", err)
	}
	raw, err := json.Marshal(planTestBundle(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ScanBundleShape(raw); err != nil {
		t.Fatalf("exported bundle: %v", err)
	}
}
