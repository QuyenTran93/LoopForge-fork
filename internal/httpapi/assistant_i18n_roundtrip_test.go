package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/locale"

	"github.com/gin-gonic/gin"
)

// Saved failures reach the client in its display language. Sending the
// transcript back (the next message, or a session save) must still match
// the stored copy, and the stored failure must never become the translation.
func TestAssistantLocalizedFailureTranscriptCanBeSentBack(t *testing.T) {
	stored := map[string]domain.AssistantFailure{
		"zh": {Code: "WORKSPACE_LEASE_LOST", Phase: "server", Message: "会话工作区续租失败，生成已中断", Suggestion: "检查已执行操作及工作区状态后再重试；可下载诊断信息排查。"},
		"en": {Code: "EXECUTION_TIMEOUT", Phase: "execution", Message: "The assistant timed out.", Suggestion: "Check any operations already completed before retrying. Download the diagnostics if the problem persists."},
	}
	unfinished := map[string]string{"zh": "生成未完成", "en": assistantReplyStoppedEnglish}
	for storedLang, failure := range stored {
		for _, lang := range []string{"zh", "en", "vi"} {
			t.Run(storedLang+"-stored/"+lang, func(t *testing.T) {
				h, owner := workbenchFixture(t)
				h.generate = func(context.Context, string, domain.User) (string, error) {
					return `{"message":"ok","drafts":[]}`, nil
				}
				const id = "chat-localized-failure"
				saved := failure
				if err := h.repo.PutAssistantSession(owner.ID, domain.AssistantSession{ID: id, Title: "i18n", ProjectID: "workbench", Messages: []domain.AssistantMessage{
					{Role: "user", Content: "hello"},
					{Role: "assistant", Content: "partial", Failure: &saved, Unfinished: unfinished[storedLang]},
				}}); err != nil {
					t.Fatal(err)
				}
				call := func(method, path string, body []byte, handler gin.HandlerFunc) (int, []byte) {
					c, rec := workbenchContext(owner, method, path, bytes.NewBuffer(body))
					c.Request.Header.Set("X-LoopForge-Language", lang)
					c.Params = gin.Params{{Key: "id", Value: id}}
					handler(c)
					return rec.Code, rec.Body.Bytes()
				}
				code, body := call("GET", "/api/assistant/sessions/"+id, nil, h.session)
				var view domain.AssistantSession
				if code != http.StatusOK || json.Unmarshal(body, &view) != nil || len(view.Messages) != 2 || view.Messages[1].Failure == nil {
					t.Fatalf("GET: %d %s", code, body)
				}
				if lang != "zh" && lang != storedLang && view.Messages[1].Failure.Message == failure.Message {
					t.Fatalf("GET did not localize the failure: %+v", view.Messages[1].Failure)
				}
				if lang != "zh" && lang != storedLang && view.Messages[1].Unfinished == unfinished[storedLang] {
					t.Fatalf("GET did not localize the unfinished note: %q", view.Messages[1].Unfinished)
				}
				// Session save with the echoed transcript.
				put, _ := json.Marshal(view)
				if code, body := call("PUT", "/api/assistant/sessions/"+id, put, h.session); code != http.StatusOK {
					t.Fatalf("PUT echoed transcript: %d %s", code, body)
				}
				// Next message with the echoed transcript.
				messages := append(view.Messages, domain.AssistantMessage{Role: "user", Content: "again"})
				send, _ := json.Marshal(map[string]any{"projectId": "workbench", "sessionId": id, "messages": messages})
				if code, body := call("POST", "/api/assistant/generations", send, h.startGeneration); code != http.StatusAccepted {
					t.Fatalf("send after GET: %d %s", code, body)
				}
				deadline := time.Now().Add(5 * time.Second)
				for {
					if g, _ := h.repo.AssistantGeneration(owner.ID, id); g.Status == "completed" || g.Status == "failed" {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("generation did not finish")
					}
					time.Sleep(20 * time.Millisecond)
				}
				after, _ := h.repo.AssistantSession(owner.ID, id)
				if len(after.Messages) < 3 || after.Messages[1].Failure == nil || *after.Messages[1].Failure != failure || after.Messages[1].Unfinished != unfinished[storedLang] {
					t.Fatalf("stored failure changed: %+v", after.Messages)
				}
			})
		}
	}
}

func TestRestoreAssistantFailuresKeepsStoredCopy(t *testing.T) {
	stored := []domain.AssistantMessage{
		{Role: "user", Content: "q"},
		{Role: "assistant", Content: "a", Failure: &domain.AssistantFailure{Code: "X", Message: "原文"}},
	}
	sent := []domain.AssistantMessage{
		{Role: "user", Content: "q"},
		{Role: "assistant", Content: "a", Failure: &domain.AssistantFailure{Code: "X", Message: "translated"}},
		{Role: "assistant", Content: "b", Failure: &domain.AssistantFailure{Code: "Y", Message: "new"}},
	}
	restoreAssistantFailures(sent, stored)
	if sent[1].Failure.Message != "原文" || sent[1].Failure == stored[1].Failure || sent[2].Failure.Message != "new" {
		t.Fatalf("restore: %+v", sent)
	}
}

// The CLI install and API key sentences keep the shape the chat client
// parses (chatbot/src/cli-install.jsx, chatbot/src/credentials.js) for every
// reader, whether stored in Chinese or in English.
func TestAssistantActionSentencesStayParseable(t *testing.T) {
	cliInstall := regexp.MustCompile(`^(.+) \(([a-z0-9-]+)\) is not installed on this server\. Install it to use it in this conversation\.`)
	cliInstallZh := regexp.MustCompile(`^(.+)（([a-z0-9-]+)）没有安装在当前服务器上。安装后即可在对话里使用。`)
	credential := regexp.MustCompile(`(?i)Codex[^。\n]{0,64}(?:API Key|\b40[13]\b)`)
	missing := assistantCLIMissingError{engine: "kimi", binary: "kimi"}
	key := assistantCredentialError{engine: assistantEngineCodex, status: http.StatusUnauthorized}
	cases := []struct {
		name    string
		failure domain.AssistantFailure
		zh, en  *regexp.Regexp
	}{
		{"cli zh", domain.AssistantFailure{Code: "CLI_NOT_INSTALLED", Message: missing.Error()}, cliInstallZh, cliInstall},
		{"cli en", domain.AssistantFailure{Code: "CLI_NOT_INSTALLED", Message: missing.english()}, cliInstall, cliInstall},
		{"key zh", domain.AssistantFailure{Code: "AUTHENTICATION_FAILED", Message: key.Error()}, regexp.MustCompile(`Codex API Key`), credential},
		{"key en", domain.AssistantFailure{Code: "AUTHENTICATION_FAILED", Message: key.english()}, credential, credential},
	}
	for _, tc := range cases {
		for _, lang := range []locale.Language{locale.Chinese, locale.English, locale.Vietnamese} {
			got := localizeAssistantFailure(lang, tc.failure).Message
			want := tc.en
			if lang == locale.Chinese {
				want = tc.zh
			}
			if !want.MatchString(got) {
				t.Fatalf("%s/%s: %q is not parseable", tc.name, lang, got)
			}
		}
	}
}

// English-stored copy a Vietnamese reader receives is translated: plain
// catalog sentences, code fallbacks, the stop text and formatted catalog
// patterns.
func TestAssistantEnglishStoredCopyReachesVietnamese(t *testing.T) {
	for _, en := range []string{
		"The reply was stopped.",
		"The assistant timed out.",
		"The assistant could not complete this reply. See the diagnostic report for details.",
		"Check any operations already completed before retrying. Download the diagnostics if the problem persists.",
		"Another request is already running in this conversation.",
		"Generation was canceled or timed out. Try again.",
	} {
		got, ok := localizedAssistantCopy(locale.Vietnamese, en)
		if !ok || looksEnglish(got) {
			t.Fatalf("%q -> %q (%v)", en, got, ok)
		}
	}
	key := "%s 在第 %d 页拒绝了 API Key（HTTP %d）"
	enFormat := locale.CatalogEntries(locale.English)[key]
	viFormat := locale.CatalogEntries(locale.Vietnamese)[key]
	if enFormat == "" || viFormat == "" {
		t.Skip("catalog pattern missing")
	}
	got, ok := localizedAssistantCopy(locale.Vietnamese, assistantFillFormat(enFormat, []string{"Gitee", "3", "401"}))
	if want := assistantFillFormat(viFormat, []string{"Gitee", "3", "401"}); !ok || got != want {
		t.Fatalf("formatted pattern: %q, want %q", got, want)
	}
	// English the catalog cannot map is kept rather than replaced.
	raw := domain.AssistantFailure{Code: "CLI_EXIT_NONZERO", Message: "codex: unexpected token at line 3"}
	if got := localizeAssistantFailure(locale.Vietnamese, raw); got.Message != raw.Message {
		t.Fatalf("unmapped English replaced: %q", got.Message)
	}
}
