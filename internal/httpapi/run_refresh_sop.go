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
// takes the same approval guards as reject and retry. A rewind on a reclaimed
// run restores the saved workspace checkpoint inside the engine before the
// rewind is applied (a run without one gets 409 workspace_reclaimed, a busy
// workspace 409 workspace_busy with retryAfterMs and a Retry-After header, a
// failed restore 409 workspace_restore_failed,
// a reclaim during the restore 409 workspace_reclaimed_during_refresh), so
// Prefer respond-async never yields a 202 here. The engine restores without
// its state lock and independently of this request's cancellation (unless it
// borrows a workspace lease the caller holds), so a client that stops waiting
// does not abort it; a retry after the restore finished sees the updated run.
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
		respond(c, h.engine.RefreshRunSOPWithContext(h.runActorContext(c.Request), id, req))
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
	}
	respond(c, h.engine.RefreshRunSOPWithContext(h.runActorContext(c.Request), id, req))
}
