package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/locale"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"

	"github.com/gin-gonic/gin"
)

const reasoningNote = "[此尝试未完成，以上思考未用于最终回复。]"

var reasoningNoteTranslations = map[string]string{
	"zh": reasoningNote,
	"en": "[This attempt did not finish. The reasoning above was not used in the final reply.]",
	"vi": "[Lần thử này chưa hoàn tất. Phần suy luận ở trên không được dùng cho câu trả lời cuối cùng.]",
}

func i18nRunFixture(now time.Time) domain.Run {
	return domain.Run{
		ID: "run-i18n", WorkflowID: "wf", Status: "cancelled", CreatedAt: now,
		ExecutionContext: domain.TelemetryContext{ProjectID: "platform", Language: "zh"},
		WorkflowSnapshot: domain.WorkflowDefinition{ID: "wf", CollaborationMode: "group", Nodes: []domain.WorkflowNode{{ID: "build", Type: "agent"}}},
		Events: []domain.RunEvent{
			{ID: "e1", RunID: "run-i18n", NodeID: "build", Type: "node.started", Message: "构建 开始执行", Timestamp: now},
			{ID: "e2", RunID: "run-i18n", Type: "run.cancelled", Message: "流水线已取消", Timestamp: now},
		},
		Nodes: map[string]*domain.NodeRun{"build": {
			NodeID: "build", Status: "failed",
			Error:  "流水线已取消",
			Output: "先分析\n\n" + reasoningNote + "\n\n继续",
		}},
		Telemetry: []domain.TelemetryEvent{
			{ID: "t1", RunID: "run-i18n", Sequence: 1, Category: "reasoning", Name: "thinking", Message: "思考\n\n" + reasoningNote, Context: domain.TelemetryContext{RunID: "run-i18n", NodeID: "build"}},
			{ID: "t2", RunID: "run-i18n", Sequence: 2, Category: "lifecycle", Name: "run.cancelled", Message: "流水线已取消", Context: domain.TelemetryContext{RunID: "run-i18n"}},
			{ID: "t3", RunID: "run-i18n", Sequence: 3, Category: "tool", Name: "tool.call", Message: "流水线已取消", Context: domain.TelemetryContext{RunID: "run-i18n", NodeID: "build"}},
		},
	}
}

func requestWithLanguage(t *testing.T, h http.Handler, path, lang string) []byte {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("X-LoopForge-Language", lang)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s (%s): status %d, body %s", path, lang, rec.Code, rec.Body.String())
	}
	return rec.Body.Bytes()
}

// Run events, node errors and the reasoning note of the transcript follow the
// reader's display language; the stored run keeps its Chinese copy.
func TestRunViewTranslatesPlatformCopyForDisplayLanguage(t *testing.T) {
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	h := New(s, engine.New(s, runtime.NewManager(t.TempDir())), tracker.NewService(), "", "")
	run := i18nRunFixture(time.Now().UTC())
	if err := s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	want := map[string]struct{ started, cancelled string }{
		"zh": {"构建 开始执行", "流水线已取消"},
		"en": {"构建 started", "LOOP canceled."},
		"vi": {"构建 bắt đầu chạy", "LOOP đã bị huỷ."},
	}
	for lang, expected := range want {
		t.Run(lang, func(t *testing.T) {
			var detail domain.Run
			if err := json.Unmarshal(requestWithLanguage(t, h, "/api/runs/"+run.ID, lang), &detail); err != nil {
				t.Fatal(err)
			}
			if len(detail.Events) != 2 || detail.Events[0].Message != expected.started || detail.Events[1].Message != expected.cancelled {
				t.Fatalf("events = %+v, want %q / %q", detail.Events, expected.started, expected.cancelled)
			}
			node := detail.Nodes["build"]
			if node == nil || node.Error != expected.cancelled {
				t.Fatalf("node error = %+v, want %q", node, expected.cancelled)
			}
			if wantOutput := "先分析\n\n" + reasoningNoteTranslations[lang] + "\n\n继续"; node.Output != wantOutput {
				t.Fatalf("node output = %q, want %q", node.Output, wantOutput)
			}

			var page struct {
				Events []domain.TelemetryEvent `json:"events"`
			}
			if err := json.Unmarshal(requestWithLanguage(t, h, "/api/runs/"+run.ID+"/telemetry?expanded=true", lang), &page); err != nil {
				t.Fatal(err)
			}
			messages := map[string]string{}
			for _, event := range page.Events {
				messages[event.ID] = event.Message
			}
			if got := messages["t1"]; got != "思考\n\n"+reasoningNoteTranslations[lang] {
				t.Fatalf("reasoning telemetry = %q", got)
			}
			if got := messages["t2"]; got != expected.cancelled {
				t.Fatalf("lifecycle telemetry = %q, want %q", got, expected.cancelled)
			}
			// Tool output is the agent's own text and stays as recorded.
			if got := messages["t3"]; got != "流水线已取消" {
				t.Fatalf("tool telemetry = %q", got)
			}
		})
	}
	stored, ok := s.RunState(run.ID)
	if !ok {
		t.Fatal("run state is unavailable")
	}
	if stored.Events[1].Message != "流水线已取消" || stored.Nodes["build"].Error != "流水线已取消" || !strings.Contains(stored.Nodes["build"].Output, reasoningNote) {
		t.Fatalf("stored run changed: %+v", stored)
	}
}

// A Vietnamese reader of an en run (Vietnamese content is stored in English)
// sees the copy in Vietnamese; the live SSE view follows the same rules.
func TestLiveRunTranslatesEnglishRunCopyForVietnamese(t *testing.T) {
	now := time.Now().UTC()
	run := i18nRunFixture(now)
	run.ExecutionContext.Language = "en"
	run.Events = []domain.RunEvent{{ID: "failed", RunID: run.ID, Type: domain.RunEventFailed, Message: "LOOP canceled.", Timestamp: now}}
	run.Nodes["build"].Error = "LOOP canceled."
	run.ExecutionContext.ExecutionPool = domain.ExecutionPoolProjectAuto
	run.Status = "failed"
	for lang, want := range map[locale.Language]string{locale.Chinese: "LOOP canceled.", locale.English: "LOOP canceled.", locale.Vietnamese: "LOOP đã bị huỷ."} {
		live := publicLiveRun(run, lang)
		if len(live.Events) != 1 || live.Events[0].Message != want {
			t.Fatalf("%s live events = %+v, want %q", lang, live.Events, want)
		}
		if live.Nodes["build"].Error != want {
			t.Fatalf("%s live node error = %q, want %q", lang, live.Nodes["build"].Error, want)
		}
		if got := live.Nodes["build"].Output; !strings.Contains(got, reasoningNoteTranslations[string(lang)]) {
			t.Fatalf("%s live output = %q", lang, got)
		}
		delta := localizeTelemetryEvent(slimTelemetryEvent(run.Telemetry[0]), lang)
		if !strings.HasSuffix(delta.Message, reasoningNoteTranslations[string(lang)]) {
			t.Fatalf("%s telemetry delta = %q", lang, delta.Message)
		}
	}
	if run.Events[0].Message != "LOOP canceled." || run.Nodes["build"].Error != "LOOP canceled." {
		t.Fatal("localizing the live view mutated the source run")
	}
	// Without a reader language the view keeps the stored copy.
	if live := publicLiveRun(run); live.Events[0].Message != "LOOP canceled." {
		t.Fatalf("unlocalized live view = %+v", live.Events)
	}
}

// Assistant transcripts (generation JSON and SSE frames) carry the reasoning
// note inside encoded events; it is replaced for en and vi readers.
func TestTranscriptJSONReplacesReasoningNote(t *testing.T) {
	g := domain.AssistantGeneration{ID: "g1", Events: []domain.AssistantGenerationEvent{{Sequence: 1, Data: json.RawMessage(`{"kind":"thinking","text":"想法` + reasoningNote + `"}`)}}}
	for lang, note := range reasoningNoteTranslations {
		raw, err := transcriptJSON(g, locale.Language(lang))
		if err != nil {
			t.Fatal(err)
		}
		var decoded domain.AssistantGeneration
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("%s: %v", lang, err)
		}
		var event map[string]string
		if err := json.Unmarshal(decoded.Events[0].Data, &event); err != nil {
			t.Fatalf("%s: %v", lang, err)
		}
		if event["text"] != "想法"+note {
			t.Fatalf("%s: thinking = %q", lang, event["text"])
		}
	}
}

// A schedule job stores its dependency blocker in the job's content language;
// readers get the reason in their display language.
func TestScheduleBlockerReasonFollowsDisplayLanguage(t *testing.T) {
	unmet := []domain.IssuePrerequisite{{ID: "login", Number: 2, Title: "登录", Status: "in_progress", Relation: domain.IssuePrerequisiteDependency}}
	stored := []domain.ScheduleJobBlocker{
		{Kind: domain.ScheduleBlockerDependency, IssueID: "orders", Prerequisites: unmet, Reason: domain.IssuePrerequisitesBlockedReason(unmet, locale.Chinese)},
		{Kind: domain.ScheduleBlockerBaseline, RepositoryID: "repo", Reason: "仓库基线冲突，暂停自动触发"},
	}
	want := map[locale.Language][2]string{
		locale.Chinese:    {"前置需求未完成：#2 登录（进行中）", "仓库基线冲突，暂停自动触发"},
		locale.English:    {"Prerequisites not completed: #2 登录 (In progress)", "repository baseline is blocked"},
		locale.Vietnamese: {"Yêu cầu tiên quyết chưa hoàn tất: #2 登录 (Đang thực hiện)", "baseline của kho đang bị chặn"},
	}
	for lang, expected := range want {
		got := localizeScheduleBlockers(stored, lang)
		if got[0].Reason != expected[0] || got[1].Reason != expected[1] {
			t.Errorf("%s reasons = %q / %q, want %q", lang, got[0].Reason, got[1].Reason, expected)
		}
	}
	if stored[0].Reason != "前置需求未完成：#2 登录（进行中）" {
		t.Fatalf("stored blocker changed: %q", stored[0].Reason)
	}
}

// Node feedback is the reviewer's or agent's own words: it is never rewritten
// as platform copy, even when it reads like a catalog message. Only the
// platform's transcript notes in it follow the reader's language.
func TestRunViewKeepsNodeFeedbackAsWritten(t *testing.T) {
	run := i18nRunFixture(time.Now().UTC())
	run.Nodes["build"].Feedback = "流水线已取消\n" + reasoningNote
	for lang, note := range reasoningNoteTranslations {
		view := publicRun(run, false, locale.Language(lang))
		if want := "流水线已取消\n" + note; view.Nodes["build"].Feedback != want {
			t.Fatalf("%s feedback = %q, want %q", lang, view.Nodes["build"].Feedback, want)
		}
	}
}

// The run list clips node errors; the copy is translated before clipping so
// a long message whose literal tail is clipped away is still recognized.
func TestRunSummaryTranslatesErrorBeforeClipping(t *testing.T) {
	run := i18nRunFixture(time.Now().UTC())
	executor := strings.Repeat("x", 200)
	run.Nodes["build"].Error = "执行器「" + executor + "」在当前环境不可用。运行到对应步骤时会失败，可配置后重试。"
	want := map[locale.Language]string{
		locale.English:    `Executor "` + executor[:150],
		locale.Vietnamese: "",
	}
	for lang, prefix := range want {
		got := publicRun(run, true, lang).Nodes["build"].Error
		if prefix != "" && !strings.HasPrefix(got, prefix) {
			t.Fatalf("%s summary error = %q", lang, got)
		}
		if locale.ContainsHan(got) {
			t.Fatalf("%s summary error kept Chinese copy: %q", lang, got)
		}
	}
	if run.Nodes["build"].Error[:len("执行器「")] != "执行器「" {
		t.Fatal("the stored run was modified")
	}
}

// Stuck prerequisites carry the reason they cannot be promoted, stored in the
// job's content language; readers get it in their display language.
func TestScheduleBlockerStuckReasonsFollowDisplayLanguage(t *testing.T) {
	stored := []domain.ScheduleJobBlocker{{
		Kind: domain.ScheduleBlockerDependency, IssueID: "orders",
		Stuck: []domain.ScheduleBlockerStuck{{IssueID: "login", IssueNumber: 2, Reason: "流水线已取消"}},
	}}
	want := map[locale.Language]string{locale.Chinese: "流水线已取消", locale.English: "LOOP canceled.", locale.Vietnamese: "LOOP đã bị huỷ."}
	for lang, reason := range want {
		got := localizeScheduleBlockers(stored, lang)
		if len(got[0].Stuck) != 1 || got[0].Stuck[0].Reason != reason {
			t.Errorf("%s stuck = %+v, want %q", lang, got[0].Stuck, reason)
		}
	}
	if stored[0].Stuck[0].Reason != "流水线已取消" {
		t.Fatalf("stored stuck reason changed: %q", stored[0].Stuck[0].Reason)
	}
}

// Toggling a job returns it with its blockers in the reader's language, like
// the job list does.
func TestScheduleToggleResponseLocalizesBlockers(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.PutWorkflow(domain.WorkflowDefinition{ID: "scheduled-wf", Name: "Scheduled", SandboxProfileID: "test-native"}); err != nil {
		t.Fatal(err)
	}
	h := New(st, engine.New(st, runtime.NewManager(t.TempDir())), tracker.NewService(), "", "")
	created := requestJSON[domain.ScheduleJob](t, h, http.MethodPost, "/api/schedule-jobs", map[string]any{
		"projectId": "platform", "workflowId": "scheduled-wf", "intervalSec": 3600, "enabled": true,
	}, http.StatusOK)
	job, _ := st.ScheduleJob(created.ID)
	job.Blockers = []domain.ScheduleJobBlocker{{
		Kind: domain.ScheduleBlockerBaseline, RepositoryID: "repo", Reason: "流水线已取消",
		Stuck: []domain.ScheduleBlockerStuck{{IssueID: "login", Reason: "流水线已取消"}},
	}}
	if err := st.PutScheduleJob(job); err != nil {
		t.Fatal(err)
	}
	for lang, want := range map[string]string{"zh": "流水线已取消", "en": "LOOP canceled.", "vi": "LOOP đã bị huỷ."} {
		req := httptest.NewRequest(http.MethodPost, "/api/schedule-jobs/"+created.ID+"/enabled", strings.NewReader(`{"enabled":true}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-LoopForge-Language", lang)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s toggle: status %d, body %s", lang, rec.Code, rec.Body.String())
		}
		var got domain.ScheduleJob
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Blockers) != 1 || got.Blockers[0].Reason != want || got.Blockers[0].Stuck[0].Reason != want {
			t.Fatalf("%s toggle blockers = %+v, want %q", lang, got.Blockers, want)
		}
	}
	if stored, _ := st.ScheduleJob(created.ID); stored.Blockers[0].Reason != "流水线已取消" {
		t.Fatalf("stored blocker changed: %+v", stored.Blockers)
	}
}

// Saving a transcript read in English or Vietnamese keeps the Chinese
// reasoning note in storage.
func TestRestoreTranscriptNotesBeforeSaving(t *testing.T) {
	for lang, note := range reasoningNoteTranslations {
		messages := []domain.AssistantMessage{{Role: "assistant", Content: "答复", Activity: []domain.AssistantActivityEvent{{Kind: "thinking", Text: "想法" + note}}}}
		got := restoreTranscriptNotes(messages)
		if got[0].Activity[0].Text != "想法"+reasoningNote || got[0].Content != "答复" {
			t.Fatalf("%s restored = %+v", lang, got[0])
		}
	}
}

// A saved assistant session returns the reasoning note in the reader's
// language; the stored transcript keeps the Chinese note.
func TestSavedAssistantSessionTranslatesReasoningNote(t *testing.T) {
	h, owner := workbenchFixture(t)
	id := "reasoning-note-chat"
	session := domain.AssistantSession{ID: id, Messages: []domain.AssistantMessage{
		{Role: "user", Content: "hi", CreatedAt: time.Now().UTC()},
		{Role: "assistant", Content: "答复", Activity: []domain.AssistantActivityEvent{{Kind: "thinking", Text: "想法\n\n" + reasoningNote}}, CreatedAt: time.Now().UTC()},
	}}
	if err := h.repo.PutAssistantSession(owner.ID, session); err != nil {
		t.Fatal(err)
	}
	for lang, note := range reasoningNoteTranslations {
		c, rec := workbenchContext(owner, "GET", "/api/assistant/sessions/"+id, bytes.NewBuffer(nil))
		c.Request.Header.Set("X-LoopForge-Language", lang)
		c.Params = gin.Params{{Key: "id", Value: id}}
		h.session(c)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d, body %s", lang, rec.Code, rec.Body.String())
		}
		var opened domain.AssistantSession
		if err := json.Unmarshal(rec.Body.Bytes(), &opened); err != nil {
			t.Fatal(err)
		}
		if len(opened.Messages) != 2 || len(opened.Messages[1].Activity) == 0 || opened.Messages[1].Activity[0].Text != "想法\n\n"+note {
			t.Fatalf("%s: messages = %+v", lang, opened.Messages)
		}
	}
	stored, _ := h.repo.AssistantSession(owner.ID, id)
	if !strings.Contains(stored.Messages[1].Activity[0].Text, reasoningNote) {
		t.Fatalf("stored transcript changed: %+v", stored.Messages[1].Activity)
	}
}
