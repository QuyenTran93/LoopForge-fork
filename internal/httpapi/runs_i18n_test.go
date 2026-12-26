package httpapi

import (
	"bytes"
	"context"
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
	job.LastStatus, job.LastError = "waiting", "流水线已取消"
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
		if got.LastError != want {
			t.Fatalf("%s toggle lastError = %q, want %q", lang, got.LastError, want)
		}
	}
	if stored, _ := st.ScheduleJob(created.ID); stored.Blockers[0].Reason != "流水线已取消" || stored.LastError != "流水线已取消" {
		t.Fatalf("stored blocker changed: %+v %q", stored.Blockers, stored.LastError)
	}
}

// Job reads return translated blockers; saving a job keeps the stored
// (content-language) blockers rather than the copy the client echoes.
func TestScheduleSaveKeepsStoredBlockers(t *testing.T) {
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
		"projectId": "platform", "workflowId": "scheduled-wf", "intervalSec": 3600,
		"blockers": []map[string]any{{"kind": "baseline", "repositoryId": "forged", "reason": "forged"}},
	}, http.StatusOK)
	if stored, _ := st.ScheduleJob(created.ID); len(stored.Blockers) != 0 {
		t.Fatalf("new job stored request blockers: %+v", stored.Blockers)
	}
	job, _ := st.ScheduleJob(created.ID)
	job.Blockers = []domain.ScheduleJobBlocker{{Kind: domain.ScheduleBlockerBaseline, RepositoryID: "repo", Reason: "流水线已取消"}}
	job.DependencyWaitingTotal = 3
	if err := st.PutScheduleJob(job); err != nil {
		t.Fatal(err)
	}
	for _, blockers := range [][]map[string]any{
		{{"kind": "baseline", "repositoryId": "repo", "reason": "LOOP canceled."}},
		{},
	} {
		requestJSON[domain.ScheduleJob](t, h, http.MethodPut, "/api/schedule-jobs", map[string]any{
			"id": created.ID, "projectId": "platform", "workflowId": "scheduled-wf", "intervalSec": 600,
			"blockers": blockers, "dependencyWaitingTotal": 0,
		}, http.StatusOK)
		stored, _ := st.ScheduleJob(created.ID)
		if len(stored.Blockers) != 1 || stored.Blockers[0].Reason != "流水线已取消" || stored.DependencyWaitingTotal != 3 {
			t.Fatalf("save replaced stored blockers: %+v total %d", stored.Blockers, stored.DependencyWaitingTotal)
		}
	}
}

// A job waiting on a baseline stores its blockers' reasons joined with "; "
// as lastError; each part reaches the reader in their language.
func TestLocalizeScheduleErrorWhileWaitingOnBaseline(t *testing.T) {
	conflict := (&engine.AlignConflictError{Integrate: "agentflow/integration", Default: "main", Files: []string{"a.go"}}).Error()
	stored := "仓库基线冲突，暂停自动触发; 流水线已取消"
	cases := map[string]string{
		"zh": stored,
		"en": "repository baseline is blocked; LOOP canceled.",
		"vi": "baseline của kho đang bị chặn; LOOP đã bị huỷ.",
	}
	for lang, want := range cases {
		if got := localizeScheduleError(stored, nil, locale.Language(lang)); got != want {
			t.Errorf("%s lastError = %q, want %q", lang, got, want)
		}
	}
	if got := localizeScheduleError(conflict, nil, locale.Vietnamese); !strings.HasPrefix(got, "Nhánh tích hợp agentflow/integration xung đột với nhánh mặc định main (a.go).") {
		t.Errorf("vi conflict = %q", got)
	}
	if got := localizeScheduleError(conflict, nil, locale.English); got != conflict {
		t.Errorf("en conflict = %q", got)
	}
	free := "git fetch failed; exit status 128"
	if got := localizeScheduleError(free, nil, locale.English); got != free {
		t.Errorf("free text rewritten: %q", got)
	}
}

// Two repositories conflicting in one execution store both AlignConflictError
// messages (each containing "; ") joined with "; "; every reason is
// translated, not only the start and end of the joined text.
func TestLocalizeScheduleErrorWithSeveralBaselineConflicts(t *testing.T) {
	first := (&engine.AlignConflictError{Integrate: "agentflow/integration", Default: "main", Files: []string{"a.go"}}).Error()
	second := (&engine.AlignConflictError{Integrate: "agentflow/integration", Default: "develop", Files: []string{"b.go"}}).Error()
	blockers := []domain.ScheduleJobBlocker{
		{Kind: domain.ScheduleBlockerBaseline, RepositoryID: "repo-a", Reason: first},
		{Kind: domain.ScheduleBlockerBaseline, RepositoryID: "repo-b", Reason: second},
		{Kind: domain.ScheduleBlockerDependency, IssueID: "issue-1", Reason: "前置需求未完成"},
	}
	stored := second + "; " + first
	for _, lang := range []locale.Language{locale.Vietnamese, locale.English, locale.Language("zh")} {
		want := lang.Display(second) + "; " + lang.Display(first)
		got := localizeScheduleError(stored, blockers, lang)
		if got != want {
			t.Errorf("%s lastError = %q, want %q", lang, got, want)
		}
	}
	vi := localizeScheduleError(stored, blockers, locale.Vietnamese)
	if strings.Contains(vi, "Integration branch") || strings.Contains(vi, "Scheduled dispatch") {
		t.Errorf("vi lastError keeps English: %q", vi)
	}
	if !strings.Contains(vi, "nhánh mặc định develop (b.go)") || !strings.Contains(vi, "nhánh mặc định main (a.go)") {
		t.Errorf("vi lastError misses a conflict: %q", vi)
	}
	// Text that is not a join of the blockers' reasons falls back.
	free := "git fetch failed; exit status 128"
	if got := localizeScheduleError(free, blockers, locale.Vietnamese); got != localizeScheduleError(free, nil, locale.Vietnamese) {
		t.Errorf("free text = %q", got)
	}
}

// An assistant reply that quotes the translated note (the agent wrote those
// words itself) is left as stored, so the transcript still matches; a note
// the stored message carries in Chinese is restored.
func TestRestoreTranscriptNotesFollowsStoredTranscript(t *testing.T) {
	for _, lang := range []string{"en", "vi"} {
		note := reasoningNoteTranslations[lang]
		quoted := domain.AssistantMessage{Role: "assistant", Content: "The CLI writes " + note}
		stored := []domain.AssistantMessage{quoted}
		if got := restoreTranscriptNotes([]domain.AssistantMessage{quoted}, stored); got[0].Content != quoted.Content {
			t.Fatalf("%s quoted reply rewritten: %q", lang, got[0].Content)
		}
		withNote := []domain.AssistantMessage{{Role: "assistant", Content: "答复", Activity: []domain.AssistantActivityEvent{{Kind: "thinking", Text: "想法" + reasoningNote}}}}
		read := []domain.AssistantMessage{{Role: "assistant", Content: "答复", Activity: []domain.AssistantActivityEvent{{Kind: "thinking", Text: "想法" + note}}}}
		if got := restoreTranscriptNotes(read, withNote); got[0].Activity[0].Text != "想法"+reasoningNote {
			t.Fatalf("%s note not restored: %+v", lang, got[0])
		}
		// Both a real note and a quote of its translation: the translated view
		// of the stored message is mapped back exactly.
		both := []domain.AssistantMessage{{Role: "assistant", Content: "quote: " + note, Activity: []domain.AssistantActivityEvent{{Kind: "thinking", Text: "想法" + reasoningNote}}}}
		view := []domain.AssistantMessage{{Role: "assistant", Content: "quote: " + note, Activity: []domain.AssistantActivityEvent{{Kind: "thinking", Text: "想法" + note}}}}
		got := restoreTranscriptNotes(view, both)
		if got[0].Content != "quote: "+note || got[0].Activity[0].Text != "想法"+reasoningNote {
			t.Fatalf("%s mixed restore = %+v", lang, got[0])
		}
	}
}

// A conversation whose reply quotes the translated reasoning note keeps
// working: the next turn sent on the transcript read in English or
// Vietnamese matches the stored transcript instead of failing with 409.
func TestAssistantTurnAfterReplyQuotingReasoningNote(t *testing.T) {
	for _, lang := range []string{"zh", "en", "vi"} {
		t.Run(lang, func(t *testing.T) {
			h, owner := workbenchFixture(t)
			h.generate = func(context.Context, string, domain.User) (string, error) {
				return `{"message":"回复","drafts":[]}`, nil
			}
			id := "reasoning-note-quote"
			quote := "The note reads " + reasoningNoteTranslations["en"]
			session := domain.AssistantSession{ID: id, ProjectID: "workbench", Messages: []domain.AssistantMessage{
				{Role: "user", Content: "what does the note say?", CreatedAt: time.Now().UTC()},
				{Role: "assistant", Content: quote, CreatedAt: time.Now().UTC()},
			}}
			if err := h.repo.PutAssistantSession(owner.ID, session); err != nil {
				t.Fatal(err)
			}
			c, rec := workbenchContext(owner, http.MethodGet, "/api/assistant/sessions/"+id, bytes.NewBuffer(nil))
			c.Request.Header.Set("X-LoopForge-Language", lang)
			c.Params = gin.Params{{Key: "id", Value: id}}
			h.session(c)
			var opened domain.AssistantSession
			if err := json.Unmarshal(rec.Body.Bytes(), &opened); err != nil || rec.Code != http.StatusOK {
				t.Fatalf("open: %d %s", rec.Code, rec.Body.String())
			}
			messages := append(opened.Messages, domain.AssistantMessage{Role: "user", Content: "继续"})
			body, err := json.Marshal(gin.H{"projectId": "workbench", "sessionId": id, "clientRequestId": "quote-" + lang, "messages": messages})
			if err != nil {
				t.Fatal(err)
			}
			c, rec = workbenchContext(owner, http.MethodPost, "/api/assistant/generations", bytes.NewBuffer(body))
			c.Request.Header.Set("X-LoopForge-Language", lang)
			h.startGeneration(c)
			if rec.Code != http.StatusAccepted {
				t.Fatalf("send: %d %s", rec.Code, rec.Body.String())
			}
			stored := waitForCompletedGeneration(t, h, owner.ID, id)
			if len(stored.Messages) < 3 || stored.Messages[1].Content != quote {
				t.Fatalf("stored transcript = %+v", stored.Messages)
			}
		})
	}
}

// Saving a transcript read in English or Vietnamese keeps the Chinese
// reasoning note in storage.
func TestRestoreTranscriptNotesBeforeSaving(t *testing.T) {
	for lang, note := range reasoningNoteTranslations {
		messages := []domain.AssistantMessage{{Role: "assistant", Content: "答复", Activity: []domain.AssistantActivityEvent{{Kind: "thinking", Text: "想法" + note}}}}
		got := restoreTranscriptNotes(messages, nil)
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

// A reader who opened a saved session in English or Vietnamese sends the next
// turn on the transcript they read; the server matches and stores it with the
// Chinese reasoning note.
func TestAssistantTurnAfterTranslatedSessionRestoresReasoningNote(t *testing.T) {
	for _, lang := range []string{"zh", "en", "vi"} {
		t.Run(lang, func(t *testing.T) {
			h, owner := workbenchFixture(t)
			h.generate = func(context.Context, string, domain.User) (string, error) {
				return `{"message":"回复","drafts":[]}`, nil
			}
			id := "reasoning-note-turn"
			session := domain.AssistantSession{ID: id, ProjectID: "workbench", Messages: []domain.AssistantMessage{
				{Role: "user", Content: "hi", CreatedAt: time.Now().UTC()},
				{Role: "assistant", Content: "答复", Activity: []domain.AssistantActivityEvent{{Kind: "thinking", Text: "想法\n\n" + reasoningNote}}, CreatedAt: time.Now().UTC()},
			}}
			if err := h.repo.PutAssistantSession(owner.ID, session); err != nil {
				t.Fatal(err)
			}
			c, rec := workbenchContext(owner, http.MethodGet, "/api/assistant/sessions/"+id, bytes.NewBuffer(nil))
			c.Request.Header.Set("X-LoopForge-Language", lang)
			c.Params = gin.Params{{Key: "id", Value: id}}
			h.session(c)
			var opened domain.AssistantSession
			if err := json.Unmarshal(rec.Body.Bytes(), &opened); err != nil || rec.Code != http.StatusOK {
				t.Fatalf("open: %d %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(opened.Messages[1].Activity[0].Text, reasoningNoteTranslations[lang]) {
				t.Fatalf("opened transcript = %+v", opened.Messages[1].Activity)
			}
			messages := append(opened.Messages, domain.AssistantMessage{Role: "user", Content: "继续"})
			body, err := json.Marshal(gin.H{"projectId": "workbench", "sessionId": id, "clientRequestId": "next-" + lang, "messages": messages})
			if err != nil {
				t.Fatal(err)
			}
			c, rec = workbenchContext(owner, http.MethodPost, "/api/assistant/generations", bytes.NewBuffer(body))
			c.Request.Header.Set("X-LoopForge-Language", lang)
			h.startGeneration(c)
			if rec.Code != http.StatusAccepted {
				t.Fatalf("send: %d %s", rec.Code, rec.Body.String())
			}
			stored := waitForCompletedGeneration(t, h, owner.ID, id)
			if len(stored.Messages) < 3 || stored.Messages[1].Activity[0].Text != "想法\n\n"+reasoningNote {
				t.Fatalf("stored transcript = %+v", stored.Messages)
			}
		})
	}
}

// User messages are left as typed, even when they quote a translated note.
func TestRestoreTranscriptNotesKeepsUserMessages(t *testing.T) {
	typed := "why " + reasoningNoteTranslations["en"]
	messages := []domain.AssistantMessage{{Role: "user", Content: typed}}
	if got := restoreTranscriptNotes(messages, nil); got[0].Content != typed {
		t.Fatalf("user message changed: %q", got[0].Content)
	}
}

// Short suffix and infix patterns do not rewrite part of a node error or a
// deferral reason written by a tool or an agent; exact and anchored platform
// copy is still translated.
func TestRunViewKeepsFreeTextErrorsAsWritten(t *testing.T) {
	now := time.Now().UTC()
	run := i18nRunFixture(now)
	run.Nodes["build"].Error = "登录页面 已完成"
	run.Deferral = &domain.RunDeferral{NodeID: "build", Reason: "All tests completed", At: now}
	for _, lang := range []locale.Language{locale.English, locale.Vietnamese} {
		got := localizeRunNodes(run, lang)
		if got.Nodes["build"].Error != "登录页面 已完成" {
			t.Errorf("%s error = %q", lang, got.Nodes["build"].Error)
		}
		if got.Deferral.Reason != "All tests completed" {
			t.Errorf("%s deferral = %q", lang, got.Deferral.Reason)
		}
	}
	run.Nodes["build"].Error = "流水线已取消"
	if got := localizeRunNodes(run, locale.Vietnamese); got.Nodes["build"].Error == "流水线已取消" {
		t.Errorf("vi exact error not translated: %q", got.Nodes["build"].Error)
	}
}

// Older runs carry no recovery state; it is inferred from the stored Chinese
// or English text before that text is translated for the reader.
func TestRunViewInfersRecoveryStateBeforeTranslating(t *testing.T) {
	now := time.Now().UTC()
	cases := []struct {
		name string
		node domain.NodeRun
		want string
	}{
		{"retry", domain.NodeRun{NodeID: "build", Status: "waiting_approval", Activity: "对话轮次用尽，等待确认是否重试"}, domain.RunRecoveryRetryDecision},
		{"missing", domain.NodeRun{NodeID: "build", Status: "failed", Error: "未收到 submit_gate_result"}, domain.RunRecoveryMissingResult},
	}
	for _, tc := range cases {
		for _, lang := range []locale.Language{locale.Chinese, locale.English, locale.Vietnamese} {
			run := i18nRunFixture(now)
			node := tc.node
			run.Nodes = map[string]*domain.NodeRun{"build": &node}
			got := publicRun(localizeRunNodes(run, lang), false).Nodes["build"]
			if got.RecoveryState != tc.want {
				t.Errorf("%s/%s recoveryState = %q, want %q", tc.name, lang, got.RecoveryState, tc.want)
			}
			if node.RecoveryState != "" {
				t.Fatalf("stored node changed: %+v", node)
			}
		}
	}
}

// Every reason a schedule stores for a stuck prerequisite (in Chinese for zh
// jobs, in English for en jobs, and the English-only execution block reasons)
// is shown in the reader's language.
func TestScheduleStuckPrerequisiteReasonsHaveTranslations(t *testing.T) {
	reasons := [][2]string{
		{"前置需求已阻塞", "prerequisite is blocked"},
		{"前置需求已取消", domain.FrontierStuckCancelled},
		{"前置需求已被自动化忽略", "prerequisite is ignored by automation"},
		{"前置需求不使用 LOOP（sopMode=none）", "prerequisite does not use LOOP (sopMode=none)"},
		{"前置需求已锁定或已关闭", "prerequisite is locked or closed"},
		{"前置需求没有可用的 LOOP", "no LOOP resolves for the prerequisite"},
		{"前置需求已有 LOOP 任务（运行中、失败或等待审批）", "prerequisite already has a LOOP task (running, failed or waiting for approval)"},
		{"本次执行已达到单次最多触发数（maxDispatch）", "maxDispatch reached in this execution"},
		{"仓库基线冲突，暂停自动触发", "repository baseline is blocked"},
	}
	for _, r := range reasons {
		for _, stored := range r {
			blockers := []domain.ScheduleJobBlocker{{Kind: "other", Reason: "x", Stuck: []domain.ScheduleBlockerStuck{{IssueID: "p", Reason: stored}}}}
			if en := localizeScheduleBlockers(blockers, locale.English)[0].Stuck[0].Reason; en != r[1] {
				t.Errorf("en %q = %q, want %q", stored, en, r[1])
			}
			if vi := localizeScheduleBlockers(blockers, locale.Vietnamese)[0].Stuck[0].Reason; vi == r[0] || vi == r[1] {
				t.Errorf("vi %q not translated", stored)
			}
		}
	}
	for _, issue := range []domain.Issue{{Status: "closed", CloseSource: "external"}} {
		reason := issue.ExecutionBlockedReason()
		if reason == "" {
			t.Fatal("fixture issue is not blocked")
		}
		blockers := []domain.ScheduleJobBlocker{{Kind: "other", Stuck: []domain.ScheduleBlockerStuck{{IssueID: "p", Reason: reason}}}}
		if vi := localizeScheduleBlockers(blockers, locale.Vietnamese)[0].Stuck[0].Reason; vi == reason {
			t.Errorf("vi %q not translated", reason)
		}
	}
}

// When the alignment run for a baseline conflict fails to start, the stored
// reason is the conflict reason plus a Chinese separator and the start error;
// readers get every part in their display language, in the blocker and in the
// job's lastError, and the stored text is unchanged.
func TestScheduleBlockerAlignRunStartFailureFollowsDisplayLanguage(t *testing.T) {
	reason := "仓库基线冲突，暂停自动触发" + alignRunStartFailedSeparator + "流水线已取消"
	stored := []domain.ScheduleJobBlocker{{Kind: domain.ScheduleBlockerBaseline, RepositoryID: "repo", Reason: reason}}
	want := map[locale.Language]string{
		locale.Chinese:    reason,
		locale.English:    "repository baseline is blocked; failed to start the alignment run: LOOP canceled.",
		locale.Vietnamese: "baseline của kho đang bị chặn; không khởi động được Run căn chỉnh: LOOP đã bị huỷ.",
	}
	for lang, expected := range want {
		if got := localizeScheduleBlockers(stored, lang)[0].Reason; got != expected {
			t.Errorf("%s blocker reason = %q, want %q", lang, got, expected)
		}
		if got := localizeScheduleError(reason, stored, lang); got != expected {
			t.Errorf("%s lastError = %q, want %q", lang, got, expected)
		}
	}
	// An unknown start error stays as written; the platform copy around it is
	// still translated.
	stored[0].Reason = "仓库基线冲突，暂停自动触发" + alignRunStartFailedSeparator + "dial tcp: timeout"
	if got := localizeScheduleBlockers(stored, locale.English)[0].Reason; got != "repository baseline is blocked; failed to start the alignment run: dial tcp: timeout" {
		t.Errorf("en blocker reason with raw error = %q", got)
	}
	if stored[0].Reason != "仓库基线冲突，暂停自动触发"+alignRunStartFailedSeparator+"dial tcp: timeout" {
		t.Fatalf("stored blocker changed: %q", stored[0].Reason)
	}
}

// Short suffix and infix patterns ("%s 已完成", "%s completed") translate only
// the engine's node-name events. Any other event, a node's activity or skip
// reason, a stuck prerequisite's reason and a baseline blocker's reason may
// carry someone's own words and keep them as written.
func TestRunEventsAndReasonsKeepFreeTextAsWritten(t *testing.T) {
	now := time.Now().UTC()
	for _, lang := range []locale.Language{locale.English, locale.Vietnamese} {
		events := localizeRunEvents([]domain.RunEvent{
			{ID: "a", Type: "node.succeeded", Message: "构建 已完成", Timestamp: now},
			{ID: "b", Type: "node.feedback", Message: "登录页面 已完成", Timestamp: now},
			{ID: "c", Type: "node.feedback", Message: "All tests completed", Timestamp: now},
			{ID: "d", Type: "run.cancelled", Message: "流水线已取消", Timestamp: now},
		}, lang)
		if events[0].Message == "构建 已完成" {
			t.Errorf("%s node event not translated: %q", lang, events[0].Message)
		}
		if events[1].Message != "登录页面 已完成" || events[2].Message != "All tests completed" {
			t.Errorf("%s free-text events rewritten: %q / %q", lang, events[1].Message, events[2].Message)
		}
		if events[3].Message == "流水线已取消" {
			t.Errorf("%s exact event not translated: %q", lang, events[3].Message)
		}
		run := i18nRunFixture(now)
		run.Nodes["build"].Activity = "登录页面 已完成"
		run.Nodes["build"].SkipReason = "All tests completed"
		got := localizeRunNodes(run, lang).Nodes["build"]
		if got.Activity != "登录页面 已完成" || got.SkipReason != "All tests completed" {
			t.Errorf("%s activity/skip reason rewritten: %q / %q", lang, got.Activity, got.SkipReason)
		}
		blockers := localizeScheduleBlockers([]domain.ScheduleJobBlocker{{
			Kind: domain.ScheduleBlockerBaseline, RepositoryID: "repo", Reason: "登录页面 已完成",
			Stuck: []domain.ScheduleBlockerStuck{{Reason: "All tests completed"}},
		}}, lang)
		if blockers[0].Reason != "登录页面 已完成" || blockers[0].Stuck[0].Reason != "All tests completed" {
			t.Errorf("%s blocker reasons rewritten: %q / %q", lang, blockers[0].Reason, blockers[0].Stuck[0].Reason)
		}
		if tel := localizeTelemetryEvent(domain.TelemetryEvent{Category: "lifecycle", Message: "登录页面 已完成"}, lang); tel.Message != "登录页面 已完成" {
			t.Errorf("%s telemetry rewritten: %q", lang, tel.Message)
		}
	}
}

// A user message is what a person typed: a note it quotes is neither
// translated on read nor rewritten on send. Assistant messages still get
// the note in the reader's language.
func TestTranscriptJSONLeavesUserMessagesAsTyped(t *testing.T) {
	session := domain.AssistantSession{ID: "s", Messages: []domain.AssistantMessage{
		{Role: "user", Content: "what is " + reasoningNote},
		{Role: "assistant", Content: "答复", Activity: []domain.AssistantActivityEvent{{Kind: "thinking", Text: "想法" + reasoningNote}}},
	}}
	for _, lang := range []string{"en", "vi"} {
		raw, err := transcriptJSON(session, locale.Language(lang))
		if err != nil {
			t.Fatal(err)
		}
		var decoded domain.AssistantSession
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("%s: %v", lang, err)
		}
		if decoded.Messages[0].Content != "what is "+reasoningNote {
			t.Errorf("%s user message translated: %q", lang, decoded.Messages[0].Content)
		}
		if decoded.Messages[1].Activity[0].Text != "想法"+reasoningNoteTranslations[lang] {
			t.Errorf("%s assistant note = %q", lang, decoded.Messages[1].Activity[0].Text)
		}
	}
}

// An echoed message that equals its stored counterpart once notes are
// normalized is the stored message: a user message quoting a translated note
// and an assistant reply quoting the English note while carrying the Chinese
// one both come back exactly as stored.
func TestRestoreTranscriptNotesKeepsStoredMessageOnNormalizedMatch(t *testing.T) {
	stored := []domain.AssistantMessage{
		{Role: "user", Content: "why " + reasoningNote},
		{Role: "assistant", Content: "quote: " + reasoningNoteTranslations["en"], Activity: []domain.AssistantActivityEvent{{Kind: "thinking", Text: "想法" + reasoningNote}}},
	}
	for _, lang := range []string{"en", "vi"} {
		note := reasoningNoteTranslations[lang]
		// An older client that read the user message translated.
		echoed := []domain.AssistantMessage{
			{Role: "user", Content: "why " + note},
			{Role: "assistant", Content: "quote: " + reasoningNoteTranslations["en"], Activity: []domain.AssistantActivityEvent{{Kind: "thinking", Text: "想法" + note}}},
		}
		got := restoreTranscriptNotes(echoed, stored)
		for i := range stored {
			a, _ := json.Marshal(got[i])
			b, _ := json.Marshal(stored[i])
			if string(a) != string(b) {
				t.Errorf("%s message %d = %s, want %s", lang, i, a, b)
			}
		}
	}
}

// GET then send: a user message quoting the Chinese note and a reply quoting
// the English note keep the conversation usable in every display language.
func TestAssistantTurnAfterMessagesQuotingReasoningNote(t *testing.T) {
	for _, lang := range []string{"zh", "en", "vi"} {
		t.Run(lang, func(t *testing.T) {
			h, owner := workbenchFixture(t)
			h.generate = func(context.Context, string, domain.User) (string, error) {
				return `{"message":"回复","drafts":[]}`, nil
			}
			id := "reasoning-note-user-quote"
			userQuote := "what does " + reasoningNote + " mean?"
			replyQuote := "It reads " + reasoningNoteTranslations["en"]
			session := domain.AssistantSession{ID: id, ProjectID: "workbench", Messages: []domain.AssistantMessage{
				{Role: "user", Content: userQuote, CreatedAt: time.Now().UTC()},
				{Role: "assistant", Content: replyQuote, Activity: []domain.AssistantActivityEvent{{Kind: "thinking", Text: "想法\n\n" + reasoningNote}}, CreatedAt: time.Now().UTC()},
			}}
			if err := h.repo.PutAssistantSession(owner.ID, session); err != nil {
				t.Fatal(err)
			}
			c, rec := workbenchContext(owner, http.MethodGet, "/api/assistant/sessions/"+id, bytes.NewBuffer(nil))
			c.Request.Header.Set("X-LoopForge-Language", lang)
			c.Params = gin.Params{{Key: "id", Value: id}}
			h.session(c)
			var opened domain.AssistantSession
			if err := json.Unmarshal(rec.Body.Bytes(), &opened); err != nil || rec.Code != http.StatusOK {
				t.Fatalf("open: %d %s", rec.Code, rec.Body.String())
			}
			if opened.Messages[0].Content != userQuote {
				t.Fatalf("user message read as %q", opened.Messages[0].Content)
			}
			messages := append(opened.Messages, domain.AssistantMessage{Role: "user", Content: "继续"})
			body, err := json.Marshal(gin.H{"projectId": "workbench", "sessionId": id, "clientRequestId": "user-quote-" + lang, "messages": messages})
			if err != nil {
				t.Fatal(err)
			}
			c, rec = workbenchContext(owner, http.MethodPost, "/api/assistant/generations", bytes.NewBuffer(body))
			c.Request.Header.Set("X-LoopForge-Language", lang)
			h.startGeneration(c)
			if rec.Code != http.StatusAccepted {
				t.Fatalf("send: %d %s", rec.Code, rec.Body.String())
			}
			stored := waitForCompletedGeneration(t, h, owner.ID, id)
			if len(stored.Messages) < 3 || stored.Messages[0].Content != userQuote || stored.Messages[1].Content != replyQuote || stored.Messages[1].Activity[0].Text != "想法\n\n"+reasoningNote {
				t.Fatalf("stored transcript = %+v", stored.Messages)
			}
		})
	}
}

// Gate and confirmation messages carry a gate name, a decision or an
// agent's detail after their label: the label is translated and the name
// kept as written, whether the run stored Chinese or English copy.
func TestGateMessagesWithNameOrDetailFollowDisplayLanguage(t *testing.T) {
	now := time.Now().UTC()
	want := map[locale.Language][]string{
		locale.English: {
			"Awaiting human verification: 登录 Gate 已完成",
			"The agent requested human confirmation: 请确认 deploy",
			"Awaiting human verification: Smoke",
		},
		locale.Vietnamese: {
			"Đang chờ con người xác minh: 登录 Gate 已完成",
			"Agent yêu cầu con người xác nhận: 请确认 deploy",
			"Đang chờ con người xác minh: Smoke",
		},
	}
	for lang, expected := range want {
		events := localizeRunEvents([]domain.RunEvent{
			{ID: "a", Type: "gate.waiting", Message: "等待人工验证：登录 Gate 已完成", Timestamp: now},
			{ID: "b", Type: "gate.waiting", Message: "Agent 请求人工确认：请确认 deploy", Timestamp: now},
			{ID: "c", Type: "gate.waiting", Message: "Waiting for manual verification: Smoke", Timestamp: now},
		}, lang)
		for i, event := range events {
			if event.Message != expected[i] {
				t.Errorf("%s event %d = %q, want %q", lang, i, event.Message, expected[i])
			}
		}
		if got := localizeRunEvent(domain.RunEvent{Type: "gate.waiting", Message: "The agent requested human confirmation.：Check it"}, lang).Message; !strings.HasSuffix(got, ": Check it") || strings.Contains(got, "：") {
			t.Errorf("%s en-run confirmation = %q", lang, got)
		}
	}
	tel := map[locale.Language]map[string]string{
		locale.English:    {"门禁开始：lint 已完成": "Gate started: lint 已完成", "门禁通过：lint": "Gate passed: lint", "Gate failed: lint": "Gate failed: lint", "收到 Agent 节点终态：pass": "Agent node result received: pass"},
		locale.Vietnamese: {"门禁开始：lint 已完成": "Bắt đầu cổng duyệt: lint 已完成", "门禁通过：lint": "Cổng duyệt đã đạt: lint", "Gate failed: lint": "Cổng duyệt không đạt: lint", "收到 Agent 节点终态：pass": "Đã nhận kết quả nút agent: pass"},
	}
	names := map[string]string{"门禁开始：lint 已完成": "process.started", "门禁通过：lint": "gate.mr.passed", "Gate failed: lint": "process.finished", "收到 Agent 节点终态：pass": "gate.submit.received"}
	for lang, cases := range tel {
		for message, expected := range cases {
			got := localizeTelemetryEvent(domain.TelemetryEvent{Category: "process", Name: names[message], Message: message}, lang).Message
			if got != expected {
				t.Errorf("%s telemetry %q = %q, want %q", lang, message, got, expected)
			}
		}
	}
	// Chinese readers keep the stored copy.
	if got := localizeRunEvents([]domain.RunEvent{{Type: "gate.waiting", Message: "等待人工验证：登录"}}, locale.Chinese)[0].Message; got != "等待人工验证：登录" {
		t.Errorf("zh event = %q", got)
	}
}

// The status word of a script completion message is catalog copy as well.
func TestScriptCompletionStatusFollowsDisplayLanguage(t *testing.T) {
	cases := []struct {
		lang          locale.Language
		message, want string
	}{
		{locale.English, "Shell 脚本执行成功 · 12 ms · 输出 3 bytes", "Shell script: Succeeded · 12 ms · 3 output bytes"},
		{locale.English, "Python 脚本执行失败 · 5 ms · 输出 0 bytes", "Python script: Failed · 5 ms · 0 output bytes"},
		{locale.Vietnamese, "Shell 脚本执行成功 · 12 ms · 输出 3 bytes", "Tập lệnh Shell: Thành công · 12 ms · 3 B đầu ra"},
		{locale.Vietnamese, "Shell script: Failed · 12 ms · 3 output bytes", "Tập lệnh Shell: Thất bại · 12 ms · 3 B đầu ra"},
		{locale.Chinese, "Shell 脚本执行成功 · 12 ms · 输出 3 bytes", "Shell 脚本执行成功 · 12 ms · 输出 3 bytes"},
	}
	for _, tc := range cases {
		got := localizeTelemetryEvent(domain.TelemetryEvent{Category: "script", Name: "script.completed", Message: tc.message}, tc.lang).Message
		if got != tc.want {
			t.Errorf("%s %q = %q, want %q", tc.lang, tc.message, got, tc.want)
		}
	}
	run := i18nRunFixture(time.Now().UTC())
	run.Nodes["build"].Output = "# 脚本执行结果\n\n- 语言：Shell\n- 状态：成功\n- 耗时：7 ms\n- 标准输出：无\n"
	got := localizeRunNodes(run, locale.English).Nodes["build"].Output
	if want := "# Script result\n\n- Language: Shell\n- Status: Succeeded\n- Duration: 7 ms\n- Standard output: None\n"; got != want {
		t.Errorf("script result output = %q, want %q", got, want)
	}
}

// Node started and completed events keep the node name as written, even
// when the name contains catalog copy or the event's own suffix.
func TestNodeEventsKeepNodeNamesIntact(t *testing.T) {
	now := time.Now().UTC()
	cases := []struct {
		lang                locale.Language
		typ, message, want string
	}{
		{locale.English, "node.started", "流水线已取消 开始执行", "流水线已取消 started"},
		{locale.English, "node.succeeded", "运行 构建 已完成", "运行 构建 completed"},
		{locale.English, "node.succeeded", "A 已完成 B 已完成", "A 已完成 B completed"},
		{locale.English, "node.succeeded", "Web 已跳过（非前端仓库）", "Web skipped (no frontend project)"},
		{locale.English, "sop.started", "拆分 启动子流程 子 启动子流程 run-42", "拆分 启动子流程 子 started child LOOP run-42"},
		{locale.Vietnamese, "node.started", "Build: deploy started", "Build: deploy bắt đầu chạy"},
		{locale.Vietnamese, "node.succeeded", "运行 构建 已完成", "运行 构建 đã hoàn tất"},
		{locale.Vietnamese, "sop.started", "Split started child LOOP run-42", "Split khởi chạy LOOP con run-42"},
	}
	for _, tc := range cases {
		got := localizeRunEvent(domain.RunEvent{Type: tc.typ, Message: tc.message, Timestamp: now}, tc.lang).Message
		if got != tc.want {
			t.Errorf("%s %s %q = %q, want %q", tc.lang, tc.typ, tc.message, got, tc.want)
		}
	}
}
