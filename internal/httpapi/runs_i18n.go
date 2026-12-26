package httpapi

import (
	"encoding/json"
	"sort"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/locale"

	"github.com/gin-gonic/gin"
)

// Run views carry platform copy the engine stored in the run's content
// language (events, node errors, activity, skip reasons) next to agent
// output. These helpers translate the platform copy for the display language
// of the request reading the run; stored runs stay unchanged.

// localizeRunNodes translates the platform copy of a run's nodes for lang.
// It runs before the public view clips long text, so a clipped message is
// still matched whole. Node output is agent transcript and node feedback is
// the reviewer's or agent's own words: only the platform's transcript notes
// are replaced there. A node error and a deferral reason may be a tool's or
// agent's own words, so only exact or anchored catalog copy is translated in
// them (locale.DisplayFreeText). An older run infers its recovery state from
// the stored error and activity text, so that state is fixed from the stored
// node before the text is translated. Nodes are copied; the stored run is not
// modified.
// Events are translated by localizeRunEvents once the view has capped them.
func localizeRunNodes(run domain.Run, lang locale.Language) domain.Run {
	if !lang.IsEnglish() {
		return run
	}
	if run.Nodes != nil {
		nodes := make(map[string]*domain.NodeRun, len(run.Nodes))
		for k, n := range run.Nodes {
			if n == nil {
				nodes[k] = nil
				continue
			}
			cp := *n
			cp.RecoveryState = n.EffectiveRecoveryState()
			cp.FailureKind = n.RecoveryKind()
			cp.Error = lang.DisplayFreeText(cp.Error)
			cp.Activity = lang.Display(cp.Activity)
			cp.SkipReason = lang.Display(cp.SkipReason)
			cp.Feedback = lang.Transcript(cp.Feedback)
			cp.Output = lang.Transcript(cp.Output)
			cp.OutputTail = lang.Transcript(cp.OutputTail)
			nodes[k] = &cp
		}
		run.Nodes = nodes
	}
	if run.Deferral != nil {
		deferral := *run.Deferral
		deferral.Reason = lang.DisplayFreeText(deferral.Reason)
		run.Deferral = &deferral
	}
	return run
}

// localizeRunEvents returns a translated copy of run events for lang.
func localizeRunEvents(events []domain.RunEvent, lang locale.Language) []domain.RunEvent {
	if !lang.IsEnglish() || len(events) == 0 {
		return events
	}
	out := make([]domain.RunEvent, len(events))
	for i, event := range events {
		event.Message = lang.Display(event.Message)
		out[i] = event
	}
	return out
}

// agentTelemetryCategories carry the agent's own words (tool calls, model
// replies, reasoning, process output); only transcript notes are translated
// in them. Other categories hold engine-authored progress copy.
var agentTelemetryCategories = map[string]bool{
	"tool":      true,
	"model":     true,
	"reasoning": true,
	"output":    true,
	"process":   true,
	"custom":    true,
}

// localizeTelemetryEvent translates a public telemetry event for lang.
func localizeTelemetryEvent(event domain.TelemetryEvent, lang locale.Language) domain.TelemetryEvent {
	if !lang.IsEnglish() {
		return event
	}
	if !agentTelemetryCategories[event.Category] {
		event.Message = lang.Display(event.Message)
	}
	event.Message = lang.Transcript(event.Message)
	return event
}

// transcriptJSON encodes payload and replaces the platform's transcript
// notes for lang. The notes and their translations contain no characters
// JSON escapes, so the replacement keeps the encoding valid.
func transcriptJSON(payload any, lang locale.Language) ([]byte, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	if lang.IsEnglish() {
		raw = []byte(lang.Transcript(string(raw)))
	}
	return raw, nil
}

// writeTranscriptJSON writes payload as a JSON response with the transcript
// notes translated for the request's display language.
func writeTranscriptJSON(c *gin.Context, status int, payload any) {
	raw, err := transcriptJSON(payload, locale.Request(c.Request))
	if err != nil {
		c.JSON(status, payload)
		return
	}
	c.Data(status, "application/json; charset=utf-8", raw)
}

// localizeScheduleBlockers returns blockers with their reasons in the
// display language. A dependency blocker's reason is rebuilt from its stored
// prerequisites; other reasons, including why a prerequisite is stuck, were
// stored in the job's content language and are translated through the
// catalog. The stored blockers are not modified.
func localizeScheduleBlockers(blockers []domain.ScheduleJobBlocker, lang locale.Language) []domain.ScheduleJobBlocker {
	if !lang.IsEnglish() || len(blockers) == 0 {
		return blockers
	}
	out := make([]domain.ScheduleJobBlocker, len(blockers))
	for i, blocker := range blockers {
		if blocker.Kind == domain.ScheduleBlockerDependency && len(blocker.Prerequisites) > 0 {
			blocker.Reason = domain.IssuePrerequisitesBlockedReason(blocker.Prerequisites, lang)
		} else {
			blocker.Reason = displayBlockerReason(blocker.Reason, lang)
		}
		if len(blocker.Stuck) > 0 {
			stuck := make([]domain.ScheduleBlockerStuck, len(blocker.Stuck))
			for j, st := range blocker.Stuck {
				st.Reason = lang.Display(st.Reason)
				stuck[j] = st
			}
			blocker.Stuck = stuck
		}
		out[i] = blocker
	}
	return out
}

// displayBlockerReason translates a baseline blocker reason. When the
// scheduler could not start the alignment run for a conflict it appends
// alignRunStartFailedSeparator and that error to the conflict reason; the
// conflict reason, the separator and the error (a tool's or the platform's
// message, so free text) are translated separately.
func displayBlockerReason(reason string, lang locale.Language) string {
	if !lang.IsEnglish() {
		return reason
	}
	head, cause, found := strings.Cut(reason, alignRunStartFailedSeparator)
	if !found {
		return lang.Display(reason)
	}
	return lang.Display(head) + lang.ExactMessage(alignRunStartFailedSeparator) + lang.DisplayFreeText(cause)
}

// localizeScheduleError returns a schedule job's lastError (or an
// execution's error) in the display language. A job waiting on a baseline
// stores its baseline blockers' reasons joined with "; "; blockers are the
// stored (untranslated) blockers of the same job or execution, so that text
// is rebuilt from each blocker's translated reason (a reason such as an
// AlignConflictError message may itself contain "; "). Other errors are a
// tool's or the platform's message and only go through exact or anchored
// catalog copy. The stored text is not modified.
func localizeScheduleError(text string, blockers []domain.ScheduleJobBlocker, lang locale.Language) string {
	if !lang.IsEnglish() || strings.TrimSpace(text) == "" {
		return text
	}
	if parts, ok := splitBlockerReasons(text, blockers); ok {
		for i, part := range parts {
			parts[i] = displayBlockerReason(part, lang)
		}
		return strings.Join(parts, "; ")
	}
	if translated := lang.DisplayFreeText(text); translated != text {
		return translated
	}
	parts := strings.Split(text, "; ")
	if len(parts) == 1 {
		return text
	}
	for i, part := range parts {
		parts[i] = lang.DisplayFreeText(part)
	}
	return strings.Join(parts, "; ")
}

// splitBlockerReasons splits text into the baseline blocker reasons it was
// joined from (in any order, each reason trimmed as the scheduler stores it).
// ok is false when text is not exactly such a join.
func splitBlockerReasons(text string, blockers []domain.ScheduleJobBlocker) ([]string, bool) {
	var reasons []string
	seen := map[string]bool{}
	for _, blocker := range blockers {
		if blocker.IsDependency() {
			continue
		}
		reason := strings.TrimSpace(blocker.Reason)
		if reason == "" || seen[reason] {
			continue
		}
		seen[reason] = true
		reasons = append(reasons, reason)
	}
	if len(reasons) == 0 {
		return nil, false
	}
	// Longest reasons first, so a reason that is a prefix of another does not
	// cut the longer one short.
	sort.SliceStable(reasons, func(i, j int) bool { return len(reasons[i]) > len(reasons[j]) })
	used := make([]bool, len(reasons))
	var match func(rest string, acc []string) ([]string, bool)
	match = func(rest string, acc []string) ([]string, bool) {
		for i, reason := range reasons {
			if used[i] || !strings.HasPrefix(rest, reason) {
				continue
			}
			tail := rest[len(reason):]
			if tail != "" && !strings.HasPrefix(tail, "; ") {
				continue
			}
			used[i] = true
			next := append(acc, reason)
			if tail == "" {
				return next, true
			}
			if out, ok := match(tail[len("; "):], next); ok {
				return out, true
			}
			used[i] = false
		}
		return nil, false
	}
	return match(text, nil)
}

// restoreTranscriptNotes returns messages with the platform's transcript
// notes back in their Chinese source, so a client saving a transcript it read
// in English or Vietnamese, or sending the next turn on it, matches and
// stores the Chinese source. Only assistant messages carry the notes (in
// their reply and reasoning activity); user messages are left as typed.
// stored is the transcript the server keeps for the conversation (nil when
// there is none): a message with a stored counterpart gets back only the
// notes that counterpart carries, so a reply that merely quotes a translated
// note still matches the stored transcript.
func restoreTranscriptNotes(messages, stored []domain.AssistantMessage) []domain.AssistantMessage {
	var out []domain.AssistantMessage
	for i, message := range messages {
		if message.Role != "assistant" {
			continue
		}
		raw, err := json.Marshal(message)
		if err != nil {
			continue
		}
		var source string
		if i < len(stored) && stored[i].Role == "assistant" {
			if storedRaw, err := json.Marshal(stored[i]); err == nil {
				source = string(storedRaw)
			}
		}
		restored := locale.RestoreTranscriptNotesFrom(string(raw), source)
		if restored == string(raw) {
			continue
		}
		var cp domain.AssistantMessage
		if err := json.Unmarshal([]byte(restored), &cp); err != nil {
			continue
		}
		if out == nil {
			out = append([]domain.AssistantMessage(nil), messages...)
		}
		out[i] = cp
	}
	if out == nil {
		return messages
	}
	return out
}
