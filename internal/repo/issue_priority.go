package repo

import (
	"sort"
	"strings"

	"agentflow/internal/domain"

	"gorm.io/gorm"
)

// issuePriorityColumn is the indexed copy of payload.priority.
func issuePriorityColumn(priority string) string {
	priority = strings.ToLower(strings.TrimSpace(priority))
	if len(priority) > 32 {
		priority = priority[:32]
	}
	return priority
}

// OpenUrgentIssues lists open requirements of a preempting priority, oldest
// number first per project. The scheduler polls it every tick, so it reads
// the indexed priority column: with no urgent issue it is one empty index
// range, independent of the table size.
func (r *IssuesRepo) OpenUrgentIssues() []domain.Issue {
	var rows []issueRow
	if err := openUrgentIssuesScope(r.DB).Find(&rows).Error; err != nil {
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

// openUrgentIssuesScope is OpenUrgentIssues' query, shared with the MySQL
// test that checks it stays on idx_issues_priority_status.
func openUrgentIssuesScope(db *gorm.DB) *gorm.DB {
	return db.Model(&issueRow{}).Where("priority = ?", "urgent").
		Where("(status IS NULL OR status NOT IN ?)", []string{"done", "closed", "cancelled"})
}

// IssuePriorityRanks returns the current queue rank of each listed issue;
// missing issues are absent from the result.
func (r *IssuesRepo) IssuePriorityRanks(ids []string) (map[string]int, error) {
	out := make(map[string]int, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var rows []issueRow
	if err := r.DB.Select("id", "priority").Where("id IN ?", ids).Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ID] = domain.IssuePriorityRank(row.Priority)
	}
	return out, nil
}
