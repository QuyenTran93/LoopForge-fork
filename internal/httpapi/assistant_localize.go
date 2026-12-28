package httpapi

import (
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/locale"
	"agentflow/internal/runtime"
)

// Assistant copy leaves the server in the reader's display language: the
// Chinese source text stays in code and in stored records, and the catalog
// (internal/locale/catalog/<lang>/assistant.json) is applied here.

// localizedAssistantCopy translates catalog-known assistant copy for lang
// (en|vi). Chinese copy is looked up by its key. Failures are stored in the
// content language, so a Vietnamese reader can also receive English copy;
// it is mapped back to its Chinese key (exact sentence or formatted
// pattern) and translated from there.
func localizedAssistantCopy(lang locale.Language, text string) (string, bool) {
	if !lang.IsEnglish() || strings.TrimSpace(text) == "" {
		return "", false
	}
	if locale.ContainsHan(text) {
		return locale.LocalizedMessage(lang, text)
	}
	if lang != locale.Vietnamese {
		return "", false
	}
	trimmed := strings.TrimSpace(text)
	if vi := assistantEnglishOnlyVietnamese[trimmed]; vi != "" {
		return vi, true
	}
	zh, ok := assistantEnglishSources()[trimmed]
	if !ok {
		zh, ok = assistantFailureEnglishSources()[trimmed]
	}
	if ok {
		translated, found := locale.LocalizedMessage(locale.Vietnamese, zh)
		if !found || strings.TrimSpace(translated) == trimmed {
			return "", false
		}
		return translated, true
	}
	return assistantEnglishPatternVietnamese(trimmed)
}

var assistantEnglishSourceIndex = sync.OnceValue(func() map[string]string {
	entries := locale.CatalogEntries(locale.English)
	keys := make([]string, 0, len(entries))
	for key := range entries {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	index := map[string]string{}
	for _, key := range keys {
		// Only plain sentences here; fmt patterns are matched by
		// assistantEnglishPatterns. The first key in order wins for shared text.
		en := strings.TrimSpace(entries[key])
		if en == "" || len(locale.PlaceholderSignature(key)) > 0 {
			continue
		}
		if _, ok := index[en]; !ok {
			index[en] = key
		}
	}
	return index
})

// assistantEnglishSources maps English catalog sentences to their Chinese key.
func assistantEnglishSources() map[string]string { return assistantEnglishSourceIndex() }

// assistantFailureEnglishSources maps the English copy of failures whose
// Chinese text is an error value (not a literal) to that Chinese text, which
// the catalog keys. Keep it in step with classifyAssistantFailure.
var assistantFailureEnglishSources = sync.OnceValue(func() map[string]string {
	return map[string]string{
		"Another request is already running in this conversation.":                                                                     errAssistantNativeBusy.Error(),
		"The runner bound to this conversation is no longer accessible. Start a new conversation or ask its owner to restore sharing.": errAssistantRunnerAccessRevoked.Error(),
		"The conversation workspace changed and needs to be reinitialized.":                                                            engine.ErrConversationWorkspaceLost.Error(),
		"Model provider rejected the credentials. Check your settings and retry.":                                                      errAssistantCredentialRejected.Error(),
	}
})

// assistantEnglishOnlyVietnamese translates the assistant copy that exists
// only in English (code fallbacks of the exit point and English-only
// suggestions), so a Vietnamese reader of an English-stored failure gets it
// in Vietnamese.
var assistantEnglishOnlyVietnamese = func() map[string]string {
	out := map[string]string{
		assistantFailureGenericEnglish:                                 assistantFailureGenericVietnamese,
		assistantFailureSuggestionEnglish:                              assistantFailureSuggestionVietnamese,
		assistantReplyStoppedEnglish:                                   assistantReplyStoppedVietnamese,
		"Check the CLI's authentication settings and provider access.": "Hãy kiểm tra cấu hình xác thực của CLI và quyền truy cập ở nhà cung cấp.",
		// EXECUTION_INTERRUPTED copy written by internal/repo when a server
		// stops heartbeating mid-generation.
		"Server-side generation was interrupted; review what already ran, then retry":     "Lượt tạo phía máy chủ đã bị gián đoạn; hãy xem lại những gì đã chạy rồi thử lại",
		"Review what already ran, then retry; you can download diagnostics for an admin.": "Hãy xem lại những gì đã chạy rồi thử lại; bạn có thể tải thông tin chẩn đoán để gửi quản trị viên.",
	}
	for code, en := range assistantFailureEnglishMessages {
		if vi := assistantFailureVietnameseMessages[code]; vi != "" {
			out[en] = vi
		}
	}
	return out
}()

const (
	assistantReplyStoppedEnglish    = "The reply was stopped."
	assistantReplyStoppedVietnamese = "Câu trả lời đã bị dừng."
)

// assistantEnglishPattern matches formatted English catalog copy and fills
// the Vietnamese translation of the same key with the captured values.
type assistantEnglishPattern struct {
	re      *regexp.Regexp
	vi      string
	literal int
}

// assistantEnglishPatternMinLiteral keeps broad patterns ("%s: %s") from
// capturing unrelated English text as values.
const assistantEnglishPatternMinLiteral = 12

var assistantEnglishPatterns = sync.OnceValue(func() []assistantEnglishPattern {
	en := locale.CatalogEntries(locale.English)
	vi := locale.CatalogEntries(locale.Vietnamese)
	var out []assistantEnglishPattern
	for key, enText := range en {
		viText := vi[key]
		signature := locale.PlaceholderSignature(key)
		if len(signature) == 0 || viText == "" || locale.ContainsHan(enText) ||
			!slices.Equal(signature, locale.PlaceholderSignature(enText)) || !slices.Equal(signature, locale.PlaceholderSignature(viText)) ||
			strings.Contains(enText, "%[") {
			continue
		}
		re, literal, ok := assistantFormatPattern(strings.TrimSpace(enText))
		if !ok || literal < assistantEnglishPatternMinLiteral {
			continue
		}
		out = append(out, assistantEnglishPattern{re: re, vi: strings.TrimSpace(viText), literal: literal})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].literal != out[j].literal {
			return out[i].literal > out[j].literal
		}
		return out[i].vi < out[j].vi
	})
	return out
})

var assistantFormatVerb = regexp.MustCompile(`%(?:\[(\d+)\])?[-+# 0]*\d*(?:\.\d+)?([sdvq%])`)

// assistantFormatPattern compiles a fmt format string into an anchored
// regexp with one group per verb, and reports the length of its literal text.
func assistantFormatPattern(format string) (*regexp.Regexp, int, bool) {
	var expr strings.Builder
	expr.WriteString(`(?s)^`)
	last, literal, verbs := 0, 0, 0
	for _, m := range assistantFormatVerb.FindAllStringSubmatchIndex(format, -1) {
		expr.WriteString(regexp.QuoteMeta(format[last:m[0]]))
		literal += m[0] - last
		last = m[1]
		switch format[m[4]:m[5]] {
		case "%":
			expr.WriteString("%")
			literal++
			continue
		case "d":
			expr.WriteString(`([-+]?\d+)`)
		default:
			expr.WriteString(`(.+?)`)
		}
		verbs++
	}
	expr.WriteString(regexp.QuoteMeta(format[last:]))
	literal += len(format) - last
	expr.WriteString(`$`)
	if verbs == 0 {
		return nil, 0, false
	}
	re, err := regexp.Compile(expr.String())
	if err != nil {
		return nil, 0, false
	}
	return re, literal, true
}

// assistantFillFormat substitutes values into the verbs of format in order;
// "%[n]v" takes value n and "%%" becomes "%".
func assistantFillFormat(format string, values []string) string {
	next := 0
	return assistantFormatVerb.ReplaceAllStringFunc(format, func(verb string) string {
		m := assistantFormatVerb.FindStringSubmatch(verb)
		if m[2] == "%" {
			return "%"
		}
		index := next
		if m[1] != "" {
			if n, err := strconv.Atoi(m[1]); err == nil {
				index = n - 1
			}
		}
		next = index + 1
		if index < 0 || index >= len(values) {
			return verb
		}
		return values[index]
	})
}

// assistantEnglishPatternVietnamese translates formatted English copy whose
// catalog key is a fmt pattern; the most specific pattern wins.
func assistantEnglishPatternVietnamese(text string) (string, bool) {
	if len(text) > 4<<10 {
		return "", false
	}
	for _, p := range assistantEnglishPatterns() {
		if m := p.re.FindStringSubmatch(text); m != nil {
			return assistantFillFormat(p.vi, m[1:]), true
		}
	}
	return "", false
}

// assistantActionSentences maps each failure sentence the chat client parses
// for an action (cliInstallHint in chatbot/src/cli-install.jsx, credentialHint
// in chatbot/src/credentials.js) from its Chinese text to its English text,
// for every engine. Both forms are produced by the errors themselves, so
// the table cannot drift from them.
var assistantActionSentences = sync.OnceValue(func() map[string]string {
	engines := append([]string{assistantEngineCodeBuddy, assistantEngineCodex, assistantEngineClaude}, domain.AgentCLIExecutorKinds...)
	out := map[string]string{}
	for _, kind := range engines {
		binary := runtime.AgentCLIBinary(kind)
		if kind == assistantEngineClaude {
			binary = "claude"
		}
		missing := assistantCLIMissingError{engine: kind, binary: binary}
		out[missing.Error()] = missing.english()
		for _, status := range []int{0, http.StatusUnauthorized, http.StatusForbidden} {
			for _, runnerLogin := range []bool{false, true} {
				credential := assistantCredentialError{engine: kind, status: status, runnerLogin: runnerLogin}
				if _, ok := out[credential.Error()]; !ok {
					out[credential.Error()] = credential.english()
				}
			}
		}
	}
	return out
})

// assistantActionSentence keeps a client-parsed failure sentence readable
// by the client: Chinese text becomes its English form for an en|vi reader
// and the English form is kept as is. A Vietnamese translation would drop
// the CLI install and API key actions.
func assistantActionSentence(text string) (string, bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", false
	}
	sentences := assistantActionSentences()
	if en, ok := sentences[text]; ok {
		return en, true
	}
	han := locale.ContainsHan(text)
	if !han {
		for _, en := range sentences {
			if en == text {
				return text, true
			}
		}
	}
	// Engines and binaries outside the table above (a configured binary
	// path, an engine name the table does not enumerate) still produce the
	// same sentences; match them by form so the catalog's Vietnamese
	// translation of the Chinese source cannot replace them.
	for _, p := range assistantActionSentencePatterns() {
		if han {
			if values, ok := p.zh.match(text); ok {
				return p.en.fill(values), true
			}
		} else if _, ok := p.en.match(text); ok {
			return text, true
		}
	}
	return "", false
}

// Placeholders for the engine and binary of an action sentence template.
const (
	assistantActionEngine = "\x00"
	assistantActionBinary = "\x01"
)

type assistantActionTemplate struct {
	re     *regexp.Regexp
	slots  []string // placeholder of each capture group, in order
	format string
}

type assistantActionPattern struct{ zh, en assistantActionTemplate }

func newAssistantActionTemplate(format string) assistantActionTemplate {
	var expr strings.Builder
	expr.WriteString(`(?s)^`)
	var slots []string
	last := 0
	for i := 0; i < len(format); i++ {
		if c := format[i : i+1]; c == assistantActionEngine || c == assistantActionBinary {
			expr.WriteString(regexp.QuoteMeta(format[last:i]))
			expr.WriteString(`(.+?)`)
			slots = append(slots, c)
			last = i + 1
		}
	}
	expr.WriteString(regexp.QuoteMeta(format[last:]))
	expr.WriteString(`$`)
	return assistantActionTemplate{re: regexp.MustCompile(expr.String()), slots: slots, format: format}
}

// match returns the value of each placeholder; a placeholder used twice
// must capture the same text both times.
func (t assistantActionTemplate) match(text string) (map[string]string, bool) {
	m := t.re.FindStringSubmatch(text)
	if m == nil || len(t.slots) == 0 {
		return nil, false
	}
	values := map[string]string{}
	for i, slot := range t.slots {
		if prev, ok := values[slot]; ok && prev != m[i+1] {
			return nil, false
		}
		values[slot] = m[i+1]
	}
	return values, true
}

func (t assistantActionTemplate) fill(values map[string]string) string {
	out := t.format
	for slot, value := range values {
		out = strings.ReplaceAll(out, slot, value)
	}
	return out
}

// assistantActionSentencePatterns are the generic forms of the sentences
// in assistantActionSentences, built from the errors themselves with
// placeholder engine and binary names (an unknown engine is labelled by
// its own name).
var assistantActionSentencePatterns = sync.OnceValue(func() []assistantActionPattern {
	var out []assistantActionPattern
	add := func(zh, en string) {
		if zh == en || !strings.Contains(en, assistantActionEngine) && !strings.Contains(en, assistantActionBinary) {
			return
		}
		out = append(out, assistantActionPattern{zh: newAssistantActionTemplate(zh), en: newAssistantActionTemplate(en)})
	}
	missing := assistantCLIMissingError{engine: assistantActionEngine, binary: assistantActionBinary}
	add(missing.Error(), missing.english())
	for _, status := range []int{0, http.StatusUnauthorized, http.StatusForbidden} {
		for _, runnerLogin := range []bool{false, true} {
			credential := assistantCredentialError{engine: assistantActionEngine, status: status, runnerLogin: runnerLogin}
			add(credential.Error(), credential.english())
		}
	}
	return out
})

// localizeAssistantGeneration translates the failure and error of a
// generation for an en|vi reader. The stored generation is not modified.
func localizeAssistantGeneration(lang locale.Language, g domain.AssistantGeneration) domain.AssistantGeneration {
	if !lang.IsEnglish() {
		return g
	}
	if g.Failure != nil {
		failure := localizeAssistantFailure(lang, *g.Failure)
		g.Failure = &failure
		g.Error = failure.Message
	} else if g.Status == "cancelled" && locale.ContainsHan(g.Error) {
		g.Error = assistantReplyStoppedEnglish
		if lang == locale.Vietnamese {
			g.Error = assistantReplyStoppedVietnamese
		}
	} else if text, ok := localizedAssistantCopy(lang, g.Error); ok {
		g.Error = text
	} else if locale.ContainsHan(g.Error) {
		g.Error = localizedErrorMessage(lang, g.Error, http.StatusBadRequest)
	}
	g.WorkspaceWarning = localizeAssistantWorkspaceWarning(lang, g.WorkspaceWarning)
	return g
}

// localizeAssistantWorkspaceWarning swaps the stored (content-language)
// prefix of a workspace warning for the reader's; the error detail stays.
func localizeAssistantWorkspaceWarning(lang locale.Language, warning string) string {
	const zh = "工作区保存未完成，暂缓回收："
	if !lang.IsEnglish() || warning == "" {
		return warning
	}
	en, _ := locale.LocalizedMessage(locale.English, zh)
	for _, prefix := range []string{zh, en} {
		if prefix != "" && strings.HasPrefix(warning, prefix) {
			if translated, ok := locale.LocalizedMessage(lang, zh); ok {
				return translated + strings.TrimPrefix(warning, prefix)
			}
		}
	}
	return warning
}

// localizeAssistantDiagnosticTimeline translates platform-authored timeline
// messages for an en|vi reader; CLI and tool output stays as recorded.
func localizeAssistantDiagnosticTimeline(lang locale.Language, timeline []domain.AssistantDiagnosticEvent) []domain.AssistantDiagnosticEvent {
	events := slices.Clone(timeline)
	if !lang.IsEnglish() {
		return events
	}
	for i := range events {
		if events[i].Source == "platform" {
			events[i].Message = lang.Message(events[i].Message)
		}
	}
	return events
}

// localizeAssistantMessages translates the failures and unfinished-turn
// notes saved on messages for an en|vi reader. The stored messages are not
// modified: the slice and each changed failure are copied.
func localizeAssistantMessages(lang locale.Language, messages []domain.AssistantMessage) []domain.AssistantMessage {
	if !lang.IsEnglish() {
		return messages
	}
	var out []domain.AssistantMessage
	for i := range messages {
		unfinished := localizeAssistantUnfinished(lang, messages[i].Unfinished)
		if messages[i].Failure == nil && unfinished == messages[i].Unfinished {
			continue
		}
		if out == nil {
			out = slices.Clone(messages)
		}
		out[i].Unfinished = unfinished
		if messages[i].Failure != nil {
			failure := localizeAssistantFailure(lang, *messages[i].Failure)
			out[i].Failure = &failure
		}
	}
	if out == nil {
		return messages
	}
	return out
}

// localizeAssistantUnfinished translates the stop or error text saved on an
// unfinished reply (the generation's error, stored in the content language)
// the same way localizeAssistantGeneration translates the live error.
// Client-parsed CLI install and API key sentences stay parseable.
func localizeAssistantUnfinished(lang locale.Language, text string) string {
	if !lang.IsEnglish() || strings.TrimSpace(text) == "" {
		return text
	}
	if sentence, ok := assistantActionSentence(text); ok {
		return sentence
	}
	if translated, ok := localizedAssistantCopy(lang, text); ok {
		return translated
	}
	if locale.ContainsHan(text) {
		return localizedErrorMessage(lang, text, http.StatusBadRequest)
	}
	return text
}

// assistantSessionForViewer prepares a stored conversation for the viewer:
// private fields are dropped and saved failures are shown in the request's
// display language.
func assistantSessionForViewer(r *http.Request, s domain.AssistantSession, viewerID int64) domain.AssistantSession {
	s = sanitizeAssistantSessionForViewer(s, viewerID)
	s.Messages = localizeAssistantMessages(locale.Request(r), s.Messages)
	return s
}

// restoreAssistantFailures puts back the stored failure and unfinished-turn
// note of each message the client sends again, whatever its role. Both are
// server-owned and reach the client in its display language
// (assistantSessionForViewer), so the copy a client echoes can differ from
// the stored one. The stored copy always wins, including when it is empty:
// a CLI install rewrites stored failures into a notice on the server
// (rewriteCLIFailureMessages) while an open client may still echo the old
// failure, or clear it locally before the server does. Restoring both
// fields keeps the transcript comparisons byte-exact and never persists a
// translated, stale or client-edited copy. User messages the client appends
// carry no failure or unfinished note of their own.
func restoreAssistantFailures(messages, stored []domain.AssistantMessage) {
	for i := range messages {
		if i >= len(stored) {
			if messages[i].Role == "user" {
				messages[i].Failure = nil
				messages[i].Unfinished = ""
			}
			continue
		}
		messages[i].Failure = nil
		if stored[i].Failure != nil {
			failure := *stored[i].Failure
			messages[i].Failure = &failure
		}
		messages[i].Unfinished = stored[i].Unfinished
	}
}
