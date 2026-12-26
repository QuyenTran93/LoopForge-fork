package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/locale"
	"agentflow/internal/runtime"

	"github.com/gin-gonic/gin"
)

// Failures are classified in the content language, which is English for a
// Vietnamese reader. Each one must still reach that reader in Vietnamese.
func TestAssistantContentLanguageFailuresReachVietnamese(t *testing.T) {
	content := locale.WithContext(context.Background(), locale.Vietnamese.Content())
	display := locale.WithContext(context.Background(), locale.Vietnamese)
	deadline, cancel := context.WithTimeout(content, 0)
	defer cancel()
	<-deadline.Done()
	errs := map[string]error{
		"default":    errors.New("exit status 1"),
		"quota":      errors.New("insufficient_quota"),
		"rate limit": errors.New("HTTP 429 too many requests"),
		"turns":      runtime.ErrMaxTurns,
		"busy":       errAssistantNativeBusy,
		"credential": assistantCredentialError{engine: assistantEngineCodeBuddy, status: http.StatusUnauthorized},
		"cli":        assistantCLIMissingError{engine: "claude", binary: "claude"},
	}
	for name, err := range errs {
		t.Run(name, func(t *testing.T) {
			stored := classifyAssistantFailure(content, err)
			if locale.ContainsHan(stored.Message) {
				t.Fatalf("content-language copy is Chinese: %q", stored.Message)
			}
			got := localizeAssistantFailure(locale.Vietnamese, stored)
			if name == "credential" || name == "cli" {
				// The chat client parses these sentences for its API key and
				// CLI install actions, so they keep their English form.
				if got.Message != stored.Message {
					t.Fatalf("vi reader lost the action sentence: %q, stored %q", got.Message, stored.Message)
				}
			} else if looksEnglish(got.Message) {
				t.Fatalf("vi reader got English: %q", got.Message)
			}
			if looksEnglish(got.Suggestion) {
				t.Fatalf("vi reader got an English suggestion: %q", got.Suggestion)
			}
			if got.Code != stored.Code || got.Phase != stored.Phase || got.StatusCode != stored.StatusCode {
				t.Fatalf("structured fields changed: %+v", got)
			}
			// Catalog-known copy matches what the classifier writes for a
			// Vietnamese display context.
			if name == "default" || name == "quota" || name == "turns" {
				want := classifyAssistantFailure(display, err)
				if got.Message != want.Message || got.Suggestion != want.Suggestion {
					t.Fatalf("vi = %q / %q, want %q / %q", got.Message, got.Suggestion, want.Message, want.Suggestion)
				}
			}
			if en := localizeAssistantFailure(locale.English, stored); en != stored {
				t.Fatalf("en reader's content-language copy changed: %+v", en)
			}
		})
	}
	// The deadline failure written by executeGeneration.
	timeout := classifyAssistantFailure(deadline, deadline.Err())
	timeout.Message = "生成超时"
	g := localizeAssistantGeneration(locale.Vietnamese.Content(), domain.AssistantGeneration{Status: "failed", Error: timeout.Message, Failure: &timeout})
	out := localizeAssistantGeneration(locale.Vietnamese, g)
	if looksEnglish(out.Failure.Message) || looksEnglish(out.Failure.Suggestion) || out.Error != out.Failure.Message {
		t.Fatalf("vi deadline failure: %q / %q (error %q)", out.Failure.Message, out.Failure.Suggestion, out.Error)
	}
	// Copy already in Vietnamese is kept.
	vi := domain.AssistantFailure{Code: "CONVERSATION_STATE_ERROR", Message: "Không đọc được /tmp/x", Suggestion: "Hãy liên hệ quản trị viên."}
	if got := localizeAssistantFailure(locale.Vietnamese, vi); got != vi {
		t.Fatalf("Vietnamese copy changed: %+v", got)
	}
}

// looksEnglish reports copy with no Chinese and no letter only Vietnamese
// uses: an English sentence a Vietnamese reader should not receive.
func looksEnglish(text string) bool {
	const vietnamese = "àáạảãâầấậẩẫăằắặẳẵèéẹẻẽêềếệểễìíịỉĩòóọỏõôồốộổỗơờớợởỡùúụủũưừứựửữỳýỵỷỹđ"
	text = strings.TrimSpace(text)
	return text != "" && !locale.ContainsHan(text) && !strings.ContainsAny(strings.ToLower(text), vietnamese)
}

// The English of every literal failure pair must equal the catalog's English
// for its Chinese key, so English stored for a Vietnamese reader maps back
// to the key and its Vietnamese translation.
func TestAssistantFailureEnglishMatchesCatalog(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "assistant_failure.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	catalog := locale.CatalogEntries(locale.English)
	pairs := 0
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 2 {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); !ok || sel.Sel.Name != "Text" {
			return true
		}
		zhLit, ok1 := call.Args[0].(*ast.BasicLit)
		enLit, ok2 := call.Args[1].(*ast.BasicLit)
		if !ok1 || !ok2 || zhLit.Kind != token.STRING || enLit.Kind != token.STRING {
			return true
		}
		zh, _ := strconv.Unquote(zhLit.Value)
		en, _ := strconv.Unquote(enLit.Value)
		pairs++
		if got, ok := catalog[zh]; !ok || strings.TrimSpace(got) != strings.TrimSpace(en) {
			t.Errorf("%q: inline English %q, catalog %q", zh, en, got)
		}
		if _, ok := locale.LocalizedMessage(locale.Vietnamese, zh); !ok {
			t.Errorf("%q: no Vietnamese translation", zh)
		}
		return true
	})
	if pairs == 0 {
		t.Fatal("no failure copy pairs found")
	}
}

// Failures saved on assistant messages leave the conversation endpoint in
// the reader's display language; the stored message is not changed.
func TestAssistantSessionMessageFailureFollowsDisplayLanguage(t *testing.T) {
	h, owner := workbenchFixture(t)
	const id = "chat-message-failure"
	failure := &domain.AssistantFailure{Code: "WORKSPACE_LEASE_LOST", Phase: "server", Message: "会话工作区续租失败，生成已中断", Suggestion: "检查已执行操作及工作区状态后再重试；可下载诊断信息排查。"}
	if err := h.repo.PutAssistantSession(owner.ID, domain.AssistantSession{ID: id, Title: "i18n", Messages: []domain.AssistantMessage{
		{Role: "user", Content: "hello"},
		{Role: "assistant", Content: "", Failure: failure},
	}}); err != nil {
		t.Fatal(err)
	}
	want := map[string][2]string{
		"zh": {failure.Message, failure.Suggestion},
		"en": {"The conversation workspace lease could not be renewed, so generation stopped.", "Check the operations already performed and the workspace state before retrying. Download the diagnostics to investigate."},
		"vi": {"Không gia hạn được quyền dùng bàn làm việc của hội thoại nên lượt tạo đã bị gián đoạn.", "Hãy kiểm tra các thao tác đã thực hiện và trạng thái bàn làm việc trước khi thử lại. Có thể tải thông tin chẩn đoán để điều tra."},
	}
	for _, lang := range []string{"zh", "en", "vi"} {
		c, rec := workbenchContext(owner, "GET", "/api/assistant/sessions/"+id, bytes.NewBuffer(nil))
		c.Request.Header.Set("X-LoopForge-Language", lang)
		c.Params = gin.Params{{Key: "id", Value: id}}
		h.session(c)
		var body struct {
			Messages []domain.AssistantMessage `json:"messages"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil || len(body.Messages) != 2 || body.Messages[1].Failure == nil {
			t.Fatalf("%s: status %d body %s", lang, rec.Code, rec.Body)
		}
		got := body.Messages[1].Failure
		if got.Message != want[lang][0] || got.Suggestion != want[lang][1] || got.Code != failure.Code || got.Phase != failure.Phase {
			t.Fatalf("%s: failure %+v", lang, got)
		}
		if body.Messages[0].Failure != nil {
			t.Fatalf("%s: user message gained a failure", lang)
		}
	}
	stored, ok := h.repo.AssistantSession(owner.ID, id)
	if !ok || len(stored.Messages) != 2 || stored.Messages[1].Failure == nil || *stored.Messages[1].Failure != *failure {
		t.Fatalf("localizing changed the stored message: %+v", stored.Messages)
	}
}
