package domain

import "strings"

// EpicChildrenPromptHeading opens the epic run prompt block that lists each
// child issue with its delivery MRs. Each child is one "\n- ..." line and the
// block ends at the next blank line (or the end of the prompt).
const EpicChildrenPromptHeading = "Child issues of this epic (each merges into the epic branch through its own LOOP; use this list to describe the epic MR):"

// EpicChildMRsMarker separates a child line's title and status from its
// delivery MRs: "- #N <title> [status: S] — MR: <mrs>".
const EpicChildMRsMarker = " — MR: "

// EpicChildNoMR ends a child line whose child has no delivery MR.
const EpicChildNoMR = " — no MR"

// EpicChildMRKeys returns the MRs listed in the epic-children block of a run
// prompt. They belong to the child issues: when the epic run quotes them
// (for example in its epic MR description) they must never be taken as the
// epic's own delivery MR. Only the MR part of each child line (after the
// last EpicChildMRsMarker) is read: child titles are user-written and an MR
// URL in a title must not hide the epic's own MR. It returns nil when the
// prompt has no such block.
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
	for _, line := range strings.Split(block, "\n") {
		mrs := epicChildLineMRs(line)
		if mrs == "" {
			continue
		}
		for _, ref := range ParseGongfengMRs(mrs) {
			if keys == nil {
				keys = map[string]bool{}
			}
			keys[gongfengMRKey(ref.Project, ref.IID)] = true
		}
	}
	return keys
}

// IsEpicChildMR reports whether the MR project/iid is listed in keys (see
// EpicChildMRKeys).
func IsEpicChildMR(keys map[string]bool, project string, iid int) bool {
	return len(keys) > 0 && keys[gongfengMRKey(project, iid)]
}

// epicChildLineMRs returns the MR part of one epic-children line, or "" when
// the child has no MR (the line ends with EpicChildNoMR) or the line has no
// MR part. The last marker wins, so a marker typed into the title is ignored.
func epicChildLineMRs(line string) string {
	line = strings.TrimRight(line, " \r\t")
	if strings.HasSuffix(line, EpicChildNoMR) {
		return ""
	}
	idx := strings.LastIndex(line, EpicChildMRsMarker)
	if idx < 0 {
		return ""
	}
	return line[idx+len(EpicChildMRsMarker):]
}
