package gitwork

import (
	"errors"
	"fmt"
	"strings"
)

// ErrBaseBranchMissing marks a checkout that failed because a base branch other
// than the default branch (for example an epic branch) does not exist on
// origin. Such a branch is never recreated from the default branch, so the run
// fails instead of letting an agent recover the checkout.
var ErrBaseBranchMissing = errors.New("base branch does not exist on origin")

// baseBranchMissingMarker is part of the message of every
// ErrBaseBranchMissing error; it also identifies the failure when it only
// reaches the caller as text (for example from a remote execution machine).
const baseBranchMissingMarker = "it is not recreated automatically"

type baseBranchMissingError struct {
	branch string
	err    error
}

func (e *baseBranchMissingError) Error() string {
	return fmt.Sprintf("base branch %s does not exist on origin; %s (restore it or fix the issue's branch): %v", e.branch, baseBranchMissingMarker, e.err)
}

func (e *baseBranchMissingError) Unwrap() []error { return []error{ErrBaseBranchMissing, e.err} }

// BaseBranchMissing wraps err, the clone failure of branch, as an
// ErrBaseBranchMissing error.
func BaseBranchMissing(branch string, err error) error {
	return &baseBranchMissingError{branch: branch, err: err}
}

// IsBaseBranchMissing reports an ErrBaseBranchMissing failure, also when only
// its message survived.
func IsBaseBranchMissing(err error) bool {
	return err != nil && (errors.Is(err, ErrBaseBranchMissing) || strings.Contains(err.Error(), baseBranchMissingMarker))
}

// AgentCanRecoverCheckout reports whether a failed repository checkout may be
// handed to the first agent node. An existing generated work branch and a
// missing non-default base branch are final: the agent would attach to someone
// else's work or recreate the base branch from the default branch.
func AgentCanRecoverCheckout(err error) bool {
	return err != nil && !errors.Is(err, ErrWorkBranchExists) && !IsBaseBranchMissing(err)
}
