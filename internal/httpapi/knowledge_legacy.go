package httpapi

import (
	"net/http"
	"strconv"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/knowledge"

	"github.com/gin-gonic/gin"
)

// TODO(knowledge-legacy-compat): HTTP compatibility layer for the legacy platform-level knowledge base and the knowledge-submission review queue.
// These endpoints exist only for backward compatibility with older callers and existing E2E/unit tests (such as tokenOwner and TestPersonalWorkspaceAccess).
// New integrations should use the user-level connector API (/api/knowledge/connectors*, see knowledge.go).
// Retirement plan: once all external callers and upstream E2E have migrated to personal knowledge connectors and nothing depends on the existing queue,
// remove this file, the legacy route registration in server.go, the legacy guard in project_write_access.go,
// and internal/{domain,repo,knowledge}/*legacy*.go plus internal/repo/run_knowledge.go.

func (h *knowledgeHandlers) legacyService() *knowledge.LegacyService {
	if h != nil && h.legacy != nil {
		return h.legacy
	}
	if h != nil && h.deps != nil && h.deps.repo != nil {
		return knowledge.NewLegacyService(h.deps.repo, randomID)
	}
	return nil
}

func (h *knowledgeHandlers) canManageLegacy(r *http.Request) bool {
	return !authRequired() || h.isPlatformAdmin(r)
}

func (h *knowledgeHandlers) legacyActor(r *http.Request) string {
	if user, ok := h.requestUser(r, true); ok && user != nil && user.LoginName != "" {
		return user.LoginName
	}
	return "local"
}

type legacyKnowledgeSettingsView struct {
	domain.KnowledgeSettings
	Ready     bool   `json:"ready"`
	CanManage bool   `json:"canManage"`
	ProxyPath string `json:"proxyPath"`
	UsageRule string `json:"usageRule"`
}

// Route: GET/PUT /api/knowledge/settings (TODO(knowledge-legacy-compat): deprecated)
func (h *knowledgeHandlers) legacySettings(c *gin.Context) {
	svc := h.legacyService()
	current := svc.Settings()
	if c.Request.Method == http.MethodPut {
		if !h.canManageLegacy(c.Request) {
			c.JSON(http.StatusForbidden, gin.H{"error": "Only platform administrators can change the knowledge base integration settings"})
			return
		}
		var input knowledge.LegacySettingsInput
		if !decode(c, &input) {
			return
		}
		saved, err := svc.UpdateSettings(input, h.legacyActor(c.Request))
		if err != nil {
			respond(c, err)
			return
		}
		current = saved
	}
	c.JSON(http.StatusOK, legacyKnowledgeSettingsView{
		KnowledgeSettings: current.Public(),
		Ready:             current.Ready(),
		CanManage:         h.canManageLegacy(c.Request),
		ProxyPath:         knowledge.ProxyPath,
		UsageRule:         knowledge.UsageRule().Content,
	})
}

// Route: POST /api/knowledge/check (TODO(knowledge-legacy-compat): deprecated)
func (h *knowledgeHandlers) legacyCheck(c *gin.Context) {
	if !h.canManageLegacy(c.Request) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Only platform administrators can check the knowledge base connection"})
		return
	}
	var input struct {
		URL   string `json:"url"`
		Token string `json:"token"`
	}
	if !decodeOptional(c, &input) {
		return
	}
	c.JSON(http.StatusOK, h.legacyService().Check(c.Request.Context(), input.URL, input.Token))
}

// Route: GET /api/knowledge/sources (TODO(knowledge-legacy-compat): deprecated)
func (h *knowledgeHandlers) legacySources(c *gin.Context) {
	if !h.requireKnowledgeProject(c, c.Query("projectId")) {
		return
	}
	list, err := h.legacyService().Sources(c.Request.Context(), c.Query("projectId"))
	render(c, list, err)
}

// Route: POST /api/knowledge/search (TODO(knowledge-legacy-compat): deprecated)
func (h *knowledgeHandlers) legacySearch(c *gin.Context) {
	var input struct {
		Query     string   `json:"query"`
		ProjectID string   `json:"projectId"`
		Sources   []string `json:"sources"`
	}
	if !decode(c, &input) {
		return
	}
	if !h.requireKnowledgeProject(c, input.ProjectID) {
		return
	}
	out, err := h.legacyService().Search(c.Request.Context(), input.ProjectID, input.Query, input.Sources)
	render(c, out, err)
}

// Route: GET /api/knowledge/document (TODO(knowledge-legacy-compat): deprecated)
func (h *knowledgeHandlers) legacyDocument(c *gin.Context) {
	if !h.requireKnowledgeProject(c, c.Query("projectId")) {
		return
	}
	start, _ := strconv.Atoi(c.Query("start"))
	end, _ := strconv.Atoi(c.Query("end"))
	doc, err := h.legacyService().Document(c.Request.Context(), c.Query("projectId"), c.Query("source"), c.Query("path"), start, end)
	render(c, doc, err)
}

// Route: GET /api/knowledge/candidates (TODO(knowledge-legacy-compat): deprecated)
func (h *knowledgeHandlers) legacyCandidates(c *gin.Context) {
	if !h.requireKnowledgeProject(c, c.Query("projectId")) {
		return
	}
	c.JSON(http.StatusOK, h.legacyService().Candidates(c.Query("projectId")))
}

// Route: GET/POST /api/knowledge/submissions (TODO(knowledge-legacy-compat): deprecated)
func (h *knowledgeHandlers) legacySubmissions(c *gin.Context) {
	svc := h.legacyService()
	if c.Request.Method == http.MethodGet {
		if !h.requireKnowledgeProject(c, c.Query("projectId")) {
			return
		}
		c.JSON(http.StatusOK, svc.Submissions(c.Query("projectId"), c.Query("status")))
		return
	}
	var input knowledge.LegacySubmissionInput
	if !decode(c, &input) {
		return
	}
	if !h.requireKnowledgeProject(c, input.ProjectID) {
		return
	}
	item, err := svc.Submit(input, h.legacyActor(c.Request))
	render(c, item, err)
}

// Route: GET/PUT/DELETE /api/knowledge/submissions/:id (TODO(knowledge-legacy-compat): deprecated)
func (h *knowledgeHandlers) legacySubmission(c *gin.Context) {
	svc := h.legacyService()
	id := c.Param("id")
	if !h.requireKnowledgeSubmission(c, id) {
		return
	}
	switch c.Request.Method {
	case http.MethodGet:
		item, err := svc.Submission(id)
		render(c, item, err)
	case http.MethodDelete:
		respond(c, svc.Delete(id))
	case http.MethodPut:
		if _, err := svc.Submission(id); err != nil {
			respond(c, err)
			return
		}
		var input knowledge.LegacySubmissionEdit
		if !decode(c, &input) {
			return
		}
		item, err := svc.Edit(id, input)
		render(c, item, err)
	default:
		c.JSON(http.StatusMethodNotAllowed, gin.H{"error": "method not allowed"})
	}
}

// Route: POST /api/knowledge/submissions/:id/publish (TODO(knowledge-legacy-compat): deprecated)
func (h *knowledgeHandlers) legacyPublish(c *gin.Context) {
	if !h.requireKnowledgeSubmission(c, c.Param("id")) {
		return
	}
	item, err := h.legacyService().Publish(c.Request.Context(), c.Param("id"), h.legacyActor(c.Request))
	render(c, item, err)
}

// Route: POST /api/knowledge/submissions/:id/reject (TODO(knowledge-legacy-compat): deprecated)
func (h *knowledgeHandlers) legacyReject(c *gin.Context) {
	if !h.requireKnowledgeSubmission(c, c.Param("id")) {
		return
	}
	svc := h.legacyService()
	if _, err := svc.Submission(c.Param("id")); err != nil {
		respond(c, err)
		return
	}
	var input struct {
		ReviewNote string `json:"reviewNote"`
	}
	if !decodeOptional(c, &input) {
		return
	}
	item, err := svc.Reject(c.Param("id"), input.ReviewNote, h.legacyActor(c.Request))
	render(c, item, err)
}

// requireKnowledgeProject keeps the fork's private-project protection (#25) on
// the legacy project-scoped knowledge routes.
func (h *knowledgeHandlers) requireKnowledgeProject(c *gin.Context, projectID string) bool {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return true
	}
	return h.requireProjectReadable(c, projectID)
}

// requireKnowledgeSubmission applies the project read check to the project a
// stored submission belongs to; unknown ids fall through to the handler's own
// not-found response.
func (h *knowledgeHandlers) requireKnowledgeSubmission(c *gin.Context, id string) bool {
	item, err := h.legacyService().Submission(id)
	if err != nil {
		return true
	}
	return h.requireKnowledgeProject(c, item.ProjectID)
}
