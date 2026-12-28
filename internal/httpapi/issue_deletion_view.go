package httpapi

import (
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
)

type issueDeletionView struct {
	domain.Issue
	DeletionAllowed       bool                     `json:"deletionAllowed"`
	DeletionRequiresForce bool                     `json:"deletionRequiresForce,omitempty"`
	DeletionBlock         *repo.IssueDeletionBlock `json:"deletionBlock,omitempty"`
	ClosureAllowed        bool                     `json:"closureAllowed"`
	// UnmetPrerequisites is read-only: the unfinished dependencies and
	// children this issue still waits for, as decided by
	// domain.UnmetIssuePrerequisites. Omitted when nothing is unmet.
	UnmetPrerequisites []domain.IssuePrerequisite `json:"unmetPrerequisites,omitempty"`
	// Deferral is read-only and present only while the newest task of the
	// issue is deferred: the LOOP waits for other requirements and reruns
	// once repo.DeferredRerunReady accepts it.
	Deferral *issueDeferralView `json:"deferral,omitempty"`
}

// issueDeferralView describes the deferral the newest task of an issue ended
// with. Count is the number of consecutive deferred tasks; WaitFor carries the
// current state of every requirement the deferral waits for.
type issueDeferralView struct {
	TaskID  string                     `json:"taskId"`
	RunID   string                     `json:"runId"`
	At      time.Time                  `json:"at"`
	Count   int                        `json:"count"`
	WaitFor []domain.IssuePrerequisite `json:"waitFor"`
}

func (h issuesHandlers) issueDeletionViews(issues []domain.Issue) ([]issueDeletionView, error) {
	states, err := h.repo.IssueDeletionStates(issues)
	if err != nil {
		return nil, err
	}
	if issues == nil {
		return nil, nil
	}
	// Relations resolve within one project, so load each project's issues
	// once for the whole page instead of once per issue.
	projectIssues := make(map[string][]domain.Issue)
	for _, issue := range issues {
		if _, loaded := projectIssues[issue.ProjectID]; !loaded && issue.ProjectID != "" {
			projectIssues[issue.ProjectID] = h.repo.ProjectIssues(issue.ProjectID)
		}
	}
	deferrals := h.issueDeferralViews(issues, projectIssues)
	out := make([]issueDeletionView, 0, len(issues))
	for _, issue := range issues {
		state := states[issue.ID]
		out = append(out, issueDeletionView{
			Deferral:              deferrals[issue.ID],
			Issue:                 issue,
			DeletionAllowed:       state.Block == nil,
			DeletionRequiresForce: state.RequiresForce(),
			DeletionBlock:         state.Block,
			ClosureAllowed:        state.Block == nil,
			UnmetPrerequisites:    domain.UnmetIssuePrerequisites(issue, projectIssues[issue.ProjectID]),
		})
	}
	return out, nil
}

// issueDeferralViews builds the deferral of every listed issue whose newest
// task is deferred. It reads the tasks of the page and the deferrals of their
// runs once each; projectIssues resolves the requirements waited for.
func (h issuesHandlers) issueDeferralViews(issues []domain.Issue, projectIssues map[string][]domain.Issue) map[string]*issueDeferralView {
	ids := make([]string, 0, len(issues))
	for _, issue := range issues {
		ids = append(ids, issue.ID)
	}
	byIssue := map[string][]domain.Task{}
	all := h.repo.TasksForIssues(ids)
	// Read statuses as DeferredRerunReady does, so the view never disagrees
	// with the rerun rule while reconciliation has not caught up yet.
	settled := h.repo.SettledTaskStatus(all)
	for _, task := range all {
		byIssue[task.IssueID] = append(byIssue[task.IssueID], task)
	}
	views := map[string]*issueDeferralView{}
	var runIDs []string
	for id, tasks := range byIssue {
		latest, count := repo.DeferredTaskStreak(tasks, settled)
		if count == 0 {
			continue
		}
		views[id] = &issueDeferralView{TaskID: latest.ID, RunID: latest.RunID, At: latest.UpdatedAt, Count: count, WaitFor: []domain.IssuePrerequisite{}}
		runIDs = append(runIDs, latest.RunID)
	}
	if len(views) == 0 {
		return views
	}
	deferrals := h.repo.RunDeferrals(runIDs)
	indexed := map[string]map[string]domain.Issue{}
	for _, issue := range issues {
		view := views[issue.ID]
		if view == nil {
			continue
		}
		deferral, ok := deferrals[view.RunID]
		if !ok {
			continue
		}
		if !deferral.At.IsZero() {
			view.At = deferral.At
		}
		byID, ok := indexed[issue.ProjectID]
		if !ok {
			byID = make(map[string]domain.Issue, len(projectIssues[issue.ProjectID]))
			for _, other := range projectIssues[issue.ProjectID] {
				byID[other.ID] = other
			}
			indexed[issue.ProjectID] = byID
		}
		for _, id := range deferral.WaitFor {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			other, found := byID[id]
			if !found {
				view.WaitFor = append(view.WaitFor, domain.IssuePrerequisite{ID: id, Relation: domain.IssuePrerequisiteDependency})
				continue
			}
			view.WaitFor = append(view.WaitFor, domain.IssuePrerequisite{ID: other.ID, Number: other.Number, Title: other.Title, Status: other.Status, Relation: domain.IssuePrerequisiteDependency})
		}
	}
	return views
}

func (h issuesHandlers) writeIssueView(c *gin.Context, status int, issue domain.Issue) {
	h.writeIssueViewWithWarnings(c, status, issue, nil)
}

// writeIssueViewWithWarnings adds non-fatal save warnings to the issue view.
func (h issuesHandlers) writeIssueViewWithWarnings(c *gin.Context, status int, issue domain.Issue, warnings []string) {
	views, err := h.issueDeletionViews([]domain.Issue{issue})
	if err != nil {
		respond(c, err)
		return
	}
	if len(warnings) == 0 {
		c.JSON(status, views[0])
		return
	}
	c.JSON(status, struct {
		issueDeletionView
		Warnings []string `json:"warnings"`
	}{views[0], warnings})
}
