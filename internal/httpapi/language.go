package httpapi

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/locale"

	"github.com/gin-gonic/gin"
)

func requestLanguage() gin.HandlerFunc {
	return func(c *gin.Context) {
		lang := locale.Request(c.Request)
		c.Request = c.Request.WithContext(locale.WithContext(c.Request.Context(), lang))
		if strings.HasPrefix(c.Request.URL.Path, "/api/") {
			c.Header("Content-Language", contentLanguageHeader(lang))
			for _, header := range []string{"Accept-Language", "Cookie", "X-LoopForge-Language"} {
				c.Writer.Header().Add("Vary", header)
			}
			if lang.IsEnglish() {
				c.Writer = localizedErrorWriter{ResponseWriter: c.Writer, lang: lang}
			}
		}
		c.Next()
	}
}

func contentLanguageHeader(lang locale.Language) string {
	switch lang {
	case locale.Vietnamese:
		return "vi"
	case locale.English:
		return "en"
	}
	return "zh-CN"
}

// localizedErrorWriter translates the "error" field of JSON error responses
// for English and Vietnamese readers. It keeps error codes and extra fields
// intact and never inspects successful responses, streamed events, files, or
// proxy response bodies.
type localizedErrorWriter struct {
	gin.ResponseWriter
	lang locale.Language
}

// Unwrap lets http.ResponseController reach the connection (read and write
// deadlines, flush) through the localized error writer.
func (w localizedErrorWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w localizedErrorWriter) Write(p []byte) (int, error) {
	status := w.Status()
	if status < 400 || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		return w.ResponseWriter.Write(p)
	}
	var body map[string]json.RawMessage
	var message string
	if json.Unmarshal(p, &body) != nil || json.Unmarshal(body["error"], &message) != nil || !locale.ContainsHan(message) {
		return w.ResponseWriter.Write(p)
	}
	// Bundle errors are written in English and may quote asset IDs and
	// names in any script; replacing them would drop which asset failed.
	var code string
	if json.Unmarshal(body["code"], &code) == nil && strings.HasPrefix(code, "bundle_") {
		return w.ResponseWriter.Write(p)
	}
	body["error"], _ = json.Marshal(localizedErrorMessage(w.lang, message, status))
	out, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	w.Header().Del("Content-Length")
	_, err = w.ResponseWriter.Write(out)
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

var missingCredentialMessage = regexp.MustCompile(`^请先在个人配置中配置 (.+?) API Key 后再使用 .+ 模型$`)

func englishErrorMessage(message string, status int) string {
	return localizedErrorMessage(locale.English, message, status)
}

// localizedErrorMessage resolves a Chinese error for lang: catalog exact match,
// then catalog fmt pattern (Vietnamese falls back to English for both), then
// known regex shapes, then a generic sentence for the status code.
func localizedErrorMessage(lang locale.Language, message string, status int) string {
	if message != "" && !locale.ContainsHan(message) {
		return message
	}
	if translated, ok := locale.LocalizedMessage(lang, message); ok {
		return translated
	}
	vi := lang == locale.Vietnamese
	if match := missingCredentialMessage.FindStringSubmatch(message); match != nil {
		if vi {
			return "Hãy cấu hình " + match[1] + " API Key trong cấu hình cá nhân để dùng mô hình này."
		}
		return "Configure your " + match[1] + " API Key in personal settings to use this model."
	}
	generic := genericErrorMessages[status]
	if generic == [2]string{} {
		generic = genericErrorFallback
	}
	if vi {
		return generic[1]
	}
	return generic[0]
}

// genericErrorMessages holds {English, Vietnamese} sentences by status code.
var genericErrorMessages = map[int][2]string{
	http.StatusBadRequest:          {"The request could not be accepted. Check the form and try again.", "Không thể chấp nhận yêu cầu. Hãy kiểm tra biểu mẫu rồi thử lại."},
	http.StatusUnprocessableEntity: {"The request could not be accepted. Check the form and try again.", "Không thể chấp nhận yêu cầu. Hãy kiểm tra biểu mẫu rồi thử lại."},
	http.StatusUnauthorized:        {"Sign in to continue.", "Hãy đăng nhập để tiếp tục."},
	http.StatusForbidden:           {"You do not have permission to perform this action.", "Bạn không có quyền thực hiện thao tác này."},
	http.StatusNotFound:            {"The requested item could not be found.", "Không tìm thấy mục được yêu cầu."},
	http.StatusConflict:            {"The item or its dependencies have changed. Refresh and try again.", "Mục này hoặc các phụ thuộc của nó đã thay đổi. Hãy tải lại rồi thử lại."},
	http.StatusTooManyRequests:     {"Too many requests. Try again in a moment.", "Quá nhiều yêu cầu. Hãy thử lại sau giây lát."},
	http.StatusBadGateway:          {"The required service is unavailable. Try again in a moment.", "Dịch vụ cần thiết hiện không khả dụng. Hãy thử lại sau giây lát."},
	http.StatusServiceUnavailable:  {"The required service is unavailable. Try again in a moment.", "Dịch vụ cần thiết hiện không khả dụng. Hãy thử lại sau giây lát."},
	http.StatusGatewayTimeout:      {"The required service is unavailable. Try again in a moment.", "Dịch vụ cần thiết hiện không khả dụng. Hãy thử lại sau giây lát."},
}

var genericErrorFallback = [2]string{"The operation could not be completed. Try again or contact your administrator.", "Không thể hoàn tất thao tác. Hãy thử lại hoặc liên hệ quản trị viên."}

// localizeAssistantFailure translates failure copy for the display language
// lang (en|vi) through the catalog: Chinese copy by its key, and for
// Vietnamese also English copy stored in the content language. Chinese copy
// the catalog does not know falls back to the sentence for the code, then to
// a generic sentence, in the reader's language. Sentences the chat client
// parses for the CLI install and API key actions keep their English form,
// and other English copy the catalog cannot map is kept as stored rather
// than replaced by a less specific sentence. Chinese readers get the
// failure unchanged.
func localizeAssistantFailure(lang locale.Language, failure domain.AssistantFailure) domain.AssistantFailure {
	if !lang.IsEnglish() {
		return failure
	}
	failure.Message = localizeAssistantFailureText(lang, failure.Message, func() string {
		return assistantFailureFallbackMessage(lang, failure.Code)
	})
	failure.Suggestion = localizeAssistantFailureText(lang, failure.Suggestion, func() string {
		if lang == locale.Vietnamese {
			return assistantFailureSuggestionVietnamese
		}
		return assistantFailureSuggestionEnglish
	})
	return failure
}

func localizeAssistantFailureText(lang locale.Language, text string, fallback func() string) string {
	if sentence, ok := assistantActionSentence(text); ok {
		return sentence
	}
	if translated, ok := localizedAssistantCopy(lang, text); ok {
		return translated
	}
	if locale.ContainsHan(text) {
		return fallback()
	}
	return text
}

const (
	assistantFailureGenericEnglish       = "The assistant could not complete this reply. See the diagnostic report for details."
	assistantFailureGenericVietnamese    = "Trợ lý không thể hoàn tất câu trả lời này. Hãy xem báo cáo chẩn đoán để biết chi tiết."
	assistantFailureSuggestionEnglish    = "Check any operations already completed before retrying. Download the diagnostics if the problem persists."
	assistantFailureSuggestionVietnamese = "Hãy kiểm tra các thao tác đã hoàn tất trước khi thử lại. Nếu vẫn gặp lỗi, hãy tải thông tin chẩn đoán."
)

// assistantFailureFallbackMessage is the sentence for code in lang (en|vi)
// when the catalog does not know the failure's own message.
func assistantFailureFallbackMessage(lang locale.Language, code string) string {
	if lang == locale.Vietnamese {
		if text := assistantFailureVietnameseMessages[code]; text != "" {
			return text
		}
		return assistantFailureGenericVietnamese
	}
	if text := assistantFailureEnglishMessages[code]; text != "" {
		return text
	}
	return assistantFailureGenericEnglish
}

var assistantFailureEnglishMessages = map[string]string{
	"CLI_EXIT_NONZERO":                 "The CLI exited before completing this reply.",
	"CLI_NOT_INSTALLED":                "The selected CLI is not installed on the execution machine.",
	"EXECUTION_TIMEOUT":                "The assistant timed out.",
	"EXECUTION_CANCELLED":              "The assistant was stopped.",
	"EXECUTION_LIMIT":                  "The assistant reached its execution limit before completing this reply.",
	"AUTHENTICATION_FAILED":            "The provider rejected the configured credentials.",
	"PERMISSION_DENIED":                "The provider denied permission for this operation.",
	"QUOTA_EXCEEDED":                   "The provider quota or balance was exceeded.",
	"CONTEXT_LIMIT_EXCEEDED":           "The conversation is too long for the selected model.",
	"SHARED_SESSION_BUSY":              "Another request is running in this shared conversation.",
	"CONVERSATION_STATE_ERROR":         "The assistant could not load the native conversation state.",
	"WORKSPACE_BOUND_ELSEWHERE":        "The workspace is still bound to another platform instance.",
	"WORKSPACE_REBOUND":                "The workspace was reassigned. Resend your last message.",
	"EXECUTION_MACHINE_UNAVAILABLE":    "The execution machine for this conversation is unavailable.",
	"EXECUTION_MACHINE_ACCESS_REVOKED": "The execution machine is no longer available to this account.",
}

// assistantFailureVietnameseMessages mirrors assistantFailureEnglishMessages
// for Vietnamese readers.
var assistantFailureVietnameseMessages = map[string]string{
	"CLI_EXIT_NONZERO":                 "CLI đã thoát trước khi hoàn tất câu trả lời này.",
	"CLI_NOT_INSTALLED":                "Máy thực thi chưa cài CLI đã chọn.",
	"EXECUTION_TIMEOUT":                "Trợ lý đã hết thời gian chờ.",
	"EXECUTION_CANCELLED":              "Trợ lý đã bị dừng.",
	"EXECUTION_LIMIT":                  "Trợ lý đã đạt giới hạn thực thi trước khi hoàn tất câu trả lời này.",
	"AUTHENTICATION_FAILED":            "Nhà cung cấp đã từ chối thông tin xác thực đã cấu hình.",
	"PERMISSION_DENIED":                "Nhà cung cấp không cấp quyền cho thao tác này.",
	"QUOTA_EXCEEDED":                   "Đã vượt hạn mức hoặc số dư ở nhà cung cấp.",
	"CONTEXT_LIMIT_EXCEEDED":           "Hội thoại quá dài so với mô hình đã chọn.",
	"SHARED_SESSION_BUSY":              "Một yêu cầu khác đang chạy trong hội thoại chung này.",
	"CONVERSATION_STATE_ERROR":         "Trợ lý không tải được trạng thái hội thoại gốc.",
	"WORKSPACE_BOUND_ELSEWHERE":        "Không gian làm việc vẫn đang gắn với một phiên bản nền tảng khác.",
	"WORKSPACE_REBOUND":                "Không gian làm việc đã được gán lại. Hãy gửi lại tin nhắn vừa rồi.",
	"EXECUTION_MACHINE_UNAVAILABLE":    "Máy thực thi của hội thoại này không khả dụng.",
	"EXECUTION_MACHINE_ACCESS_REVOKED": "Máy thực thi không còn khả dụng với tài khoản này.",
}
