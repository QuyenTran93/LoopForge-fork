package gitwork

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestBaseBranchMissingIsFinal(t *testing.T) {
	cause := errors.New("git clone: fatal: Remote branch feature/epic-7 not found in upstream origin")
	err := fmt.Errorf("repository checkout: %w", BaseBranchMissing("feature/epic-7", cause))
	if !strings.Contains(err.Error(), "base branch feature/epic-7 does not exist on origin; it is not recreated automatically") {
		t.Fatalf("message = %q", err)
	}
	if !errors.Is(err, ErrBaseBranchMissing) || !errors.Is(err, cause) || !IsBaseBranchMissing(err) {
		t.Fatalf("wrapped error lost its identity: %v", err)
	}
	// A remote execution machine only returns the text.
	if !IsBaseBranchMissing(errors.New(err.Error())) {
		t.Fatal("text-only missing base branch not recognised")
	}
	if AgentCanRecoverCheckout(err) || AgentCanRecoverCheckout(errors.New(err.Error())) {
		t.Fatal("a missing base branch was handed to the agent")
	}
	if AgentCanRecoverCheckout(fmt.Errorf("%w feature/x", ErrWorkBranchExists)) || AgentCanRecoverCheckout(nil) {
		t.Fatal("existing work branch or nil error was handed to the agent")
	}
	if !AgentCanRecoverCheckout(errors.New("git clone: fatal: unable to access")) || IsBaseBranchMissing(cause) {
		t.Fatal("ordinary checkout failure is no longer recoverable")
	}
}
