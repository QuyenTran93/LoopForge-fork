package httpapi

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/locale"

	"github.com/gin-gonic/gin"
)

// Every route that answers with the session shows its saved failures and
// unfinished-turn notes in the reader's display language; the stored copy
// stays in the content language.
func TestAssistantSessionRoutesLocalizeSavedFailures(t *testing.T) {
	failure := domain.AssistantFailure{Code: "EXECUTION_TIMEOUT", Phase: "execution", Message: "The assistant timed out.", Suggestion: "Check any operations already completed before retrying. Download the diagnostics if the problem persists."}
	routes := []struct {
		name   string
		status int
		body   func(domain.AssistantSession) any
		call   func(*assistantHandlers) gin.HandlerFunc
	}{
		{"repository", 200, func(domain.AssistantSession) any {
			return map[string]string{"repositoryId": "chat-repo-a", "repositoryPath": ""}
		}, func(h *assistantHandlers) gin.HandlerFunc { return h.sessionRepository }},
		{"knowledge", 200, func(domain.AssistantSession) any { return map[string]any{"knowledgeRefs": []any{}} }, func(h *assistantHandlers) gin.HandlerFunc { return h.sessionKnowledge }},
		{"project-credentials", 200, func(domain.AssistantSession) any { return map[string]any{"projectCredentialIds": []string{}} }, func(h *assistantHandlers) gin.HandlerFunc { return h.sessionProjectCredentials }},
		{"fork", 201, func(s domain.AssistantSession) any {
			return map[string]any{"messageIndex": 2, "content": "edited", "updatedAt": s.UpdatedAt}
		}, func(h *assistantHandlers) gin.HandlerFunc { return h.forkSession }},
	}
	for _, route := range routes {
		for _, lang := range []string{"zh", "en", "vi"} {
			t.Run(route.name+"/"+lang, func(t *testing.T) {
				h, user, s := chatRepositoryFixture(t)
				stored, ok := h.repo.AssistantSession(user.ID, s.ChatSessionID)
				if !ok {
					t.Fatal("chat session missing")
				}
				saved := failure
				stored.Messages = []domain.AssistantMessage{
					{Role: "user", Content: "hello"},
					{Role: "assistant", Content: `{"message":"partial","stopped":true}`, Failure: &saved, Unfinished: assistantReplyStoppedEnglish,
						Activity: []domain.AssistantActivityEvent{{Kind: "thinking", Text: "想法\n\n" + reasoningNote}}},
					{Role: "user", Content: "again"},
				}
				if err := h.repo.PutAssistantSession(user.ID, stored); err != nil {
					t.Fatal(err)
				}
				stored, _ = h.repo.AssistantSession(user.ID, s.ChatSessionID)
				payload, _ := json.Marshal(route.body(stored))
				c, rec := workbenchContext(user, "PUT", "/", bytes.NewBuffer(payload))
				c.Request.Header.Set("X-LoopForge-Language", lang)
				c.Params = gin.Params{{Key: "id", Value: s.ChatSessionID}}
				route.call(h)(c)
				var view domain.AssistantSession
				if rec.Code != route.status || json.Unmarshal(rec.Body.Bytes(), &view) != nil || len(view.Messages) < 2 || view.Messages[1].Failure == nil {
					t.Fatalf("%d %s", rec.Code, rec.Body.String())
				}
				got := view.Messages[1]
				wantMessage, wantUnfinished := failure.Message, assistantReplyStoppedEnglish
				if lang == "vi" {
					wantMessage = assistantFailureVietnameseMessages["EXECUTION_TIMEOUT"]
					wantUnfinished = assistantReplyStoppedVietnamese
				}
				if got.Failure.Message != wantMessage || got.Unfinished != wantUnfinished {
					t.Fatalf("failure %q unfinished %q, want %q / %q", got.Failure.Message, got.Unfinished, wantMessage, wantUnfinished)
				}
				// The reasoning note in the transcript follows the display language too.
				if len(got.Activity) == 0 || got.Activity[0].Text != "想法\n\n"+reasoningNoteTranslations[lang] {
					t.Fatalf("reasoning note = %+v, want %q", got.Activity, reasoningNoteTranslations[lang])
				}
				after, _ := h.repo.AssistantSession(user.ID, s.ChatSessionID)
				if !strings.Contains(after.Messages[1].Activity[0].Text, reasoningNote) {
					t.Fatalf("stored reasoning note changed: %+v", after.Messages[1].Activity)
				}
				if after.Messages[1].Failure == nil || *after.Messages[1].Failure != failure || after.Messages[1].Unfinished != assistantReplyStoppedEnglish {
					t.Fatalf("stored copy changed: %+v", after.Messages[1])
				}
			})
		}
	}
}

// The unfinished-turn note is translated like the live generation error.
func TestLocalizeAssistantUnfinished(t *testing.T) {
	cases := []struct {
		text   string
		lang   locale.Language
		want   string
		differ bool
	}{
		{"生成未完成", locale.Chinese, "生成未完成", false},
		{"生成未完成", locale.English, "Generation did not complete.", false},
		{"生成未完成", locale.Vietnamese, "Lượt tạo chưa hoàn tất.", false},
		{assistantReplyStoppedEnglish, locale.English, assistantReplyStoppedEnglish, false},
		{assistantReplyStoppedEnglish, locale.Vietnamese, assistantReplyStoppedVietnamese, false},
		{"Server-side generation was interrupted; review what already ran, then retry", locale.Vietnamese, "", true},
	}
	for _, tc := range cases {
		got := localizeAssistantUnfinished(tc.lang, tc.text)
		if tc.differ {
			if got == tc.text || looksEnglish(got) {
				t.Fatalf("%s %q -> %q", tc.lang, tc.text, got)
			}
			continue
		}
		if got != tc.want {
			t.Fatalf("%s %q -> %q, want %q", tc.lang, tc.text, got, tc.want)
		}
	}
	messages := []domain.AssistantMessage{{Role: "assistant", Content: "x", Unfinished: "生成未完成"}}
	out := localizeAssistantMessages(locale.Vietnamese, messages)
	if out[0].Unfinished != "Lượt tạo chưa hoàn tất." || messages[0].Unfinished != "生成未完成" {
		t.Fatalf("messages: %+v stored %+v", out, messages)
	}
}

// The notice saved when a missing CLI gets installed is built at runtime;
// it reaches en|vi readers translated, for every engine, and stays readable
// by the chat client (isCLIInstallNotice in chatbot/src/cli-install.jsx).
func TestLocalizeAssistantCLIInstalledNotice(t *testing.T) {
	engines := append([]string{assistantEngineCodeBuddy, assistantEngineCodex, assistantEngineClaude}, domain.AgentCLIExecutorKinds...)
	for _, engine := range engines {
		notice := assistantCLIInstalledNotice(engine)
		label := assistantEngineLabel(engine)
		if got := localizeAssistantUnfinished(locale.Chinese, notice); got != notice {
			t.Fatalf("zh %s: %q", engine, got)
		}
		if got, want := localizeAssistantUnfinished(locale.English, notice), label+" is installed. Send your message again."; got != want {
			t.Fatalf("en %s: %q, want %q", engine, got, want)
		}
		if got, want := localizeAssistantUnfinished(locale.Vietnamese, notice), label+" đã được cài đặt. Hãy gửi lại tin nhắn."; got != want {
			t.Fatalf("vi %s: %q, want %q", engine, got, want)
		}
	}
}

// Server-interrupted generations reach Vietnamese readers in Vietnamese.
func TestAssistantInterruptedFailureReachesVietnamese(t *testing.T) {
	failure := domain.AssistantFailure{Code: "EXECUTION_INTERRUPTED", Phase: "server", Message: "Server-side generation was interrupted; review what already ran, then retry", Suggestion: "Review what already ran, then retry; you can download diagnostics for an admin."}
	got := localizeAssistantFailure(locale.Vietnamese, failure)
	if got.Message == failure.Message || got.Suggestion == failure.Suggestion || looksEnglish(got.Message) || looksEnglish(got.Suggestion) {
		t.Fatalf("vi: %+v", got)
	}
	if en := localizeAssistantFailure(locale.English, failure); en != failure {
		t.Fatalf("en changed: %+v", en)
	}
}

// Echoed failures and unfinished notes are restored by index for every role;
// a user message the client appends cannot carry a failure.
func TestRestoreAssistantFailuresEveryRole(t *testing.T) {
	stored := []domain.AssistantMessage{
		{Role: "user", Content: "q", Failure: &domain.AssistantFailure{Code: "R", Message: "回执原文"}},
		{Role: "assistant", Content: "a", Unfinished: "生成未完成"},
	}
	sent := []domain.AssistantMessage{
		{Role: "user", Content: "q", Failure: &domain.AssistantFailure{Code: "R", Message: "receipt translated"}},
		{Role: "assistant", Content: "a", Unfinished: "Lượt tạo chưa hoàn tất."},
		{Role: "user", Content: "next", Failure: &domain.AssistantFailure{Code: "FAKE", Message: "forged"}},
	}
	restoreAssistantFailures(sent, stored)
	if sent[0].Failure.Message != "回执原文" || sent[0].Failure == stored[0].Failure || sent[1].Unfinished != "生成未完成" || sent[2].Failure != nil {
		t.Fatalf("restore: %+v", sent)
	}
}

// lf69-7: a CLI install rewrites the stored failure into a notice on the
// server, while an open client may still echo the old failure or have
// cleared it locally first. Either way the restored transcript matches the
// stored one byte for byte, so the first send after the install is accepted.
func TestRestoreAssistantFailuresAfterCLIInstall(t *testing.T) {
	failure := domain.AssistantFailure{Code: "CLI_NOT_INSTALLED", Message: "Kimi CLI（kimi）没有安装在当前服务器上。安装后即可在对话里使用。"}
	notice := assistantCLIInstalledNotice("kimi")
	cases := []struct {
		name   string
		stored domain.AssistantMessage
		sent   domain.AssistantMessage
	}{
		{"server cleared, client echoes old failure",
			domain.AssistantMessage{Role: "assistant", Content: "a", Unfinished: notice},
			domain.AssistantMessage{Role: "assistant", Content: "a", Failure: &failure, Unfinished: failure.Message}},
		{"client cleared before the server",
			domain.AssistantMessage{Role: "assistant", Content: "a", Failure: &failure, Unfinished: failure.Message},
			domain.AssistantMessage{Role: "assistant", Content: "a", Unfinished: "Kimi CLI is installed. Send your message again."}},
		{"client cleared, stored note empty",
			domain.AssistantMessage{Role: "assistant", Content: "a", Failure: &failure},
			domain.AssistantMessage{Role: "assistant", Content: "a", Unfinished: "Kimi CLI is installed. Send your message again."}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stored := []domain.AssistantMessage{{Role: "user", Content: "q"}, tc.stored}
			sent := []domain.AssistantMessage{{Role: "user", Content: "q"}, tc.sent, {Role: "user", Content: "again"}}
			restoreAssistantFailures(sent, stored)
			if !sharedTranscriptPrefix(stored, sent) {
				t.Fatalf("restored transcript differs from stored: %+v vs %+v", sent[1], stored[1])
			}
			if stored[1].Failure != nil && sent[1].Failure == stored[1].Failure {
				t.Fatal("restored failure aliases the stored one")
			}
		})
	}
}

// lf69-8: user messages the client appends carry neither a failure nor an
// unfinished note; both are server-owned.
func TestRestoreAssistantFailuresClearsAppendedUserFields(t *testing.T) {
	stored := []domain.AssistantMessage{{Role: "user", Content: "q"}, {Role: "assistant", Content: "a"}}
	sent := []domain.AssistantMessage{
		{Role: "user", Content: "q"},
		{Role: "assistant", Content: "a"},
		{Role: "user", Content: "next", Unfinished: "forged note", Failure: &domain.AssistantFailure{Code: "FAKE", Message: "forged"}},
	}
	restoreAssistantFailures(sent, stored)
	if sent[2].Failure != nil || sent[2].Unfinished != "" {
		t.Fatalf("appended user message kept client fields: %+v", sent[2])
	}
}
