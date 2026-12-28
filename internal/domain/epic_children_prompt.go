package domain

import "strings"

// EpicChildrenPromptHeading opens the epic run prompt block that lists each
// child issue with its delivery MRs. Each child is one "\n- ..." line and the
// block ends at the next blank line (or the end of the prompt).
const EpicChildrenPromptHeading = "Child issues of this epic (each merges into the epic branch through its own LOOP; use this list to describe the epic MR):"

// EpicChildMRKeys returns the MRs listed in the epic-children block of a run
// prompt. They belong to the child issues: when the epic run quotes them
// (for example in its epic MR description) they must never be taken as the
// epic's own delivery MR. It returns nil when the prompt has no such block.
func EpicChildMRKeys(input string) map[string]bool {
	start := strings.Index(input, EpicChildrenPromptHeading)
	if start < 0 {
		return nil
	}
	block := input[start+len(EpicChildrenPromptHeading):]
	if end := strings.Index(block, "\n\n"); end >= 0 {
		block = block[:end]
	}
	var keys map[string]bool
	for _, ref := range ParseGongfengMRs(block) {
		if keys == nil {
			keys = map[string]bool{}
		}
		keys[gongfengMRKey(ref.Project, ref.IID)] = true
	}
	return keys
}

// IsEpicChildMR reports whether the MR project/iid is listed in keys (see
// EpicChildMRKeys).
func IsEpicChildMR(keys map[string]bool, project string, iid int) bool {
	return len(keys) > 0 && keys[gongfengMRKey(project, iid)]
}
