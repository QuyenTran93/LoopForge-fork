package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"agentflow/internal/domain"

	"github.com/gin-gonic/gin"
)

func (h *runnersHandlers) runnerWorkspaceRoot(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	user, authenticated := h.requestUser(c.Request, true)
	if !authenticated {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Sign in to manage execution machines"})
		return
	}
	runner, found := h.repo.Runner(strings.TrimSpace(c.Param("id")))
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "Execution machine not found"})
		return
	}
	if runner.OwnerUserID == 0 || runner.OwnerUserID != user.ID {
		c.JSON(http.StatusForbidden, gin.H{"error": "You can only manage workspace roots of execution machines bound to you"})
		return
	}
	if !runner.SupportsWorkspaceRootSettings() {
		c.JSON(http.StatusConflict, gin.H{"error": "Setting workspace roots online requires Runner " + domain.RunnerVersionWorkspaceRootSettings + " or newer", "code": "runner_workspace_root_upgrade_required"})
		return
	}
	if runner.Status != domain.RunnerStatusOnline || h.runnerControls == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "The execution machine is not connected yet; please retry later"})
		return
	}

	request := domain.RunnerWorkspaceRequest{
		Operation:            domain.RunnerWorkspaceOperationRootSettings,
		WorkspaceRootOwnerID: user.ID,
	}
	if c.Request.Method == http.MethodPut {
		settings := new(domain.RunnerWorkspaceRootSettings)
		if !decode(c, settings) {
			return
		}
		request.WorkspaceRootSettings = settings
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	response, err := h.runnerControls.requestWorkspace(ctx, runner.ID, request)
	if errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, errRunnerWorkspaceUnavailable) {
		c.JSON(http.StatusGatewayTimeout, gin.H{"error": "The execution machine timed out handling the workspace root setting"})
		return
	}
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Unable to reach the execution machine right now; please retry later"})
		return
	}
	if response.Error != "" {
		c.JSON(runnerWorkspaceErrorStatus(response.Status), gin.H{"error": response.Error})
		return
	}
	var settings domain.RunnerWorkspaceRootSettings
	if response.Status != http.StatusOK || json.Unmarshal(response.Payload, &settings) != nil || !filepath.IsAbs(settings.Path) {
		c.JSON(http.StatusBadGateway, gin.H{"error": "The execution machine returned an invalid workspace root"})
		return
	}
	c.JSON(http.StatusOK, settings)
}
