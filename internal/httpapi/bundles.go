package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/locale"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
)

// bundleHandlers owns catalog bundle export and import (bundles_import.go).
// catalog is the catalog handler wired in server.go, whose save checks
// (archive, unshare and reference guards) the import applies.
type bundleHandlers struct {
	*deps
	catalog *catalogHandlers
}

// bundleExportMaxItems bounds one export request. Keep in sync with
// BUNDLE_EXPORT_MAX_ITEMS in web/app/bundles.js and maxItems in openapi.yaml.
const bundleExportMaxItems = 200

type bundleExportRequest struct {
	Items               []domain.BundleItemRef `json:"items"`
	IncludeDependencies *bool                  `json:"includeDependencies"`
	ProjectID           string                 `json:"projectId"`
	// IncludeSandbox pulls each exported LOOP's fixed sandbox into the
	// bundle when the LOOP's project and the caller see it (default false).
	IncludeSandbox bool `json:"includeSandbox"`
}

// export answers POST /api/bundles/export. It is read-only: callers need read
// access to every asset in the bundle, not write access.
func (h *bundleHandlers) export(c *gin.Context) {
	var req bundleExportRequest
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, defaultJSONBodyLimit)
	if err := json.NewDecoder(c.Request.Body).Decode(&req); err != nil {
		bundleError(c, http.StatusBadRequest, &domain.BundleError{Code: domain.BundleErrInvalidRequest, Message: "invalid request body: " + err.Error()})
		return
	}
	items, msg := normalizeBundleItems(req.Items)
	if msg != "" {
		bundleError(c, http.StatusBadRequest, &domain.BundleError{Code: domain.BundleErrInvalidRequest, Message: msg})
		return
	}
	includeDeps := req.IncludeDependencies == nil || *req.IncludeDependencies
	projectID := strings.TrimSpace(req.ProjectID)
	if projectID != "" && !h.projectReadable(c, projectID) {
		bundleError(c, http.StatusNotFound, &domain.BundleError{Code: domain.BundleErrItemNotFound, Message: projectNotFoundMessage})
		return
	}
	mcpVisible := h.bundleMCPVisible(c)
	src, err := h.repo.BundleClosure(items, repo.BundleClosureOptions{IncludeDependencies: includeDeps, ProjectID: projectID, UserID: h.bundleCallerID(c), MCPVisible: mcpVisible,
		IncludeSandbox: req.IncludeSandbox, SandboxVisible: func(v domain.SandboxProfile) bool { return h.catalogItemReadable(c, v.ProjectID, v.Shared, false) }})
	if err != nil {
		h.respondBundleError(c, err)
		return
	}
	if denied := h.unreadableBundleAssets(c, src, mcpVisible); len(denied) > 0 {
		bundleError(c, http.StatusForbidden, &domain.BundleError{
			Code:    domain.BundleErrForbidden,
			Message: "no read access to: " + bundleItemList(denied),
			Items:   denied,
		})
		return
	}
	// MCP program files are only served to callers who can edit the server
	// (see editableMCP); a read-only caller must not get them via a bundle.
	// A failed file lookup fails closed: the export stops instead of
	// treating the server as having no program files.
	denied, err := h.mcpProgramFilesDenied(c, src)
	if err != nil {
		h.respondBundleError(c, err)
		return
	}
	if len(denied) > 0 {
		bundleError(c, http.StatusForbidden, mcpFilesForbidden(denied, src.Roots))
		return
	}
	// Refuse oversized exports before reading any file content or
	// sanitizing and secret-scanning the sandboxes. The size comes from the
	// stored file rows, not the client-writable fileRefs, plus the
	// Dockerfiles and build-context files of the sandboxes.
	var sandboxBytes int64
	for _, v := range src.Sandboxes {
		if l := domain.BundleSandboxSourceLimit(v); l != nil {
			bundleSandboxTooLarge(c, l)
			return
		}
		sandboxBytes += domain.BundleSandboxSourceBytes(v)
	}
	if sandboxBytes > domain.BundleMaxBytes {
		bundleError(c, http.StatusRequestEntityTooLarge, bundleTooLarge())
		return
	}
	fileBytes, err := h.repo.BundleFileBytes(src)
	if err != nil {
		h.respondBundleError(c, err)
		return
	}
	if fileBytes+sandboxBytes > domain.BundleMaxBytes {
		bundleError(c, http.StatusRequestEntityTooLarge, bundleTooLarge())
		return
	}
	if err := h.repo.LoadBundleFiles(&src, domain.BundleMaxBytes); err != nil {
		h.respondBundleError(c, err)
		return
	}
	bundle, err := domain.BuildBundle(src, domain.BuildBundleOptions{ExportedAt: time.Now()})
	if err != nil {
		h.respondBundleError(c, err)
		return
	}
	// The sanitized environment (placeholders) is checked here; the
	// Dockerfile bounds were checked before building.
	for _, v := range bundle.Assets.Sandboxes {
		if l := domain.BundleSandboxSizeLimit(v); l != nil {
			bundleSandboxTooLarge(c, l)
			return
		}
	}
	// Every bundle check of an import applies here too, so an export is
	// always importable.
	if msg, tooLarge := domain.BundleImportCheck(bundle); msg != "" {
		if tooLarge {
			// Not bundle_too_large: that code means the 64 MiB size, and
			// this is a field or count bound the message names.
			bundleError(c, http.StatusRequestEntityTooLarge, &domain.BundleError{Code: domain.BundleErrLimitExceeded,
				Message: msg + "; an import does not accept this, so export the assets in several bundles or shorten the value it names"})
		} else {
			bundleError(c, http.StatusUnprocessableEntity, &domain.BundleError{Code: domain.BundleErrNotImportable,
				Message: msg + "; an import would reject this bundle, so fix the asset first"})
		}
		return
	}
	raw, err := json.Marshal(bundle)
	if err != nil {
		h.respondBundleError(c, err)
		return
	}
	if len(raw) > domain.BundleMaxBytes {
		bundleError(c, http.StatusRequestEntityTooLarge, bundleTooLarge())
		return
	}
	// An import scans the encoded bundle before decoding it (object keys,
	// list items); the same scan of the export keeps it importable.
	if shape, err := domain.ScanBundleShapeContext(c.Request.Context(), raw); err != nil {
		h.respondBundleError(c, err)
		return
	} else if msg := shape.LimitError(); msg != "" {
		bundleError(c, http.StatusRequestEntityTooLarge, &domain.BundleError{Code: domain.BundleErrLimitExceeded,
			Message: msg + "; an import does not accept this, so export the assets in several bundles"})
		return
	}
	if c.Query("download") == "1" {
		c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": bundleFileName(bundle)}))
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
}

func normalizeBundleItems(in []domain.BundleItemRef) ([]domain.BundleItemRef, string) {
	if len(in) == 0 {
		return nil, "items is required"
	}
	if len(in) > bundleExportMaxItems {
		return nil, "too many items"
	}
	seen := map[domain.BundleItemRef]bool{}
	out := make([]domain.BundleItemRef, 0, len(in))
	for _, item := range in {
		ref := domain.BundleItemRef{Type: strings.TrimSpace(item.Type), ID: strings.TrimSpace(item.ID)}
		if !domain.ValidBundleAssetType(ref.Type) {
			return nil, "unsupported item type " + strings.TrimSpace(item.Type) + " (use agent, workflow, rule, skill, mcp or sandbox)"
		}
		if ref.ID == "" {
			return nil, "item id is required"
		}
		if !seen[ref] {
			seen[ref] = true
			out = append(out, ref)
		}
	}
	return out, ""
}

// bundleCallerID is the signed-in caller's user ID, or 0.
func (h *bundleHandlers) bundleCallerID(c *gin.Context) int64 {
	if user, ok := h.requestUser(c.Request, true); ok {
		return user.ID
	}
	return 0
}

// bundleMCPVisible applies the MCP list visibility: personal servers only to
// their owner, project servers to readers of the project.
func (h *bundleHandlers) bundleMCPVisible(c *gin.Context) func(domain.MCPServerDefinition) bool {
	var userID int64
	if user, ok := h.requestUser(c.Request, true); ok {
		userID = user.ID
	}
	allowed, restricted := h.readableProjectIDSet(c)
	return func(s domain.MCPServerDefinition) bool {
		if strings.TrimSpace(s.Scope) == "personal" {
			return userID > 0 && s.OwnerUserID == userID
		}
		project := strings.TrimSpace(s.ProjectID)
		return !restricted || project == "" || allowed[project]
	}
}

// unreadableBundleAssets lists the assets of the closure the caller may not
// read. Generic templates, shared and platform-wide assets are readable.
func (h *bundleHandlers) unreadableBundleAssets(c *gin.Context, src domain.BundleSources, mcpVisible func(domain.MCPServerDefinition) bool) []domain.BundleItemRef {
	var out []domain.BundleItemRef
	for _, v := range src.Workflows {
		if !h.catalogItemReadable(c, v.ProjectID, v.Shared, v.Generic) {
			out = append(out, domain.BundleItemRef{Type: domain.BundleAssetWorkflow, ID: v.ID})
		}
	}
	for _, v := range src.Agents {
		if !h.catalogItemReadable(c, v.ProjectID, v.Shared, false) {
			out = append(out, domain.BundleItemRef{Type: domain.BundleAssetAgent, ID: v.ID})
		}
	}
	for _, v := range src.Rules {
		if !h.catalogItemReadable(c, v.ProjectID, v.Shared, false) {
			out = append(out, domain.BundleItemRef{Type: domain.BundleAssetRule, ID: v.ID})
		}
	}
	for _, v := range src.Skills {
		if !h.catalogItemReadable(c, v.ProjectID, v.Shared, false) {
			out = append(out, domain.BundleItemRef{Type: domain.BundleAssetSkill, ID: v.ID})
		}
	}
	for _, v := range src.Sandboxes {
		if !h.catalogItemReadable(c, v.ProjectID, v.Shared, false) {
			out = append(out, domain.BundleItemRef{Type: domain.BundleAssetSandbox, ID: v.ID})
		}
	}
	for _, v := range src.MCPServers {
		if !mcpVisible(v) {
			out = append(out, domain.BundleItemRef{Type: domain.BundleAssetMCP, ID: domain.BundleMCPID(v)})
		}
	}
	return out
}

// mcpProgramFilesDenied lists the MCP servers of the closure that carry
// uploaded program files the caller may not edit. It counts the file rows
// without reading their content and returns the first lookup error.
func (h *bundleHandlers) mcpProgramFilesDenied(c *gin.Context, src domain.BundleSources) ([]domain.BundleItemRef, error) {
	var out []domain.BundleItemRef
	for _, server := range src.MCPServers {
		if h.mcpServerEditable(c, server) {
			continue
		}
		count, err := h.repo.MCPFileCount(server.ID)
		if err != nil {
			return nil, fmt.Errorf("check program files of MCP server %s: %w", domain.BundleMCPID(server), err)
		}
		if count == 0 {
			continue
		}
		out = append(out, domain.BundleItemRef{Type: domain.BundleAssetMCP, ID: domain.BundleMCPID(server)})
	}
	return out, nil
}

// mcpFilesForbidden builds the 403 for MCP program files the caller cannot
// edit. Exporting without dependencies only helps when every denied MCP is a
// dependency; a selected MCP carries its files either way, so then the only
// way out is a member who can edit it.
func mcpFilesForbidden(denied, roots []domain.BundleItemRef) *domain.BundleError {
	var selected []domain.BundleItemRef
	for _, ref := range denied {
		if slices.Contains(roots, ref) {
			selected = append(selected, ref)
		}
	}
	advice := "; export without dependencies or ask a project writer"
	if len(selected) > 0 {
		advice = "; only a member who can edit the MCP server can export its program files, ask a project writer"
	}
	return &domain.BundleError{
		Code:          domain.BundleErrMCPFilesForbidden,
		Message:       "MCP program files need edit access to the MCP server: " + bundleItemList(denied) + advice,
		Items:         denied,
		SelectedItems: selected,
	}
}

func (h *bundleHandlers) respondBundleError(c *gin.Context, err error) {
	var be *domain.BundleError
	if !errors.As(err, &be) {
		// Anything that is not a bundle error is a storage or encoding
		// failure on our side, never a reason to hand out a partial bundle.
		// The raw error can name tables or paths, so it stays in the log.
		log.Printf("bundle export failed: %v", err)
		lang := locale.Request(c.Request)
		bundleError(c, http.StatusInternalServerError, &domain.BundleError{
			Code:    domain.BundleErrExportFailed,
			Message: lang.Text("服务器错误，无法导出资产包。请稍后重试或联系管理员。", "Could not export the bundle because of a server error. Try again later or contact an administrator."),
		})
		return
	}
	status := http.StatusBadRequest
	switch be.Code {
	case domain.BundleErrItemNotFound:
		status = http.StatusNotFound
	case domain.BundleErrForbidden, domain.BundleErrMCPFilesForbidden:
		status = http.StatusForbidden
	case domain.BundleErrSecretDetected, domain.BundleErrImportInvalid:
		status = http.StatusUnprocessableEntity
	case domain.BundleErrTooLarge, domain.BundleErrLimitExceeded, domain.BundleErrSandboxTooLarge:
		status = http.StatusRequestEntityTooLarge
	case domain.BundleErrConflict:
		status = http.StatusConflict
	}
	bundleError(c, status, be)
}

func bundleTooLarge() *domain.BundleError {
	return &domain.BundleError{Code: domain.BundleErrTooLarge, Message: "bundle exceeds the 64 MiB limit"}
}

// bundleError writes be. A message that repeats a value from the request
// (a decode error quoting a field, a rejected kind) is shortened to the
// length of a plan reason, so a large bundle is never echoed back whole.
func bundleError(c *gin.Context, status int, be *domain.BundleError) {
	if len(be.Message) > domain.BundleImportMaxMessageBytes {
		short := *be
		short.Message = domain.BundleImportReason(be.Message)
		be = &short
	}
	c.JSON(status, be)
}

func bundleItemList(refs []domain.BundleItemRef) string {
	parts := make([]string, len(refs))
	for i, ref := range refs {
		parts[i] = ref.String()
	}
	return strings.Join(parts, ", ")
}

var bundleFileNameUnsafe = regexp.MustCompile(`[^\p{L}\p{N}._-]+`)

// BundleFileName is <name>.loopforge-bundle.json for the first root asset.
func bundleFileName(b domain.Bundle) string {
	name := ""
	for _, a := range b.Manifest.Assets {
		if a.Root {
			name = strings.TrimSpace(a.Name)
			if name == "" {
				name = a.ID
			}
			break
		}
	}
	name = strings.Trim(bundleFileNameUnsafe.ReplaceAllString(name, "-"), "-.")
	if name == "" {
		name = "loopforge"
	}
	return name + domain.BundleFileSuffix
}

// bundleSandboxTooLarge answers an export whose sandbox is over its size
// bounds with its own code, so the client can name the sandbox, file and
// limit in the page language.
func bundleSandboxTooLarge(c *gin.Context, l *domain.BundleSandboxLimit) {
	bundleError(c, http.StatusRequestEntityTooLarge, &domain.BundleError{Code: domain.BundleErrSandboxTooLarge,
		Message: domain.BundleSandboxLimitMessage(*l) + "; reduce it, then export again", SandboxLimit: l})
}
