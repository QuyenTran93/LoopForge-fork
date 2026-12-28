package repo

import (
	"unicode/utf8"

	"agentflow/internal/domain"
	"gorm.io/gorm"
)

// epicChildPromptInputs returns the prompt of each listed run that carries an
// epic-children block (domain.EpicChildrenPromptHeading), keyed by run ID.
// Run summaries do not load the prompt; MR recovery needs it to skip the
// child MRs an epic run quotes (domain.EpicChildMRKeys).
func epicChildPromptInputs(db *gorm.DB, runIDs []string) map[string]string {
	out := map[string]string{}
	if db == nil || len(runIDs) == 0 {
		return out
	}
	for start := 0; start < len(runIDs); start += 500 {
		var rows []struct {
			ID    string `gorm:"column:id"`
			Input string `gorm:"column:input"`
		}
		if err := db.Table("runs").Select("id", "input").
			Where("id IN ? AND input LIKE ?", runIDs[start:min(start+500, len(runIDs))], "%"+domain.EpicChildrenPromptHeading+"%").
			Find(&rows).Error; err != nil {
			continue
		}
		for _, row := range rows {
			out[row.ID] = row.Input
		}
	}
	return out
}

// runSummaryInputLimit is the prompt length run summaries load
// (SUBSTR(input, 1, 500) in the run summary list query).
const runSummaryInputLimit = 500

// withEpicChildPrompt replaces a run summary's missing or truncated prompt
// with the full one when it carries an epic-children block, so MR recovery
// can skip the child MRs it lists. A prompt shorter than the summary limit
// is already complete and is kept as is.
func (r *DeliveryRepo) withEpicChildPrompt(run domain.Run) domain.Run {
	if run.ID == "" || (run.Input != "" && utf8.RuneCountInString(run.Input) < runSummaryInputLimit) {
		return run
	}
	if input, ok := epicChildPromptInputs(r.DB, []string{run.ID})[run.ID]; ok {
		run.Input = input
	}
	return run
}
