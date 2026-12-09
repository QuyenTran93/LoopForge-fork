package httpapi

import (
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
	out := make([]issueDeletionView, 0, len(issues))
	for _, issue := range issues {
		state := states[issue.ID]
		out = append(out, issueDeletionView{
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

func (h issuesHandlers) writeIssueView(c *gin.Context, status int, issue domain.Issue) {
	views, err := h.issueDeletionViews([]domain.Issue{issue})
	if err != nil {
		respond(c, err)
		return
	}
	c.JSON(status, views[0])
}
