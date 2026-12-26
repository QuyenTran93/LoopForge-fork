package domain

import (
	"fmt"
	"strings"
	"testing"
)

// Review 893f45a1 F20: the 5000-reference bound of an import is part of
// BundleImportCheck, which export runs too, so an exported bundle never
// fails it on import.
func TestBundleImportCheckBoundsReferences(t *testing.T) {
	role := func(rules int) AgentDefinition {
		a := AgentDefinition{ID: "a", Name: "A"}
		for i := 0; i < rules; i++ {
			a.Rules = append(a.Rules, fmt.Sprintf("r%d", i))
		}
		return a
	}
	ok := Bundle{Assets: BundleAssets{Agents: []AgentDefinition{role(BundleImportMaxReferences - 1)}}}
	if msg := BundleReferenceCountError(ok); msg != "" {
		t.Fatalf("at the bound: %s", msg)
	}
	over := Bundle{Assets: BundleAssets{Agents: []AgentDefinition{role(BundleImportMaxReferences)}}}
	msg, tooLarge := BundleImportCheck(over)
	if !tooLarge || !strings.Contains(msg, fmt.Sprintf("more than %d assets", BundleImportMaxReferences)) {
		t.Fatalf("over the bound: %q tooLarge=%v", msg, tooLarge)
	}
}
