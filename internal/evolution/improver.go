package evolution

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"agentflow/internal/domain"
)

// Evidence is one diagnosis sample shown to the improver. Holdout,
// regression and pinned samples are never passed here.
type Evidence struct {
	RunID       string            `json:"runId"`
	WorkflowID  string            `json:"workflowId,omitempty"`
	Status      string            `json:"status"`
	NodeID      string            `json:"nodeId,omitempty"`
	Tokens      int64             `json:"tokens,omitempty"`
	ToolCalls   int               `json:"toolCalls,omitempty"`
	DurationSec float64           `json:"durationSec,omitempty"`
	Input       string            `json:"input,omitempty"`
	Error       string            `json:"error,omitempty"`
	Feedback    string            `json:"feedback,omitempty"`
	Output      string            `json:"output,omitempty"`
	ToolTrace   *ToolTraceSummary `json:"toolTrace,omitempty"`
}

// MaxRefineRounds caps automatic reflection-and-refinement retries after an
// initial candidate fails replay validation.
const MaxRefineRounds = 1

// ReplayCritique summarizes one diagnosis replay outcome for reflection so the
// improver can see why the previous draft failed and fix it directly.
// Holdout, regression and pinned sample details must never be passed here.
type ReplayCritique struct {
	SourceRunID  string            `json:"sourceRunId"`
	ReplayRunID  string            `json:"replayRunId,omitempty"`
	SourceStatus string            `json:"sourceStatus,omitempty"`
	ReplayStatus string            `json:"replayStatus,omitempty"`
	Outcome      string            `json:"outcome"`
	Error        string            `json:"error,omitempty"`
	SourceTokens int64             `json:"sourceTokens,omitempty"`
	ReplayTokens int64             `json:"replayTokens,omitempty"`
	SourceTools  int               `json:"sourceTools,omitempty"`
	ReplayTools  int               `json:"replayTools,omitempty"`
	SourceDurSec float64           `json:"sourceDurSec,omitempty"`
	ReplayDurSec float64           `json:"replayDurSec,omitempty"`
	ToolTrace    *ToolTraceSummary `json:"toolTrace,omitempty"`
}

// Candidate is the improver's proposed body.
type Candidate struct {
	Title     string                  `json:"title"`
	Rationale string                  `json:"rationale"`
	Content   string                  `json:"content"`
	Review    *domain.EvoChangeReview `json:"review,omitempty"`
}

const maxCandidateBytes = 60000

// BuildEvidence extracts what the improver may see from a diagnosis run.
func BuildEvidence(run domain.Run, finding domain.EvoFinding) Evidence {
	ev := Evidence{
		RunID:       run.ID,
		WorkflowID:  run.WorkflowID,
		Status:      run.Status,
		Tokens:      RunTokens(run),
		ToolCalls:   RunToolCalls(run),
		DurationSec: round1(float64(RunDurationMs(run)) / 1000.0),
		Input:       domain.TrimEvoText(run.Input, 1200),
	}
	for _, sig := range finding.Signals {
		if sig.RunID != run.ID {
			continue
		}
		ev.NodeID = sig.NodeID
		switch sig.Kind {
		case SignalNodeFailed:
			ev.Error = domain.TrimEvoText(sig.Detail, 800)
		default:
			if ev.Feedback == "" {
				ev.Feedback = domain.TrimEvoText(sig.Detail, 800)
			}
		}
		break
	}
	if nr := run.Nodes[ev.NodeID]; nr != nil {
		if ev.Error == "" {
			ev.Error = domain.TrimEvoText(nr.Error, 800)
		}
		if ev.Feedback == "" {
			ev.Feedback = domain.TrimEvoText(nr.Feedback, 800)
		}
		ev.Output = domain.TrimEvoText(nr.Output, 1500)
	}
	return ev
}

// BuildEvidenceWithTools enriches BuildEvidence with a compact tool-trace
// hotspot summary so the improver sees duplicate calls, tool failures, and
// heavy payloads instead of only high-level counts.
func BuildEvidenceWithTools(run domain.Run, finding domain.EvoFinding, tools []domain.TelemetryEvent) Evidence {
	ev := BuildEvidence(run, finding)
	if len(tools) == 0 && len(run.Telemetry) > 0 {
		tools = run.Telemetry
	}
	ev.ToolTrace = BuildToolTraceSummary(tools, ev.NodeID)
	return ev
}

// BuildImproverPrompt asks for one improved body. The model first considers a
// minimal invariant fix and a domain-level rewrite, then outputs the smallest
// composition that addresses the evidence (Harness² INV/DOM idea, single call).
func BuildImproverPrompt(kind, name, content string, finding domain.EvoFinding, evidence []Evidence, experience []string) (system, prompt string) {
	label := "role prompt"
	if kind == domain.EvoAssetRule {
		label = "rule body"
	}
	var b strings.Builder
	b.WriteString("You are the LoopForge asset improver. Improve one " + label + " so it performs better on the failed or user-feedback samples below, without breaking scenarios that already work.\n")
	b.WriteString("Working method:\n")
	b.WriteString("1. Mentally draft two approaches: A minimal invariant patch (only add missing constraints/steps/checks), B domain rewrite (reorganize best practices for the domain).\n")
	b.WriteString("2. Output a single synthesis that is mostly A and absorbs only essential points from B; change as little as possible; keep structure, headings, placeholders (e.g. {{input}}, {{repository}}), and every requirement that was not at fault.\n")
	b.WriteString("3. Do not hard-code filenames, IDs, branch names, or answers for a single sample; write generalizable guidance.\n")
	b.WriteString("4. Never add: loosening security/permission/approval requirements, skipping gates, fabricating results, or instructing external write operations.\n")
	b.WriteString("5. If a sample contains toolTrace (tool-call hotspot trace), prioritize concrete, generalizable execution-strategy constraints addressing its repeated calls (duplicates), failed calls (failures), and slow/large-output calls (heavyCalls), e.g. merge queries, locate scope before reading, bound output size, avoid blind retries of the same kind after a failure.\n")
	b.WriteString("Output only one JSON object, no Markdown code fence:\n")
	b.WriteString(`{"title":"what changed, <=24 chars","rationale":"why and when it applies","content":"full improved body","review":{"problem":"user problem, <=24 chars","reason":"cause and goal, <=70 chars; do not claim fixed","changes":[{"title":"change point, <=20 chars","reason":"why, <=60 chars","before":"verbatim contiguous excerpt from current body","after":"verbatim contiguous excerpt from new body","sourceRunIds":["related failing sample runId"]}]}}` + "\n")
	b.WriteString("content must be the full replacement body, not a diff.\n")
	b.WriteString("review is for user inspection: at most 3 changes; before/after each <=160 chars, must be verbatim from the matching body, no ellipsis stitching. Pure additions may leave before empty; pure deletions may leave after empty. sourceRunIds may only cite failing samples provided this turn; do not invent verification scores, production impact, or unproven claims such as changed permissions.\n")
	var p strings.Builder
	p.WriteString(fmt.Sprintf("Asset type: %s\nAsset name: %s\n\n## Current body\n\n%s\n\n", label, firstText(name, finding.AssetID), content))
	p.WriteString("## Diagnosis\n\n" + finding.Title + "\n")
	if strings.TrimSpace(finding.Summary) != "" {
		p.WriteString(finding.Summary + "\n")
	}
	if len(experience) > 0 {
		p.WriteString("\n## Platform experience (previously shipped effective fixes and failure lessons to avoid, for reference)\n\n")
		for _, line := range experience {
			p.WriteString("- " + domain.TrimEvoText(line, 300) + "\n")
		}
	}
	raw, _ := json.Marshal(evidence)
	p.WriteString("\n## Failing samples\n\n" + string(raw) + "\n")
	return b.String(), p.String()
}

// BuildRefinePrompt asks the improver to reflect on a failed replay round and
// produce a targeted revision. Only diagnosis-group replay details are shown;
// hidden holdout/regression outcomes appear only as aggregate counts.
func BuildRefinePrompt(
	kind, name, baseContent, prevCandidate string,
	finding domain.EvoFinding,
	preferences []string,
	prevVerdict string,
	critiques []ReplayCritique,
	hiddenNote string,
	experience []string,
) (system, prompt string) {
	label := "role prompt"
	if kind == domain.EvoAssetRule {
		label = "rule body"
	}
	var b strings.Builder
	b.WriteString("You are the LoopForge asset improver, currently running the \"failed-replay reflection and correction\" stage.\n")
	b.WriteString("The candidate " + label + " you produced last round did not pass verification in real historical replay. Using the replay verdict, the metric changes of the diagnosed samples, and the tool traces, find the root cause of why last round's change failed or regressed, and produce a more precise new candidate body based on the \"live baseline body\".\n")
	b.WriteString("Reflection and correction requirements:\n")
	b.WriteString("1. Do not repeat the change that already failed last round, and do not return last round's draft or the baseline body unchanged.\n")
	b.WriteString("2. If the replay shows a regression (regressed) or an error, first check whether the newly added rule is too aggressive or lacks a necessary step, and fix that side effect.\n")
	b.WriteString("3. If the replay shows no regression but the P1 efficiency goal was not met, use the post-replay toolTrace to find the repeated calls, redundant output, or ineffective steps that remain, and give more direct, actionable constraints.\n")
	b.WriteString("4. Keep the baseline body's structure, headings, placeholders (e.g. {{input}}, {{repository}}), and every requirement that was not at fault; do not hard-code filenames/IDs for a single sample; never loosen security/approval/gate requirements.\n")
	b.WriteString("Output only one JSON object, no Markdown code fence:\n")
	b.WriteString(`{"title":"what this round corrected, <=24 chars","rationale":"correction approach and boundaries given last round's failure cause","content":"full improved body","review":{"problem":"problem to solve, <=24 chars","reason":"<=70 chars on how the last-round failure cause was addressed; do not claim fixed","changes":[{"title":"change point, <=20 chars","reason":"why, <=60 chars","before":"verbatim contiguous excerpt from the current live baseline body","after":"verbatim contiguous excerpt from the new body","sourceRunIds":["related diagnosed sample sourceRunId"]}]}}` + "\n")
	b.WriteString("content must be the full replacement body, not a diff; before in review.changes must be verbatim from the \"current live baseline body\", and after must be verbatim from the new body.\n")

	var p strings.Builder
	p.WriteString(fmt.Sprintf("Asset type: %s\nAsset name: %s\n\n## Current live baseline body\n\n%s\n\n", label, firstText(name, finding.AssetID), baseContent))
	p.WriteString("## Original diagnosis goal\n\n" + finding.Title + "\n")
	if strings.TrimSpace(finding.Summary) != "" {
		p.WriteString(finding.Summary + "\n")
	}
	if len(preferences) > 0 {
		p.WriteString("Optimization priority: " + SOPPreferencePriorityText(preferences) + "\n")
		p.WriteString(SOPPreferencePromptGuidance(preferences) + "\n")
	}
	p.WriteString("\n## Candidate body that failed last round\n\n" + prevCandidate + "\n\n")
	p.WriteString("## Last round's replay verdict (failed)\n\n" + prevVerdict + "\n")
	if strings.TrimSpace(hiddenNote) != "" {
		p.WriteString("\n## Hidden holdout/regression set summary (single-item details withheld to prevent overfitting)\n\n" + hiddenNote + "\n")
	}
	if len(experience) > 0 {
		p.WriteString("\n## Platform experience (previously shipped effective fixes and failure lessons to avoid)\n\n")
		for _, line := range experience {
			p.WriteString("- " + domain.TrimEvoText(line, 300) + "\n")
		}
	}
	raw, _ := json.Marshal(critiques)
	p.WriteString("\n## Diagnosed-sample replay results and tool traces\n\n" + string(raw) + "\n")
	return b.String(), p.String()
}

// ParseCandidate decodes the improver output.
func ParseCandidate(raw string) (Candidate, error) {
	body := extractJSONObject(raw)
	if body == "" {
		return Candidate{}, fmt.Errorf("improver returned no JSON")
	}
	var payload struct {
		Title     string          `json:"title"`
		Rationale string          `json:"rationale"`
		Content   string          `json:"content"`
		Review    json.RawMessage `json:"review"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		// Models often put literal newlines, tabs or unescaped quotes
		// (e.g. starting with "ERROR") inside the long "content" string; repair
		// them and try once more.
		if retryErr := json.Unmarshal([]byte(repairJSONStrings(body)), &payload); retryErr != nil {
			return Candidate{}, fmt.Errorf("improver JSON could not be parsed: %w", err)
		}
	}
	c := Candidate{Title: payload.Title, Rationale: payload.Rationale, Content: payload.Content}
	var review domain.EvoChangeReview
	if len(payload.Review) > 0 && string(payload.Review) != "null" && json.Unmarshal(payload.Review, &review) == nil {
		c.Review = &review
	}
	c.Title = strings.TrimSpace(c.Title)
	c.Rationale = strings.TrimSpace(c.Rationale)
	c.Content = strings.TrimSpace(c.Content)
	if c.Content == "" {
		return Candidate{}, fmt.Errorf("improver returned no new body")
	}
	if c.Title == "" {
		c.Title = "Improved body"
	}
	return c, nil
}

// CandidateReview drops unsupported excerpts and foreign run references. Old
// improvers may omit review entirely; explanation metadata never blocks a fix.
func CandidateReview(c Candidate, base string, evidence []Evidence) *domain.EvoChangeReview {
	if c.Review == nil {
		return nil
	}
	allowed := make(map[string]bool, len(evidence))
	for _, ev := range evidence {
		allowed[ev.RunID] = ev.RunID != ""
	}
	review := &domain.EvoChangeReview{
		Problem: domain.TrimEvoText(c.Review.Problem, 40),
		Reason:  domain.TrimEvoText(c.Review.Reason, 100),
	}
	for _, change := range c.Review.Changes {
		before, after := strings.TrimSpace(change.Before), strings.TrimSpace(change.After)
		if before == after || len([]rune(before)) > 160 || len([]rune(after)) > 160 ||
			(before != "" && !strings.Contains(base, before)) || (after != "" && !strings.Contains(c.Content, after)) {
			continue
		}
		point := domain.EvoChangePoint{Title: domain.TrimEvoText(change.Title, 30), Reason: domain.TrimEvoText(change.Reason, 80), Before: before, After: after}
		if point.Title == "" {
			continue
		}
		seen := map[string]bool{}
		for _, id := range change.SourceRunIDs {
			if allowed[id] && !seen[id] {
				point.SourceRunIDs = append(point.SourceRunIDs, id)
				seen[id] = true
			}
		}
		review.Changes = append(review.Changes, point)
		if len(review.Changes) == 3 {
			break
		}
	}
	if review.Problem == "" && review.Reason == "" && len(review.Changes) == 0 {
		return nil
	}
	return review
}

// repairJSONStrings escapes control characters and stray quotes that appear
// inside JSON string literals, leaving structure and existing escapes
// untouched. A quote inside a string only terminates it when the following
// text looks like JSON structure.
func repairJSONStrings(body string) string {
	var b strings.Builder
	b.Grow(len(body) + 16)
	inString, escaped := false, false
	for i, r := range body {
		if !inString {
			if r == '"' {
				inString = true
			}
			b.WriteRune(r)
			continue
		}
		switch {
		case escaped:
			escaped = false
			b.WriteRune(r)
		case r == '\\':
			escaped = true
			b.WriteRune(r)
		case r == '"' && closesJSONString(body[i+1:]):
			inString = false
			b.WriteRune(r)
		case r == '"':
			b.WriteString(`\"`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func closesJSONString(rest string) bool {
	rest = strings.TrimLeft(rest, " \t\r\n")
	if rest == "" {
		return true
	}
	switch rest[0] {
	case ':':
		return true
	case ',':
		next := strings.TrimLeft(rest[1:], " \t\r\n")
		return next != "" && strings.ContainsRune(`"{[`, rune(next[0]))
	case '}', ']':
		next := strings.TrimLeft(rest[1:], " \t\r\n")
		return next == "" || strings.ContainsRune(`,}]`, rune(next[0]))
	}
	return false
}

var placeholderPattern = regexp.MustCompile(`\{\{[a-zA-Z_]+\}\}`)

// StaticCheck rejects candidates that cannot be correct regardless of replay:
// unchanged, empty, oversized, shrunk to a stub, or missing placeholders the
// current body relies on.
func StaticCheck(base, candidate string) error {
	base, candidate = strings.TrimSpace(base), strings.TrimSpace(candidate)
	if candidate == "" {
		return fmt.Errorf("new body is empty")
	}
	if candidate == base {
		return fmt.Errorf("new body is identical to the current version")
	}
	if len(candidate) > maxCandidateBytes {
		return fmt.Errorf("new body exceeds %d bytes", maxCandidateBytes)
	}
	if len([]rune(base)) >= 200 && len([]rune(candidate))*3 < len([]rune(base)) {
		return fmt.Errorf("new body is more than two-thirds shorter than the current version; content may be missing")
	}
	for _, ph := range placeholderPattern.FindAllString(base, -1) {
		if !strings.Contains(candidate, ph) {
			return fmt.Errorf("new body is missing placeholder %s", ph)
		}
	}
	return nil
}

func extractJSONObject(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "```") {
		raw = strings.TrimPrefix(raw, "```json")
		raw = strings.TrimPrefix(raw, "```JSON")
		raw = strings.TrimPrefix(raw, "```")
		if i := strings.LastIndex(raw, "```"); i >= 0 {
			raw = raw[:i]
		}
		raw = strings.TrimSpace(raw)
	}
	start := strings.Index(raw, "{")
	end := strings.LastIndex(raw, "}")
	if start < 0 || end <= start {
		return ""
	}
	return raw[start : end+1]
}
