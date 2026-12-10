package repo

import (
	"sort"
	"strings"

	"agentflow/internal/domain"

	"gorm.io/gorm"
)

// ProjectIssues returns every requirement of one project, the scope parent
// and prerequisite links are resolved in.
func (r *IssuesRepo) ProjectIssues(projectID string) []domain.Issue {
	issues, _ := projectIssues(r.DB, projectID)
	return issues
}

func projectIssues(db *gorm.DB, projectID string) ([]domain.Issue, error) {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return nil, nil
	}
	var rows []issueRow
	if err := db.Where("project_id = ?", projectID).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]domain.Issue, 0, len(rows))
	for _, row := range rows {
		var issue domain.Issue
		if jsonUnmarshal(row.Payload, &issue) != nil {
			continue
		}
		issue.AssigneeUserID = 0
		if row.AssigneeUserID != nil {
			issue.AssigneeUserID = *row.AssigneeUserID
		}
		out = append(out, issue)
	}
	return out, nil
}

// PutIssueWithRelations saves issue, with images and attachments when it is
// new, while it holds its project's row lock. relate settles the parent and
// prerequisites against the project's requirements as they are under that
// lock, so two concurrent saves cannot each pass on a stale graph and together
// form a cycle. An error from relate aborts the save and is returned unchanged.
func (r *IssuesRepo) PutIssueWithRelations(issue domain.Issue, images []IssueImage, attachments []IssueAttachment, relate func(*domain.Issue, []domain.Issue) error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	issue, err := r.prepareIssueForSave(issue, false, false)
	if err != nil {
		return err
	}
	return r.DB.Transaction(func(tx *gorm.DB) error {
		if err := r.locking(tx).Select("id").Where("id = ?", issue.ProjectID).Take(&projectRow{}).Error; err != nil {
			return err
		}
		current, err := projectIssues(tx, issue.ProjectID)
		if err != nil {
			return err
		}
		if err := relate(&issue, current); err != nil {
			return err
		}
		if len(images) == 0 && len(attachments) == 0 {
			return upsert(tx, "issues", issueValues(issue))
		}
		return createIssueWithAssets(tx, issue, images, attachments)
	})
}

// UnmetIssuePrerequisites lists the unfinished requirements issue still
// waits for.
func (r *IssuesRepo) UnmetIssuePrerequisites(issue domain.Issue) []domain.IssuePrerequisite {
	if len(issue.DependsOn) == 0 && !r.issueHasChildren(issue) {
		return nil
	}
	return domain.UnmetIssuePrerequisites(issue, r.ProjectIssues(issue.ProjectID))
}

func (r *IssuesRepo) issueHasChildren(issue domain.Issue) bool {
	var count int64
	err := r.DB.Model(&issueRow{}).
		Where("project_id = ? AND "+r.sqlPayloadJSONText("parentId")+" = ?", issue.ProjectID, issue.ID).
		Count(&count).Error
	return err != nil || count > 0
}

// DeferredRerunReady is the one rule deciding whether a requirement whose
// LOOP was deferred to wait for other requirements may run again now. It
// returns the deferred task the rerun continues when:
//   - the newest task of the issue is deferred,
//   - the issue is not finished, cancelled, blocked, ignored by automation,
//     without LOOP, or otherwise blocked from execution,
//   - no prerequisite is still unfinished, and
//   - fewer than domain.MaxIssueDeferrals tasks in a row were deferred.
//
// A task whose run already ended deferred counts as deferred even before task
// reconciliation stored that status, so background callers do not depend on
// someone listing tasks first. Every caller (dispatch, automatic start,
// scheduler, issue view) must use this instead of repeating the conditions.
func (r *IssuesRepo) DeferredRerunReady(issue domain.Issue) (domain.Task, bool) {
	if strings.TrimSpace(issue.ID) == "" || issue.Completed() || issue.Status == "cancelled" || issue.Status == "blocked" ||
		issue.AutomationState == "ignored" || issue.WithoutSOP() || issue.ExecutionBlockedReason() != "" {
		return domain.Task{}, false
	}
	tasks := payloadList[domain.Task](r.DB, "tasks", "issue_id = ?", issue.ID)
	deferred, count := DeferredTaskStreak(tasks, r.SettledTaskStatus(tasks))
	if count == 0 || count >= domain.MaxIssueDeferrals {
		return domain.Task{}, false
	}
	if len(r.UnmetIssuePrerequisites(issue)) > 0 {
		return domain.Task{}, false
	}
	deferred.Status = domain.TaskStatusDeferred
	return deferred, true
}

// DeferredTaskStreak orders one issue's tasks newest first (later CreatedAt,
// then larger ID, as task reconciliation picks the latest task) and returns
// the newest task with the number of consecutive deferred tasks it starts.
// count is 0 when the newest task is not deferred. status reads a task's
// status; nil uses the stored one.
func DeferredTaskStreak(tasks []domain.Task, status func(domain.Task) string) (latest domain.Task, count int) {
	if len(tasks) == 0 {
		return domain.Task{}, 0
	}
	if status == nil {
		status = func(task domain.Task) string { return task.Status }
	}
	ordered := append([]domain.Task(nil), tasks...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if !ordered[i].CreatedAt.Equal(ordered[j].CreatedAt) {
			return ordered[i].CreatedAt.After(ordered[j].CreatedAt)
		}
		return ordered[i].ID > ordered[j].ID
	})
	for _, task := range ordered {
		if status(task) != domain.TaskStatusDeferred {
			break
		}
		count++
	}
	return ordered[0], count
}

// SettledTaskStatus returns the status reader DeferredRerunReady uses: a
// task still stored as active or cancelled whose run already ended deferred
// reads as deferred, so callers agree with the rule before task
// reconciliation stored that status. Runs with an active node, or that no
// longer exist, keep the stored status. The runs of all listed tasks are read
// in one batch, so views can pass every task of a page at once.
func (r *IssuesRepo) SettledTaskStatus(tasks []domain.Task) func(domain.Task) string {
	var runIDs []string
	for _, task := range tasks {
		if settlesFromRun(task) {
			runIDs = append(runIDs, task.RunID)
		}
	}
	runIDs = uniqueTrimmedIDs(runIDs)
	settled := make(map[string]string, len(runIDs))
	const batch = 500
	for start := 0; start < len(runIDs); start += batch {
		ids := runIDs[start:min(start+batch, len(runIDs))]
		var rows []runRow
		if err := r.DB.Select("id", "status", "deferral").Where("id IN ?", ids).Find(&rows).Error; err != nil {
			continue
		}
		var active []string
		if err := r.DB.Table("run_nodes").Distinct("run_id").Where("run_id IN ? AND status IN ?", ids, []string{"running", "pending_input"}).Pluck("run_id", &active).Error; err != nil {
			continue
		}
		busy := make(map[string]bool, len(active))
		for _, id := range active {
			busy[id] = true
		}
		for _, row := range rows {
			if busy[row.ID] {
				continue
			}
			if status := domain.TaskStatusFromRun(row.Status, runDeferralFromJSON(row.Deferral) != nil); status != "" {
				settled[row.ID] = status
			}
		}
	}
	return func(task domain.Task) string {
		if settlesFromRun(task) {
			if status, ok := settled[strings.TrimSpace(task.RunID)]; ok {
				return status
			}
		}
		return task.Status
	}
}

func settlesFromRun(task domain.Task) bool {
	switch task.Status {
	case "queued", "dispatched", "running", "cancelled":
		return strings.TrimSpace(task.RunID) != ""
	}
	return false
}
