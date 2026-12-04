package evolution

import (
	"encoding/json"
	"fmt"
	"strings"

	"agentflow/internal/domain"
)

// DefaultSemanticChecklist defines binary yes/no criteria for Layer 3 AI
// reference comparison (used only when Layer 2 passes and Layer 1 process
// scores are close).
var DefaultSemanticChecklist = []string{
	"Conclusions/deliverables are accurate and complete, with no key steps missing",
	"Expression is concise and clear, with no obvious filler or digression",
	"Follows the original task constraints without introducing wrong assumptions",
}

// BuildSemanticJudgePrompt constructs a low-variance binary-checklist pairwise
// comparison prompt. When swapped is true, New is presented as Option A and Old
// as Option B to neutralize LLM position bias.
func BuildSemanticJudgePrompt(oldOut, newOut string, swapped bool, checklist []string) (string, string) {
	if len(checklist) == 0 {
		checklist = DefaultSemanticChecklist
	}
	system := `You are an output quality review assistant. Compare objectively only, do not give 0-100 scores, and output strict JSON only:
{"winner":"A|B|tie","checklist":[{"criterion":"...","aPass":true,"bPass":true}],"summary":"one-sentence conclusion"}
Criterion: if the two versions are substantively equivalent, return "tie" directly.`

	optA, optB := oldOut, newOut
	if swapped {
		optA, optB = newOut, oldOut
	}
	var sb strings.Builder
	sb.WriteString("Compare the two outputs against the following yes/no checklist (ignore wording or length preferences; judge business quality only):\n")
	for i, c := range checklist {
		sb.WriteString(fmt.Sprintf("%d. %s\n", i+1, c))
	}
	sb.WriteString("\n--- Option A ---\n")
	sb.WriteString(domain.TrimEvoText(optA, 2400))
	sb.WriteString("\n\n--- Option B ---\n")
	sb.WriteString(domain.TrimEvoText(optB, 2400))
	sb.WriteString("\n")
	return system, sb.String()
}

// ParseSemanticJudgeResponse parses one round of Layer 3 pairwise comparison and
// maps A/B back to canonical "old" | "new" | "tie".
func ParseSemanticJudgeResponse(raw string, swapped bool) (winner string, items []domain.EvoSemanticCheckItem, ok bool) {
	body := extractJSONObject(raw)
	if body == "" {
		return "", nil, false
	}
	var parsed struct {
		Winner    string `json:"winner"`
		Checklist []struct {
			Criterion string `json:"criterion"`
			APass     bool   `json:"aPass"`
			BPass     bool   `json:"bPass"`
		} `json:"checklist"`
	}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		return "", nil, false
	}
	w := strings.ToUpper(strings.TrimSpace(parsed.Winner))
	switch w {
	case "A":
		if swapped {
			winner = "new"
		} else {
			winner = "old"
		}
	case "B":
		if swapped {
			winner = "old"
		} else {
			winner = "new"
		}
	case "TIE":
		winner = "tie"
	default:
		return "", nil, false
	}
	items = make([]domain.EvoSemanticCheckItem, 0, len(parsed.Checklist))
	for _, c := range parsed.Checklist {
		crit := strings.TrimSpace(c.Criterion)
		if crit == "" {
			continue
		}
		item := domain.EvoSemanticCheckItem{Criterion: crit}
		if swapped {
			item.NewPass = c.APass
			item.OldPass = c.BPass
		} else {
			item.OldPass = c.APass
			item.NewPass = c.BPass
		}
		items = append(items, item)
	}
	return winner, items, true
}

// CombineSemanticJudgeRounds merges round 1 (Old=A, New=B) and swapped round 2
// (New=A, Old=B). A directional winner is accepted ONLY when both rounds agree;
// any disagreement is marked inconsistent (position bias neutralized).
func CombineSemanticJudgeRounds(r1Winner, r2Winner string, r1Items, r2Items []domain.EvoSemanticCheckItem, model string) domain.EvoSemanticComparison {
	cmp := domain.EvoSemanticComparison{
		Model:        strings.TrimSpace(model),
		Round1Winner: r1Winner,
		Round2Winner: r2Winner,
	}
	if len(r1Items) > 0 {
		cmp.Checklist = r1Items
	} else if len(r2Items) > 0 {
		cmp.Checklist = r2Items
	}
	if r1Winner != "" && r1Winner == r2Winner {
		cmp.Consistent = true
		cmp.Winner = r1Winner
		switch r1Winner {
		case "new":
			cmp.Summary = "AI order-swapped double review agrees (2/2): the candidate version has better content quality (reference only, not counted in the main score)"
		case "old":
			cmp.Summary = "AI order-swapped double review agrees (2/2): the old version has better content quality (reference only, not counted in the main score)"
		default:
			cmp.Summary = "AI order-swapped double review agrees (2/2): both versions have equal content quality (reference only)"
		}
		return cmp
	}
	cmp.Consistent = false
	cmp.Winner = "inconsistent"
	cmp.Summary = fmt.Sprintf("AI order-swapped double review disagrees (review 1=%s, swapped review 2=%s); ignored automatically to avoid bias", r1Winner, r2Winner)
	return cmp
}
