package httpapi

import (
	"net/http"
	"strings"

	"agentflow/internal/engine"

	"github.com/gin-gonic/gin"
)

// refreshRunSOP serves GET (a read-only preview of updating the run to the
// latest LOOP) and POST (the update). The POST body is optional: without
// rewindTo it keeps the historical refresh; with rewindTo it resets that node
// and its descendants before the update, which is a rework decision and so
// takes the same guards as reject and retry.
func (h *runsHandlers) refreshRunSOP(c *gin.Context, id string) {
	if c.Request.Method == http.MethodGet {
		preview, err := h.engine.RefreshSOPPreview(id)
		if err != nil {
			respond(c, err)
			return
		}
		c.JSON(http.StatusOK, preview)
		return
	}
	var req engine.RefreshSOPOptions
	if !decodeOptional(c, &req) {
		return
	}
	req.RewindTo = strings.TrimSpace(req.RewindTo)
	req.Reason = strings.TrimSpace(req.Reason)
	if req.RewindTo == "" {
		respond(c, h.engine.RefreshRunSOPWith(id, req))
		return
	}
	if rejectBlockedIssueRun(h.deps, c, id) {
		return
	}
	run, ok := h.repo.RunState(id)
	if ok {
		for nodeID, nr := range run.Nodes {
			if nr != nil && nr.Status == "waiting_approval" && !h.requireRunNodeApprover(c, id, nodeID) {
				return
			}
		}
		// A reclaimed workspace is refused by the engine; restoring it here
		// would only leave a revived checkout behind a rejected request.
		if run.WorkspaceCleanedAt.IsZero() && h.prepareRunActivationWorkspace(c, id) {
			return
		}
	}
	respond(c, h.engine.RefreshRunSOPWith(id, req))
}
