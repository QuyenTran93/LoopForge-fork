package httpapi

import (
	"bytes"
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
			cp.Activity = lang.DisplayFreeText(cp.Activity)
			cp.SkipReason = lang.DisplayFreeText(cp.SkipReason)
			cp.Feedback = lang.Transcript(cp.Feedback)
			cp.Output = localizeNodeOutput(cp.Output, lang)
			cp.OutputTail = localizeNodeOutput(cp.OutputTail, lang)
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

// localizeNodeOutput replaces transcript notes in a node's output. The
// summary the engine stores for a script that printed nothing is platform
// copy as a whole and is translated with its status.
func localizeNodeOutput(output string, lang locale.Language) string {
	if translated, ok := displayScriptStatus(output, scriptResultKey, 1, lang); ok {
		return translated
	}
	return lang.Transcript(output)
}

// nodeNameEvents are run events whose whole message is a node name followed
// by short engine copy (node.Name + " 开始执行", " 已完成",
// " 启动子流程 " + child run id). Their message is translated only through
// the catalog keys the engine writes for that event, with the node name kept
// as written: broader catalog patterns would capture part of a name.
var nodeNameEvents = map[string][]string{
	"node.started":   {"%s 开始执行"},
	"node.succeeded": {"%s 已完成", "%s 已跳过（非前端仓库）"},
	"sop.started":    {"%s 启动子流程 %s"},
}

// labeledCopy is engine copy written as a catalog label followed by a value
// of its own: a gate or node name, a decision or an agent's detail.
type labeledCopy struct {
	key, sep string
	// freeText marks a value that may be someone's own words (an agent's
	// request, a tool error): it only gets exact or anchored catalog copy.
	// Other values (names, decisions) are kept as written.
	freeText bool
}

// gateEventLabels are the labeled messages of gate and confirmation run
// events ("等待人工验证：" + gate name, "Agent 请求人工确认：" + detail).
var gateEventLabels = map[string][]labeledCopy{
	"gate.waiting": {
		{key: "等待人工验证："},
		{key: "Agent 请求人工确认", sep: "：", freeText: true},
	},
}

// gateTelemetryLabels are the labeled messages of gate telemetry, by event
// name ("门禁开始：" + gate name, "收到 Agent 节点终态：" + decision).
var gateTelemetryLabels = map[string][]labeledCopy{
	"process.started":      {{key: "门禁开始："}},
	"process.finished":     {{key: "门禁未通过："}, {key: "门禁通过："}},
	"gate.mr.passed":       {{key: "门禁通过："}},
	"gate.mr.failed":       {{key: "门禁未通过："}},
	"gate.submit.received": {{key: "收到 Agent 节点终态："}},
}

// displayLabeled translates message through the first matching label.
func displayLabeled(message string, labels []labeledCopy, lang locale.Language) (string, bool) {
	for _, label := range labels {
		var value func(string) string
		if label.freeText {
			value = lang.DisplayFreeText
		}
		if translated, ok := lang.DisplayLabeled(message, label.key, label.sep, value); ok {
			return translated, true
		}
	}
	return message, false
}

// scriptCompletedKey is the engine's script completion message; its status
// value is catalog copy too ("成功" or "失败").
const scriptCompletedKey = "%s 脚本执行%s · %d ms · 输出 %d bytes"

// scriptResultKey is the summary the engine stores as a script's output when
// the script printed nothing; its status value is catalog copy too.
const scriptResultKey = "# 脚本执行结果\n\n- 语言：%s\n- 状态：%s\n- 耗时：%d ms\n- 标准输出：无\n"

// displayScriptStatus translates a script message written from key, with its
// status (the value at statusIndex) translated as well.
func displayScriptStatus(text, key string, statusIndex int, lang locale.Language) (string, bool) {
	return lang.DisplayPattern(text, key, func(i int, v string) string {
		if i == statusIndex {
			return lang.DisplayFreeText(v)
		}
		return v
	})
}

// localizeRunEvent translates one run event message for lang. Any message
// other than the node name and labeled gate copy above may carry a
// reviewer's note, a tool's error or an agent's words, so it only gets exact
// or anchored catalog copy (locale.DisplayFreeText).
func localizeRunEvent(event domain.RunEvent, lang locale.Language) domain.RunEvent {
	if keys, ok := nodeNameEvents[event.Type]; ok {
		for _, key := range keys {
			if translated, ok := lang.DisplayPattern(event.Message, key, nil); ok {
				event.Message = translated
				return event
			}
		}
		event.Message = lang.ExactMessage(event.Message)
		return event
	}
	if translated, ok := displayLabeled(event.Message, gateEventLabels[event.Type], lang); ok {
		event.Message = translated
		return event
	}
	event.Message = lang.DisplayFreeText(event.Message)
	return event
}

// localizeRunEvents returns a translated copy of run events for lang.
func localizeRunEvents(events []domain.RunEvent, lang locale.Language) []domain.RunEvent {
	if !lang.IsEnglish() || len(events) == 0 {
		return events
	}
	out := make([]domain.RunEvent, len(events))
	for i, event := range events {
		out[i] = localizeRunEvent(event, lang)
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
	if translated, ok := displayLabeled(event.Message, gateTelemetryLabels[event.Name], lang); ok {
		event.Message = translated
		return event
	}
	if event.Name == "script.completed" {
		if translated, ok := displayScriptStatus(event.Message, scriptCompletedKey, 1, lang); ok {
			event.Message = translated
			return event
		}
	}
	if !agentTelemetryCategories[event.Category] {
		event.Message = lang.DisplayFreeText(event.Message)
	}
	event.Message = lang.Transcript(event.Message)
	return event
}

// transcriptJSON encodes payload and replaces the platform's transcript
// notes for lang. Only platform copy is translated: a user message (an
// object with role "user" and content) is what a person typed, so a note it
// quotes stays as written. Payloads that carry no note are returned as
// encoded.
func transcriptJSON(payload any, lang locale.Language) ([]byte, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	if !lang.IsEnglish() || !containsTranscriptNote(raw) {
		return raw, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var tree any
	if err := decoder.Decode(&tree); err != nil {
		return nil, err
	}
	return json.Marshal(translateTranscriptTree(tree, lang))
}

func containsTranscriptNote(raw []byte) bool {
	for _, note := range locale.TranscriptNotes() {
		if bytes.Contains(raw, []byte(note)) {
			return true
		}
	}
	return false
}

// translateTranscriptTree replaces transcript notes in the string values of a
// decoded JSON value, skipping user messages.
func translateTranscriptTree(value any, lang locale.Language) any {
	switch v := value.(type) {
	case string:
		return lang.Transcript(v)
	case []any:
		for i, item := range v {
			v[i] = translateTranscriptTree(item, lang)
		}
		return v
	case map[string]any:
		if isUserMessage(v) {
			return v
		}
		for k, item := range v {
			v[k] = translateTranscriptTree(item, lang)
		}
		return v
	}
	return value
}

func isUserMessage(object map[string]any) bool {
	role, _ := object["role"].(string)
	_, hasContent := object["content"]
	return role == "user" && hasContent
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
				st.Reason = lang.DisplayFreeText(st.Reason)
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
		return lang.DisplayFreeText(reason)
	}
	return lang.DisplayFreeText(head) + lang.ExactMessage(alignRunStartFailedSeparator) + lang.DisplayFreeText(cause)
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
// stores the Chinese source. stored is the transcript the server keeps for
// the conversation (nil when there is none). A message that equals its stored
// counterpart once the notes are normalized on both sides is the stored
// message read in another language, so the stored message is kept as is:
// that covers user messages and replies that quote a note or its
// translation. Other assistant messages (new ones, or ones the client
// changed) get the notes back; user messages are left as typed.
func restoreTranscriptNotes(messages, stored []domain.AssistantMessage) []domain.AssistantMessage {
	var out []domain.AssistantMessage
	set := func(i int, message domain.AssistantMessage) {
		if out == nil {
			out = append([]domain.AssistantMessage(nil), messages...)
		}
		out[i] = message
	}
	for i, message := range messages {
		raw, err := json.Marshal(message)
		if err != nil {
			continue
		}
		var source string
		if i < len(stored) && stored[i].Role == message.Role {
			if storedRaw, err := json.Marshal(stored[i]); err == nil {
				source = string(storedRaw)
			}
		}
		if source != "" {
			if string(raw) == source {
				continue
			}
			if locale.NormalizeTranscriptNotes(string(raw)) == locale.NormalizeTranscriptNotes(source) {
				set(i, stored[i])
				continue
			}
		}
		if message.Role != "assistant" {
			continue
		}
		restored := locale.RestoreTranscriptNotesFrom(string(raw), source)
		if restored == string(raw) {
			continue
		}
		var cp domain.AssistantMessage
		if err := json.Unmarshal([]byte(restored), &cp); err != nil {
			continue
		}
		set(i, cp)
	}
	if out == nil {
		return messages
	}
	return out
}
