package repo

import (
	"sort"

	"agentflow/internal/domain"
)

// OpenUrgentIssues lists open requirements of a preempting priority, oldest
// number first per project. The scheduler polls it often, so the priority is
// filtered in SQL and an empty result costs one indexed scan.
func (r *IssuesRepo) OpenUrgentIssues() []domain.Issue {
	expr := "json_extract(payload, '$.priority')"
	if r.isMySQL() {
		expr = "JSON_UNQUOTE(JSON_EXTRACT(payload, '$.priority'))"
	}
	var rows []issueRow
	if err := r.DB.Where("(status IS NULL OR status NOT IN ?)", []string{"done", "closed", "cancelled"}).
		Where("LOWER(TRIM("+expr+")) = ?", "urgent").Find(&rows).Error; err != nil {
		return nil
	}
	out := make([]domain.Issue, 0, len(rows))
	for _, row := range rows {
		var issue domain.Issue
		if jsonUnmarshal(row.Payload, &issue) != nil || !domain.Preempting(issue.PriorityRank()) {
			continue
		}
		issue.AssigneeUserID = 0
		if row.AssigneeUserID != nil {
			issue.AssigneeUserID = *row.AssigneeUserID
		}
		out = append(out, issue)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].ProjectID != out[j].ProjectID {
			return out[i].ProjectID < out[j].ProjectID
		}
		return out[i].Number < out[j].Number
	})
	return out
}

// IssuePriorityRanks returns the current queue rank of each listed issue;
// missing issues are absent from the result.
func (r *IssuesRepo) IssuePriorityRanks(ids []string) (map[string]int, error) {
	out := make(map[string]int, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var rows []issueRow
	if err := r.DB.Select("id", "payload").Where("id IN ?", ids).Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		var issue struct {
			Priority string `json:"priority"`
		}
		_ = jsonUnmarshal(row.Payload, &issue)
		out[row.ID] = domain.IssuePriorityRank(issue.Priority)
	}
	return out, nil
}
