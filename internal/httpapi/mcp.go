package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
)

type mcpHandlers struct {
	*deps
}

func (h *mcpHandlers) mcpServers(c *gin.Context) {
	switch c.Request.Method {
	case http.MethodGet:
		var userID int64
		if current, ok := h.requestUser(c.Request, true); ok {
			userID = current.ID
		}
		allowedProjects, _ := h.visibleProjectIDSet(c.Request)
		items := visibleMCPServersForUser(h.repo.MCPServers(), userID, allowedProjects)
		c.JSON(200, domain.PublicMCPServers(h.filterMCPServersByReadAccess(c, items)))
	case http.MethodDelete:
		id := strings.TrimSpace(c.Query("id"))
		server, ok := h.repo.MCPServer(id)
		if !ok {
			c.JSON(http.StatusNotFound, map[string]string{"error": "MCP does not exist"})
			return
		}
		if !h.allowMCPServerWrite(c, server) {
			return
		}
		respond(c, h.repo.DeleteMCPServer(id))
	case http.MethodPut:
		var v domain.MCPServerDefinition
		if !decode(c, &v) {
			return
		}
		existing, found := h.repo.MCPServer(v.ID)
		if found {
			if !h.allowMCPServerWrite(c, existing) {
				return
			}
			if existing.MarketID != "" {
				c.JSON(http.StatusBadRequest, map[string]string{"error": "Market MCP cannot be modified directly, please remove it and add it again"})
				return
			}
			v.Scope, v.ProjectID, v.OwnerUserID = existing.Scope, existing.ProjectID, existing.OwnerUserID
			v.MarketID, v.IconURL = "", ""
		} else if !h.authorizeMCPDestination(c, &v) {
			return
		}
		saved, err := h.repo.SaveMCPServers(repo.MCPServerChange{Definition: v, Previous: existing})
		if err != nil {
			respondMCPWriteError(c, err)
			return
		}
		h.configureSync(h.repo.SyncConfig())
		c.JSON(http.StatusOK, domain.PublicMCPServer(saved[0]))
	}
}

// allowMCPServerWrite checks the scope of a stored definition.
func (d deps) allowMCPServerWrite(c *gin.Context, server domain.MCPServerDefinition) bool {
	if server.Scope == "personal" {
		user, ok := d.requestUser(c.Request, true)
		if ok && user.ID > 0 && user.ID == server.OwnerUserID {
			return true
		}
		c.JSON(http.StatusForbidden, gin.H{"error": "Cannot modify other users’ personal MCP"})
		return false
	}
	if project := strings.TrimSpace(server.ProjectID); project != "" {
		return d.requireProjectWriter(c, project)
	}
	return d.requirePlatformAdmin(c)
}

// mcpServerEditable is the allowMCPServerWrite predicate without writing a
// response: the owner of a personal server, a writer of the server's
// project, or a platform administrator for a platform-wide server.
func (d deps) mcpServerEditable(c *gin.Context, server domain.MCPServerDefinition) bool {
	if server.Scope == "personal" {
		user, ok := d.requestUser(c.Request, true)
		return ok && user.ID > 0 && user.ID == server.OwnerUserID
	}
	if !authRequired() || d.isPlatformAdmin(c.Request) {
		return true
	}
	user, ok := d.requestUser(c.Request, true)
	if !ok {
		return true
	}
	if project := strings.TrimSpace(server.ProjectID); project != "" {
		return d.projectWriterAllowed(c, project, user.ID)
	}
	return false
}

func (h *mcpHandlers) authorizeMCPDestination(c *gin.Context, server *domain.MCPServerDefinition) bool {
	server.Scope = strings.TrimSpace(server.Scope)
	if server.Scope != "personal" {
		return h.allowMCPServerWrite(c, *server)
	}
	user, ok := h.requestUser(c.Request, true)
	if !ok || user.ID <= 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Please log in before adding a personal MCP"})
		return false
	}
	server.OwnerUserID = user.ID
	return true
}

func (h *mcpHandlers) mcpImport(c *gin.Context) {
	var raw json.RawMessage
	if !decode(c, &raw) {
		return
	}
	imported, err := domain.ParseMCPImport(raw)
	if err != nil {
		c.JSON(400, map[string]string{"error": err.Error()})
		return
	}
	// One import is one transaction, so a repeated ID would either let the
	// later entry silently overwrite the earlier one (existing ID) or fail
	// with a misleading "changed, refresh" conflict (new ID). The stored ID
	// column compares case-insensitively, so "Demo" and "demo" collide too.
	seen := make(map[string]int, len(imported))
	for i, item := range imported {
		key := strings.ToLower(strings.TrimSpace(item.ID))
		if key == "" {
			continue
		}
		if first, dup := seen[key]; dup {
			c.JSON(400, map[string]string{"error": fmt.Sprintf("Item %d and item %d have duplicate id %q; ids must be unique within one import (case-insensitive)", i+1, first+1, strings.TrimSpace(item.ID))})
			return
		}
		seen[key] = i
	}
	changes := make([]repo.MCPServerChange, 0, len(imported))
	for i, item := range imported {
		item.Scope = strings.TrimSpace(item.Scope)
		existing, found := h.repo.MCPServer(item.ID)
		if found {
			if !h.allowMCPServerWrite(c, existing) {
				return
			}
			if (existing.Scope == "personal") != (item.Scope == "personal") {
				c.JSON(http.StatusConflict, gin.H{"error": "The scope of a personal MCP cannot be changed via import"})
				return
			}
		}
		if !h.authorizeMCPDestination(c, &item) {
			return
		}
		if err := domain.ValidateMCPServer(item); err != nil {
			c.JSON(400, map[string]string{"error": fmt.Sprintf("Invalid item %d: %v", i+1, err)})
			return
		}
		changes = append(changes, repo.MCPServerChange{Definition: item, Previous: existing})
	}
	saved, err := h.repo.SaveMCPServers(changes...)
	if err != nil {
		respondMCPWriteError(c, err)
		return
	}
	h.configureSync(h.repo.SyncConfig())
	c.JSON(200, map[string]any{"imported": len(saved), "servers": domain.PublicMCPServers(saved)})
}

func respondMCPWriteError(c *gin.Context, err error) {
	if errors.Is(err, repo.ErrMCPImportDuplicateID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if errors.Is(err, repo.ErrMCPServerChanged) {
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		return
	}
	respond(c, err)
}
