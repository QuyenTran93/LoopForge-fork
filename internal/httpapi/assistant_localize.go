package httpapi

import (
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"

	"agentflow/internal/domain"
	"agentflow/internal/locale"
)

// Assistant copy leaves the server in the reader's display language: the
// Chinese source text stays in code and in stored records, and the catalog
// (internal/locale/catalog/<lang>/assistant.json) is applied here.

// localizedAssistantCopy translates catalog-known assistant copy for lang
// (en|vi). Chinese copy is looked up by its key. Failures are stored in the
// content language, so a Vietnamese reader can also receive English copy;
// it is mapped back to its Chinese key and translated from there.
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
	zh, ok := assistantEnglishSources()[strings.TrimSpace(text)]
	if !ok {
		return "", false
	}
	translated, ok := locale.LocalizedMessage(locale.Vietnamese, zh)
	if !ok || strings.TrimSpace(translated) == strings.TrimSpace(text) {
		return "", false
	}
	return translated, true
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
		// Only plain sentences: a fmt pattern's English text never equals
		// formatted copy, and the first key in order wins for shared text.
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
		g.Error = "The reply was stopped."
		if lang == locale.Vietnamese {
			g.Error = "Câu trả lời đã bị dừng."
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

// localizeAssistantMessages translates the failures saved on assistant
// messages for an en|vi reader. The stored messages are not modified: the
// slice and each changed failure are copied.
func localizeAssistantMessages(lang locale.Language, messages []domain.AssistantMessage) []domain.AssistantMessage {
	if !lang.IsEnglish() {
		return messages
	}
	var out []domain.AssistantMessage
	for i := range messages {
		if messages[i].Failure == nil {
			continue
		}
		if out == nil {
			out = slices.Clone(messages)
		}
		failure := localizeAssistantFailure(lang, *messages[i].Failure)
		out[i].Failure = &failure
	}
	if out == nil {
		return messages
	}
	return out
}

// assistantSessionForViewer prepares a stored conversation for the viewer:
// private fields are dropped and saved failures are shown in the request's
// display language.
func assistantSessionForViewer(r *http.Request, s domain.AssistantSession, viewerID int64) domain.AssistantSession {
	s = sanitizeAssistantSessionForViewer(s, viewerID)
	s.Messages = localizeAssistantMessages(locale.Request(r), s.Messages)
	return s
}
