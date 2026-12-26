package httpapi

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/locale"

	"github.com/gin-gonic/gin"
)

// Assistant failures keep their Chinese source copy; English and Vietnamese
// readers get the catalog translation at the exit point.
func TestAssistantFailureFollowsDisplayLanguage(t *testing.T) {
	tests := []struct {
		name  string
		input domain.AssistantFailure
		want  map[locale.Language][2]string // message, suggestion
	}{
		{
			name:  "catalog copy",
			input: domain.AssistantFailure{Code: "INTERNAL_ERROR", Phase: "server", Message: "生成异常中断，请重试", Suggestion: "请携带诊断编号联系管理员排查服务端日志。"},
			want: map[locale.Language][2]string{
				locale.English:    {"Generation was interrupted unexpectedly. Try again.", "Contact an administrator with the diagnostic ID so they can check the server logs."},
				locale.Vietnamese: {"Lượt tạo bị gián đoạn bất thường. Hãy thử lại.", "Hãy gửi mã chẩn đoán cho quản trị viên để kiểm tra nhật ký máy chủ."},
			},
		},
		{
			name:  "catalog pattern",
			input: domain.AssistantFailure{Code: "PROVIDER_HTTP_ERROR", Phase: "provider", StatusCode: 418, Message: "模型服务返回 HTTP 418", Suggestion: "请检查模型服务地址、网络与代理配置。"},
			want: map[locale.Language][2]string{
				locale.English:    {"The model provider returned HTTP 418.", "Check the provider endpoint URL, network, and proxy settings."},
				locale.Vietnamese: {"Nhà cung cấp mô hình trả về HTTP 418.", "Hãy kiểm tra địa chỉ dịch vụ mô hình, mạng và cấu hình proxy."},
			},
		},
		{
			name:  "unknown copy falls back to the code",
			input: domain.AssistantFailure{Code: "EXECUTION_TIMEOUT", Phase: "execution", Message: "未知的超时说明", Suggestion: "未知的处理建议"},
			want: map[locale.Language][2]string{
				locale.English:    {"The assistant timed out.", "Check any operations already completed before retrying. Download the diagnostics if the problem persists."},
				locale.Vietnamese: {"Trợ lý đã hết thời gian chờ.", "Hãy kiểm tra các thao tác đã hoàn tất trước khi thử lại. Nếu vẫn gặp lỗi, hãy tải thông tin chẩn đoán."},
			},
		},
		{
			name:  "unknown code",
			input: domain.AssistantFailure{Code: "UNRECOGNIZED", Message: "未知错误"},
			want: map[locale.Language][2]string{
				locale.English:    {"The assistant could not complete this reply. See the diagnostic report for details.", ""},
				locale.Vietnamese: {"Trợ lý không thể hoàn tất câu trả lời này. Hãy xem báo cáo chẩn đoán để biết chi tiết.", ""},
			},
		},
		{
			// Failures are stored in the content language: a Vietnamese
			// reader's stored copy is English and is mapped back via its key.
			name:  "stored English copy",
			input: domain.AssistantFailure{Code: "EXECUTION_TIMEOUT", Message: "Generation timed out.", Suggestion: "Send your last message again."},
			want: map[locale.Language][2]string{
				locale.English:    {"Generation timed out.", "Send your last message again."},
				locale.Vietnamese: {"Lượt tạo đã hết thời gian.", "Hãy gửi lại tin nhắn vừa rồi."},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := localizeAssistantFailure(locale.Chinese, tt.input); got != tt.input {
				t.Fatalf("zh changed the failure: %+v", got)
			}
			for lang, want := range tt.want {
				got := localizeAssistantFailure(lang, tt.input)
				if got.Message != want[0] || got.Suggestion != want[1] {
					t.Fatalf("%s: got %q / %q, want %q / %q", lang, got.Message, got.Suggestion, want[0], want[1])
				}
				if got.Code != tt.input.Code || got.Phase != tt.input.Phase || got.StatusCode != tt.input.StatusCode {
					t.Fatalf("%s: structured fields changed: %+v", lang, got)
				}
			}
		})
	}
}

func TestAssistantFailureMessagesHaveVietnamese(t *testing.T) {
	for code, en := range assistantFailureEnglishMessages {
		vi := assistantFailureVietnameseMessages[code]
		if vi == "" || vi == en || locale.ContainsHan(vi) {
			t.Fatalf("%s has no Vietnamese message: %q", code, vi)
		}
	}
	if len(assistantFailureVietnameseMessages) != len(assistantFailureEnglishMessages) {
		t.Fatalf("Vietnamese failure messages (%d) differ from English (%d)", len(assistantFailureVietnameseMessages), len(assistantFailureEnglishMessages))
	}
}

// The generation endpoint returns the same JSON shape in every language and
// only its failure copy follows X-LoopForge-Language.
func TestAssistantGenerationEndpointFollowsDisplayLanguage(t *testing.T) {
	h, owner := workbenchFixture(t)
	const id = "chat-i18n"
	if err := h.repo.PutAssistantSession(owner.ID, domain.AssistantSession{ID: id, Title: "i18n", Messages: []domain.AssistantMessage{{Role: "user", Content: "hello"}}}); err != nil {
		t.Fatal(err)
	}
	g := domain.AssistantGeneration{ID: "gen-i18n", UserID: owner.ID, SessionID: id, Status: "running"}
	if err := h.repo.BeginAssistantGeneration(g); err != nil {
		t.Fatal(err)
	}
	g.Status = "failed"
	g.Error = "会话工作区续租失败，生成已中断"
	g.Failure = &domain.AssistantFailure{Code: "WORKSPACE_LEASE_LOST", Phase: "server", Message: g.Error, Suggestion: "检查已执行操作及工作区状态后再重试；可下载诊断信息排查。"}
	if err := h.repo.CheckpointAssistantGeneration(g); err != nil {
		t.Fatal(err)
	}
	read := func(lang string) map[string]any {
		t.Helper()
		c, rec := workbenchContext(owner, "GET", "/api/assistant/sessions/"+id+"/generation?after=0", bytes.NewBuffer(nil))
		c.Request.Header.Set("X-LoopForge-Language", lang)
		c.Params = gin.Params{{Key: "id", Value: id}}
		h.generation(c)
		var body map[string]any
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
			t.Fatalf("%s: status %d body %s", lang, rec.Code, rec.Body)
		}
		return body
	}
	want := map[string][2]string{
		"zh": {"会话工作区续租失败，生成已中断", "检查已执行操作及工作区状态后再重试；可下载诊断信息排查。"},
		"en": {"The conversation workspace lease could not be renewed, so generation stopped.", "Check the operations already performed and the workspace state before retrying. Download the diagnostics to investigate."},
		"vi": {"Không gia hạn được quyền dùng bàn làm việc của hội thoại nên lượt tạo đã bị gián đoạn.", "Hãy kiểm tra các thao tác đã thực hiện và trạng thái bàn làm việc trước khi thử lại. Có thể tải thông tin chẩn đoán để điều tra."},
	}
	var zhKeys []string
	for _, lang := range []string{"zh", "en", "vi"} {
		body := read(lang)
		failure, _ := body["failure"].(map[string]any)
		if body["error"] != want[lang][0] || failure["message"] != want[lang][0] || failure["suggestion"] != want[lang][1] {
			t.Fatalf("%s: error %q failure %v", lang, body["error"], failure)
		}
		if failure["code"] != "WORKSPACE_LEASE_LOST" || body["status"] != "failed" {
			t.Fatalf("%s: structured fields changed: %v", lang, body)
		}
		keys := slices.Sorted(maps.Keys(body))
		if zhKeys == nil {
			zhKeys = keys
		} else if !slices.Equal(keys, zhKeys) {
			t.Fatalf("%s: JSON shape %v differs from zh %v", lang, keys, zhKeys)
		}
	}
	// The stream carries the same generation and is localized the same way.
	for _, lang := range []string{"zh", "en", "vi"} {
		c, rec := workbenchContext(owner, "GET", "/api/assistant/sessions/"+id+"/generation?stream=1", bytes.NewBuffer(nil))
		c.Request.Header.Set("X-LoopForge-Language", lang)
		c.Params = gin.Params{{Key: "id", Value: id}}
		h.generation(c)
		data, ok := bytes.CutPrefix(bytes.TrimSpace(rec.Body.Bytes()), []byte("event: generation\ndata: "))
		var body map[string]any
		if !ok || json.Unmarshal(data, &body) != nil {
			t.Fatalf("%s stream: %s", lang, rec.Body)
		}
		failure, _ := body["failure"].(map[string]any)
		if body["error"] != want[lang][0] || failure["suggestion"] != want[lang][1] {
			t.Fatalf("%s stream: error %q failure %v", lang, body["error"], failure)
		}
	}
	if stored, _ := h.currentGeneration(owner.ID, id); stored.Failure == nil || stored.Failure.Message != "会话工作区续租失败，生成已中断" {
		t.Fatalf("localizing changed the stored generation: %+v", stored.Failure)
	}
}

// Assistant API errors go through the localized error writer with the
// assistant catalog.
func TestAssistantErrorsFollowDisplayLanguage(t *testing.T) {
	for _, tc := range []struct {
		message string
		status  int
		en, vi  string
	}{
		{"生成不存在", http.StatusNotFound, "The generation does not exist.", "Lượt tạo không tồn tại."},
		{"已有对话正在生成，请稍后重试", http.StatusConflict, "Another reply is already generating. Try again later.", "Đang có một câu trả lời được tạo. Hãy thử lại sau."},
		{"最多绑定 5 个技能", http.StatusBadRequest, "You can bind up to 5 skills.", "Bạn chỉ có thể gắn tối đa 5 kỹ năng."},
	} {
		if got := localizedErrorMessage(locale.English, tc.message, tc.status); got != tc.en {
			t.Fatalf("en %q = %q, want %q", tc.message, got, tc.en)
		}
		if got := localizedErrorMessage(locale.Vietnamese, tc.message, tc.status); got != tc.vi {
			t.Fatalf("vi %q = %q, want %q", tc.message, got, tc.vi)
		}
	}
}

func TestAssistantDiagnosticTimelineFollowsDisplayLanguage(t *testing.T) {
	timeline := []domain.AssistantDiagnosticEvent{
		{Source: "platform", Kind: "mcp.gateway_initialized", Message: "CLI 已连接平台会话 MCP 网关"},
		{Source: "platform", Kind: "mcp.tools_listed", Message: "平台网关返回 12 个工具（耗时 34ms）"},
		{Source: "cli", Kind: "stderr", Message: "原始 CLI 输出"},
	}
	want := map[locale.Language][]string{
		locale.Chinese:    {"CLI 已连接平台会话 MCP 网关", "平台网关返回 12 个工具（耗时 34ms）", "原始 CLI 输出"},
		locale.English:    {"CLI connected to the LoopForge session MCP gateway.", "The gateway returned 12 tools in 34 ms.", "原始 CLI 输出"},
		locale.Vietnamese: {"CLI đã kết nối với cổng MCP phiên của LoopForge.", "Cổng trả về 12 công cụ trong 34 ms.", "原始 CLI 输出"},
	}
	for lang, messages := range want {
		got := localizeAssistantDiagnosticTimeline(lang, timeline)
		for i, message := range messages {
			if got[i].Message != message {
				t.Fatalf("%s event %d = %q, want %q", lang, i, got[i].Message, message)
			}
		}
	}
	if timeline[0].Message != "CLI 已连接平台会话 MCP 网关" {
		t.Fatal("localizing changed the recorded timeline")
	}
}

func TestAssistantDiagnosticAnalysisVietnamese(t *testing.T) {
	report := domain.AssistantDiagnostics{Version: 2}
	domain.AnalyzeAssistantDiagnostics(&report, locale.Vietnamese)
	if report.Assessment == nil || report.Assessment.Summary != "Bằng chứng hiện có chưa đủ để xác định nguyên nhân thất bại." {
		t.Fatalf("vi assessment = %+v", report.Assessment)
	}
	raw, _ := json.Marshal(report.Assessment)
	if locale.ContainsHan(string(raw)) {
		t.Fatalf("vi assessment contains Chinese: %s", raw)
	}
}
