package locale

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDisplayTranslatesStoredRunCopy(t *testing.T) {
	tests := []struct {
		name, text string
		want       map[Language]string
	}{
		{
			name: "Chinese source copy",
			text: "流水线已取消",
			want: map[Language]string{Chinese: "流水线已取消", English: "LOOP canceled.", Vietnamese: "LOOP đã bị huỷ."},
		},
		{
			name: "English copy of an en run",
			text: "LOOP canceled.",
			want: map[Language]string{Chinese: "LOOP canceled.", English: "LOOP canceled.", Vietnamese: "LOOP đã bị huỷ."},
		},
		{
			name: "concatenated Chinese event",
			text: "构建 开始执行",
			want: map[Language]string{Chinese: "构建 开始执行", English: "构建 started", Vietnamese: "构建 bắt đầu chạy"},
		},
		{
			name: "formatted English copy",
			text: "Child LOOP r1 completed and handed off 3 artifacts.",
			want: map[Language]string{English: "Child LOOP r1 completed and handed off 3 artifacts.", Vietnamese: "LOOP con r1 đã hoàn tất và bàn giao 3 tạo phẩm."},
		},
		{
			name: "unknown text",
			text: "npm test exited with 1",
			want: map[Language]string{Chinese: "npm test exited with 1", English: "npm test exited with 1", Vietnamese: "npm test exited with 1"},
		},
	}
	for _, tt := range tests {
		for lang, want := range tt.want {
			if got := lang.Display(tt.text); got != want {
				t.Errorf("%s: %s.Display(%q) = %q, want %q", tt.name, lang, tt.text, got, want)
			}
		}
	}
}

func TestDisplayReverseLookupSkipsBroadEnglishPatterns(t *testing.T) {
	for _, p := range vietnameseFromEnglish().patterns {
		if p.literal < minReversePatternLiteral {
			t.Fatalf("reverse pattern %q is too broad", p.key)
		}
	}
	if got := Vietnamese.Display("a: b"); got != "a: b" {
		t.Fatalf("broad English text was rewritten: %q", got)
	}
}

func TestTranscriptReplacesReasoningNote(t *testing.T) {
	const note = "[此尝试未完成，以上思考未用于最终回复。]"
	transcript := "先分析需求\n\n" + note + "\n\n重新开始"
	want := map[Language]string{
		Chinese:    transcript,
		English:    "先分析需求\n\n[This attempt did not finish. The reasoning above was not used in the final reply.]\n\n重新开始",
		Vietnamese: "先分析需求\n\n[Lần thử này chưa hoàn tất. Phần suy luận ở trên không được dùng cho câu trả lời cuối cùng.]\n\n重新开始",
	}
	for lang, expected := range want {
		if got := lang.Transcript(transcript); got != expected {
			t.Errorf("%s.Transcript = %q, want %q", lang, got, expected)
		}
	}
	// Exit points replace the note inside JSON-encoded frames; the
	// translations must stay valid JSON string content.
	raw, _ := json.Marshal(map[string]string{"text": transcript})
	for _, lang := range []Language{English, Vietnamese} {
		var decoded map[string]string
		if err := json.Unmarshal([]byte(lang.Transcript(string(raw))), &decoded); err != nil {
			t.Fatalf("%s: transcript JSON no longer decodes: %v", lang, err)
		}
		if decoded["text"] != want[lang] {
			t.Fatalf("%s: decoded %q", lang, decoded["text"])
		}
	}
	for _, note := range TranscriptNotes() {
		for _, lang := range []Language{English, Vietnamese} {
			translated := lang.ExactMessage(note)
			if translated == note || ContainsHan(translated) {
				t.Fatalf("%s catalog misses transcript note %q", lang, note)
			}
			if strings.ContainsAny(translated, "\"\\<>&") {
				t.Fatalf("%s translation of %q needs JSON escaping: %q", lang, note, translated)
			}
		}
	}
}

// Runs of en content store the inline English of Text(zh, en), which can
// differ from the English catalog entry; Vietnamese readers still get the
// Vietnamese entry, %q values unquoted into the translation's own quotes.
func TestDisplayMatchesInlineEnglishTheEngineStores(t *testing.T) {
	tests := map[string]string{
		"Pipeline cancelled": "LOOP đã bị huỷ.",
		`Node "build" was canceled. Retry from that node to continue.`: `Nút "build" đã bị huỷ. Hãy chạy lại từ nút đó để tiếp tục.`,
	}
	for text, want := range tests {
		if got := Vietnamese.Display(text); got != want {
			t.Errorf("Vietnamese.Display(%q) = %q, want %q", text, got, want)
		}
		if got := English.Display(text); got != text {
			t.Errorf("English.Display(%q) = %q, want it unchanged", text, got)
		}
	}
	if len(storedEnglish()) == 0 {
		t.Fatal("stored_english.json is empty or invalid")
	}
}

func TestRestoreTranscriptNotes(t *testing.T) {
	note := "[此尝试未完成，以上思考未用于最终回复。]"
	for _, lang := range []Language{Chinese, English, Vietnamese} {
		if got := RestoreTranscriptNotes("想法" + lang.Transcript(note)); got != "想法"+note {
			t.Errorf("%s: restored = %q", lang, got)
		}
	}
}

// Restoring against a stored copy puts back only notes the copy carries.
func TestRestoreTranscriptNotesFromStored(t *testing.T) {
	note := TranscriptNotes()[0]
	for _, lang := range []Language{English, Vietnamese} {
		translated := lang.Transcript(note)
		quoted := `{"content":"quote ` + translated + `"}`
		if got := RestoreTranscriptNotesFrom(quoted, quoted); got != quoted {
			t.Errorf("%s quote rewritten: %q", lang, got)
		}
		stored := `{"content":"想法` + note + `"}`
		if got := RestoreTranscriptNotesFrom(lang.Transcript(stored), stored); got != stored {
			t.Errorf("%s note not restored: %q", lang, got)
		}
		if got := RestoreTranscriptNotesFrom("x"+translated, ""); got != "x"+note {
			t.Errorf("%s no stored copy: %q", lang, got)
		}
	}
}

func TestNormalizeTranscriptNotes(t *testing.T) {
	note := "[此尝试未完成，以上思考未用于最终回复。]"
	for _, lang := range []Language{English, Vietnamese} {
		if got := NormalizeTranscriptNotes("a" + lang.Transcript(note) + "b" + note); got != "a"+note+"b"+note {
			t.Fatalf("%s normalized = %q", lang, got)
		}
	}
	if got := NormalizeTranscriptNotes("plain"); got != "plain" {
		t.Fatalf("plain = %q", got)
	}
}

func TestDisplayLabeledTranslatesOnlyTheLabel(t *testing.T) {
	if got, ok := English.DisplayLabeled("门禁通过：流水线已取消", "门禁通过：", "", nil); !ok || got != "Gate passed: 流水线已取消" {
		t.Fatalf("DisplayLabeled = %q, %v", got, ok)
	}
	if got, ok := Vietnamese.DisplayLabeled("Gate passed: lint", "门禁通过：", "", nil); !ok || got != "Cổng duyệt đã đạt: lint" {
		t.Fatalf("vi DisplayLabeled = %q, %v", got, ok)
	}
	if _, ok := English.DisplayLabeled("门禁通过：", "门禁通过：", "", nil); ok {
		t.Fatal("label without a value should not match")
	}
	if _, ok := English.DisplayLabeled("lint 门禁通过：x", "门禁通过：", "", nil); ok {
		t.Fatal("label must start the text")
	}
}

func TestDisplayPatternKeepsValuesWhole(t *testing.T) {
	if got, ok := English.DisplayPattern("A 已完成 B 已完成", "%s 已完成", nil); !ok || got != "A 已完成 B completed" {
		t.Fatalf("DisplayPattern = %q, %v", got, ok)
	}
	if got, ok := Vietnamese.DisplayPattern("Build completed", "%s 已完成", nil); !ok || got != "Build đã hoàn tất" {
		t.Fatalf("vi DisplayPattern = %q, %v", got, ok)
	}
	if _, ok := English.DisplayPattern("构建 开始执行", "%s 已完成", nil); ok {
		t.Fatal("text from another key should not match")
	}
	if got, _ := Chinese.DisplayPattern("构建 已完成", "%s 已完成", nil); got != "构建 已完成" {
		t.Fatalf("zh DisplayPattern = %q", got)
	}
}
