package runtime

import (
	"regexp"
	"slices"
	"testing"

	"agentflow/internal/locale"
)

// The reasoning note dsh_reasoning.mjs writes stays Chinese in the script;
// exit points translate it through locale.Transcript, so the Go list of
// transcript notes must carry the script's exact text.
func TestDSHReasoningNoteIsATranslatedTranscriptNote(t *testing.T) {
	notes := regexp.MustCompile(`\[[^\]]*\p{Han}[^\]]*\]`).FindAllString(string(dshReasoningModule), -1)
	if len(notes) == 0 {
		t.Fatal("dsh_reasoning.mjs no longer writes a Chinese note; update locale.transcriptNotes")
	}
	for _, note := range notes {
		if !slices.Contains(locale.TranscriptNotes(), note) {
			t.Fatalf("transcript note %q is not in locale.TranscriptNotes", note)
		}
		if got := locale.Vietnamese.Transcript(note); got == note || locale.ContainsHan(got) {
			t.Fatalf("vi transcript note = %q", got)
		}
	}
}
