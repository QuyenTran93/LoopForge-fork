package httpapi

import (
	"encoding/json"

	"agentflow/internal/domain"
	"agentflow/internal/locale"

	"github.com/gin-gonic/gin"
)

// Run views carry platform copy the engine stored in the run's content
// language (events, node errors, activity, skip reasons) next to agent
// output. These helpers translate the platform copy for the display language
// of the request reading the run; stored runs stay unchanged.

// localizeRunCopy translates the platform copy of a public run view for lang.
// Node output is agent transcript: only the platform's transcript notes are
// replaced there.
func localizeRunCopy(run domain.Run, lang locale.Language) domain.Run {
	if !lang.IsEnglish() {
		return run
	}
	if len(run.Events) > 0 {
		events := make([]domain.RunEvent, len(run.Events))
		for i, event := range run.Events {
			event.Message = lang.Display(event.Message)
			events[i] = event
		}
		run.Events = events
	}
	for _, n := range run.Nodes {
		if n == nil {
			continue
		}
		n.Error = lang.Display(n.Error)
		n.Activity = lang.Display(n.Activity)
		n.SkipReason = lang.Display(n.SkipReason)
		n.Feedback = lang.Display(n.Feedback)
		n.Output = lang.Transcript(n.Output)
		n.OutputTail = lang.Transcript(n.OutputTail)
	}
	if run.Deferral != nil {
		deferral := *run.Deferral
		deferral.Reason = lang.Display(deferral.Reason)
		run.Deferral = &deferral
	}
	return run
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
// prerequisites; other reasons were stored in the job's content language and
// are translated through the catalog. The stored blockers are not modified.
func localizeScheduleBlockers(blockers []domain.ScheduleJobBlocker, lang locale.Language) []domain.ScheduleJobBlocker {
	if !lang.IsEnglish() || len(blockers) == 0 {
		return blockers
	}
	out := make([]domain.ScheduleJobBlocker, len(blockers))
	for i, blocker := range blockers {
		if blocker.Kind == domain.ScheduleBlockerDependency && len(blocker.Prerequisites) > 0 {
			blocker.Reason = domain.IssuePrerequisitesBlockedReason(blocker.Prerequisites, lang)
		} else {
			blocker.Reason = lang.Display(blocker.Reason)
		}
		out[i] = blocker
	}
	return out
}
