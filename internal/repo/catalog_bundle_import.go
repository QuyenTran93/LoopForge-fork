package repo

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"agentflow/internal/domain"

	"gorm.io/gorm"
)

// BundleTargetOptions selects the import target scope for BundleTargetState.
type BundleTargetOptions struct {
	ProjectID string
	Shared    bool
	// MCPScope is project or personal; UserID is the caller (personal MCP
	// owner and personal MCP keys bound at run time).
	MCPScope string
	UserID   int64
	// MCPIDs maps the row IDs new MCP servers would get to their MCP key
	// (domain.BundleImportMCPIDs); the ones stored outside the target scope
	// or for another key are reported in MCPIDTaken.
	MCPIDs map[string]string
}

// BundleTargetState reads what an import of refs would collide with or
// resolve to in the target. Writable flags, executors and sandbox are left to
// the caller.
func (r *CatalogRepo) BundleTargetState(refs []domain.BundleItemRef, opts BundleTargetOptions) domain.BundleTargetState {
	project := strings.TrimSpace(opts.ProjectID)
	state := domain.BundleTargetState{
		ProjectID: project, Shared: opts.Shared, MCPScope: opts.MCPScope, MCPOwner: project,
		Existing:   map[domain.BundleItemRef]domain.BundleTargetAsset{},
		Reserved:   map[domain.BundleItemRef]bool{},
		Available:  map[domain.BundleItemRef]bool{},
		MCPIDTaken: map[string]bool{},
		Executors:  map[string]bool{},
	}
	if opts.MCPScope == domain.BundleMCPScopePersonal {
		state.MCPOwner = fmt.Sprintf("%d", opts.UserID)
		state.MCPOwnerUserID = opts.UserID
	}
	var servers []domain.MCPServerDefinition
	for _, ref := range refs {
		switch ref.Type {
		case domain.BundleAssetWorkflow:
			if v, ok := r.storedWorkflow(ref.ID); ok {
				state.Existing[ref] = domain.BundleTargetAsset{ID: v.ID, ProjectID: v.ProjectID, Shared: v.Shared, Definition: v}
			}
			if _, ok := r.GenericTemplateByWorkflow(ref.ID); ok {
				state.Reserved[ref] = true
			}
			if v, ok := r.Workflow(ref.ID); ok && (v.Generic || domain.CatalogVisible(v.ProjectID, v.Shared, project)) {
				state.Available[ref] = true
			}
		case domain.BundleAssetAgent:
			if v, ok := r.Agent(ref.ID); ok {
				state.Existing[ref] = domain.BundleTargetAsset{ID: v.ID, ProjectID: v.ProjectID, Shared: v.Shared, Definition: v}
				state.Available[ref] = domain.CatalogVisible(v.ProjectID, v.Shared, project)
			}
			if _, ok := r.GenericAgentByID(ref.ID); ok {
				state.Reserved[ref] = true
			}
		case domain.BundleAssetRule:
			if v, ok := r.Rule(ref.ID); ok {
				state.Existing[ref] = domain.BundleTargetAsset{ID: v.ID, ProjectID: v.ProjectID, Shared: v.Shared, Definition: v}
				state.Available[ref] = domain.CatalogVisible(v.ProjectID, v.Shared, project)
			}
			if _, ok := r.GenericRuleByID(ref.ID); ok {
				state.Reserved[ref] = true
			}
		case domain.BundleAssetSkill:
			if v, ok := r.Skill(ref.ID); ok {
				state.Existing[ref] = domain.BundleTargetAsset{ID: v.ID, ProjectID: v.ProjectID, Shared: v.Shared, Definition: v,
					FileBytes: r.SkillFileTotalBytes(v.ID)}
				state.Available[ref] = domain.CatalogVisible(v.ProjectID, v.Shared, project)
			}
			if _, ok := r.GenericSkillByID(ref.ID); ok {
				state.Reserved[ref] = true
			}
		case domain.BundleAssetMCP:
			if servers == nil {
				servers = r.MCPServers()
			}
			r.bundleTargetMCP(&state, servers, ref, opts.UserID)
		}
	}
	for id, key := range opts.MCPIDs {
		if v, ok := r.MCPServer(id); ok && (!bundleMCPInScope(v, state) || domain.MCPServerKey(v) != domain.NormalizeMCPKey(key)) {
			state.MCPIDTaken[id] = true
		}
	}
	for _, e := range BuiltInExecutors() {
		state.Executors[e.ID] = true
	}
	for _, e := range r.Executors() {
		state.Executors[e.ID] = true
	}
	return state
}

// bundleTargetMCP finds the server with the key in the target MCP scope
// (lowest ID) and whether a role in the target project resolves the key at
// run time (project, the caller's personal or a platform-wide server).
func (r *CatalogRepo) bundleTargetMCP(state *domain.BundleTargetState, servers []domain.MCPServerDefinition, ref domain.BundleItemRef, userID int64) {
	// Keys compare normalized, as a role resolves them at run time.
	key := domain.NormalizeMCPKey(ref.ID)
	var found domain.MCPServerDefinition
	for _, s := range servers {
		if key == "" || domain.MCPServerKey(s) != key {
			continue
		}
		if bundleMCPInScope(s, *state) && (found.ID == "" || s.ID < found.ID) {
			found = s
		}
		switch strings.TrimSpace(s.Scope) {
		case "project":
			if s.ProjectID == state.ProjectID {
				state.Available[ref] = true
			}
		case "personal":
			if userID > 0 && s.OwnerUserID == userID && strings.TrimSpace(s.MarketID) == "" {
				state.Available[ref] = true
			}
		default:
			state.Available[ref] = true
		}
	}
	if found.ID != "" {
		var size int64
		if refs, err := r.MCPFileRefs(found.ID); err == nil {
			for _, f := range refs {
				size += f.Size
			}
		}
		state.Existing[ref] = domain.BundleTargetAsset{ID: found.ID, ProjectID: found.ProjectID, Definition: found, FileBytes: size}
	}
}

func bundleMCPInScope(s domain.MCPServerDefinition, state domain.BundleTargetState) bool {
	switch strings.TrimSpace(s.Scope) {
	case domain.BundleMCPScopeProject:
		return state.MCPScope == domain.BundleMCPScopeProject && s.ProjectID == state.ProjectID
	case domain.BundleMCPScopePersonal:
		return state.MCPScope == domain.BundleMCPScopePersonal && s.OwnerUserID == state.MCPOwnerUserID
	}
	return false
}

// ImportBundle writes a planned import in one transaction: MCP servers, rules,
// skills (with files), agents, then LOOPs (nested before parents). Overwrites
// archive the previous content as a definition revision (kind rule, skill or
// mcp here, with the replaced files and MCP secrets masked; agents and LOOPs
// through PutAgent/putWorkflow). Any failure rolls
// back every definition, file and revision. Validation failures return a
// BundleError with code BundleErrImportInvalid naming the asset; a target
// that changed since the plan returns BundleErrConflict; storage failures are
// returned as plain errors (a server error, not a client one).
func (r *CatalogRepo) ImportBundle(w domain.BundleImportWrites) (domain.BundleImportResult, error) {
	var result domain.BundleImportResult
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		catalog := *r
		catalog.deps = &deps{DB: tx}
		result = domain.BundleImportResult{Created: []domain.BundleImportResultItem{}, Overwritten: []domain.BundleImportResultItem{}}
		// record lists a written asset; revisionID is the revision an
		// overwrite archived (empty: look up the newest one, written by
		// PutAgent/putWorkflow).
		record := func(ref domain.BundleItemRef, targetID, storedID, kind string, overwrite bool, revisionID string) error {
			item := domain.BundleImportResultItem{Type: ref.Type, ID: ref.ID, TargetID: targetID, StoredID: storedID}
			if !overwrite {
				result.Created = append(result.Created, item)
				return nil
			}
			if revisionID == "" {
				id, err := catalog.latestRevisionID(kind, bundleFirstNonEmpty(storedID, targetID))
				if err != nil {
					return err
				}
				revisionID = id
			}
			item.RevisionID = revisionID
			result.Overwritten = append(result.Overwritten, item)
			return nil
		}
		written := map[string]struct{}{}
		for _, item := range w.MCPServers {
			if err := ValidateBundleMCPWrite(item); err != nil {
				return bundleInvalidWrite(item.Ref, err)
			}
			revisionID, err := catalog.importBundleMCP(item, written)
			if err != nil {
				return bundleImportError(item.Ref, err)
			}
			if err := record(item.Ref, item.Def.Key, item.Def.ID, "mcp", item.Overwrite, revisionID); err != nil {
				return err
			}
		}
		for _, item := range w.Rules {
			if err := bundleImportFresh(item.Ref, item.Overwrite, catalog.ruleExists(item.Def.ID)); err != nil {
				return err
			}
			revisionID := ""
			if item.Overwrite {
				id, err := catalog.snapshotRevisionKeep("rule", item.Previous.ID, item.Previous.Name, 0, 0, item.Previous, maxRevisionsPerEntity)
				if err != nil {
					return err
				}
				revisionID = id
			}
			if err := catalog.PutRule(item.Def); err != nil {
				return bundleImportError(item.Ref, err)
			}
			if err := record(item.Ref, item.Def.ID, "", "rule", item.Overwrite, revisionID); err != nil {
				return err
			}
		}
		for _, item := range w.Skills {
			if err := bundleImportFresh(item.Ref, item.Overwrite, catalog.skillExists(item.Def.ID)); err != nil {
				return err
			}
			if err := ValidateBundleFiles(item.Files, domain.SkillFileMaxBytes); err != nil {
				return bundleInvalidWrite(item.Ref, err)
			}
			revisionID, err := catalog.importBundleSkill(item)
			if err != nil {
				return bundleImportError(item.Ref, err)
			}
			if err := record(item.Ref, item.Def.ID, "", "skill", item.Overwrite, revisionID); err != nil {
				return err
			}
		}
		for _, item := range w.Agents {
			if err := bundleImportFresh(item.Ref, item.Overwrite, catalog.agentExists(item.Def.ID)); err != nil {
				return err
			}
			if err := domain.ValidateVerificationGates(item.Def.Verification); err != nil {
				return bundleInvalidWrite(item.Ref, err)
			}
			if err := ValidateAgentDefinition(item.Def); err != nil {
				return bundleInvalidWrite(item.Ref, err)
			}
			if err := catalog.PutAgentWithSharing(item.Def); err != nil {
				return bundleImportError(item.Ref, err)
			}
			if err := record(item.Ref, item.Def.ID, "", "agent", item.Overwrite, ""); err != nil {
				return err
			}
		}
		for _, item := range w.Workflows {
			if err := catalog.importBundleWorkflow(item); err != nil {
				return bundleImportError(item.Ref, err)
			}
			if err := record(item.Ref, item.Def.ID, "", "workflow", item.Overwrite, ""); err != nil {
				return err
			}
		}
		// Rule LOOP bindings resolve once every LOOP of the bundle is written.
		for _, item := range w.Rules {
			if err := catalog.ValidateRuleWorkflowBindings(item.Def); err != nil {
				return bundleInvalidWrite(item.Ref, err)
			}
		}
		return nil
	})
	if err != nil {
		return domain.BundleImportResult{}, err
	}
	return result, nil
}

func (r *CatalogRepo) ruleExists(id string) bool  { _, ok := r.Rule(id); return ok }
func (r *CatalogRepo) skillExists(id string) bool { _, ok := r.Skill(id); return ok }
func (r *CatalogRepo) agentExists(id string) bool { _, ok := r.Agent(id); return ok }

// bundleImportFresh rejects a write whose target changed after the plan: a
// create whose ID now exists, or an overwrite whose asset is gone.
func bundleImportFresh(ref domain.BundleItemRef, overwrite, exists bool) error {
	if overwrite == exists {
		return nil
	}
	return &domain.BundleError{Code: domain.BundleErrConflict, Message: ref.String() + ": the target changed during the import; preview again", Items: []domain.BundleItemRef{ref}}
}

// bundleImportError maps a write failure: BundleErrors pass through, a target
// changed since the plan is a conflict, anything else is a storage failure
// kept as a plain error so the handler answers 500 without its text.
func bundleImportError(ref domain.BundleItemRef, err error) error {
	var be *domain.BundleError
	if errors.As(err, &be) {
		return err
	}
	if errors.Is(err, ErrMCPServerChanged) || errors.Is(err, ErrMCPImportDuplicateID) {
		return &domain.BundleError{Code: domain.BundleErrConflict, Message: ref.String() + ": " + err.Error(), Items: []domain.BundleItemRef{ref}}
	}
	return fmt.Errorf("import %s: %w", ref.String(), err)
}

// bundleInvalidWrite reports an asset that failed a validation check.
func bundleInvalidWrite(ref domain.BundleItemRef, err error) error {
	return &domain.BundleError{Code: domain.BundleErrImportInvalid, Message: ref.String() + ": " + err.Error(), Items: []domain.BundleItemRef{ref}}
}

// ValidateBundleFiles applies the file checks of the skill and MCP file
// writers before anything is stored.
func ValidateBundleFiles(files []domain.BundleImportFile, limit int64) error {
	for _, f := range files {
		if err := domain.ValidateRelativeFilePath(f.Path); err != nil {
			return err
		}
		if int64(len(f.Content)) > limit {
			return fmt.Errorf("file %s exceeds the %d byte limit", f.Path, limit)
		}
	}
	return nil
}

// ValidateBundleMCPWrite applies the checks of an MCP save to a planned MCP
// write: its files, no unresolved secret placeholder and the definition
// itself (transport, scope, auth). The preview and the transaction share it
// so an invalid definition is a client error, never a storage failure.
func ValidateBundleMCPWrite(item domain.BundleImportWrite[domain.MCPServerDefinition]) error {
	if err := ValidateBundleFiles(item.Files, domain.MCPFileMaxBytes); err != nil {
		return err
	}
	def := item.Def
	def.Scope = strings.TrimSpace(def.Scope)
	def.FileRefs = nil // the files are checked above and stored after the definition
	if strings.Contains(string(mustJSON(def)), "${bundle-secret:") {
		return errors.New("unresolved bundle secret placeholder")
	}
	// The mask of an API response is not a value: a normal save would
	// replace it with the stored secret, which must never follow a bundle
	// (it may point the secret at another URL).
	for field, values := range map[string]map[string]string{"headers": def.Headers, "environment": def.Environment} {
		for name, value := range values {
			if strings.Contains(value, domain.MaskedSecretValue) {
				return fmt.Errorf("%s %s holds the masked value %s; provide the real value through a bundle secret", field, name, domain.MaskedSecretValue)
			}
		}
	}
	return domain.ValidateMCPServer(def)
}

// ValidateAgentDefinition applies the role save checks (id, name, loop,
// artifact contracts, interventions, hooks) without changing v.
func ValidateAgentDefinition(v domain.AgentDefinition) error {
	v.Hooks = slices.Clone(v.Hooks)
	return normalizeAgentDefinition(&v)
}

// bundleRevisionFile is one replaced skill/MCP file kept in the revision of
// an import overwrite; Content is base64 in the JSON payload.
type bundleRevisionFile struct {
	Path    string `json:"path"`
	Mode    uint32 `json:"mode,omitempty"`
	Size    int64  `json:"size"`
	SHA256  string `json:"sha256"`
	Content []byte `json:"content"`
}

// archivedSkillFiles / archivedMCPFiles read the stored files an overwrite
// replaces, so the revision keeps their bytes.
func (r *CatalogRepo) archivedSkillFiles(id string) ([]bundleRevisionFile, error) {
	var rows []skillFileRow
	if err := r.DB.Where("skill_id = ?", id).Order("path").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]bundleRevisionFile, 0, len(rows))
	for _, row := range rows {
		out = append(out, bundleRevisionFile{Path: row.Path, Mode: row.UnixMode, Size: row.Size, SHA256: row.SHA256, Content: row.Content})
	}
	return out, nil
}

func (r *CatalogRepo) archivedMCPFiles(id string) ([]bundleRevisionFile, error) {
	var rows []mcpFileRow
	if err := r.DB.Where("mcp_id = ?", id).Order("path").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]bundleRevisionFile, 0, len(rows))
	for _, row := range rows {
		out = append(out, bundleRevisionFile{Path: row.Path, Mode: row.UnixMode, Size: row.Size, SHA256: row.SHA256, Content: row.Content})
	}
	return out, nil
}

// ValidateRuleWorkflowBindings applies the rule save rule to LOOP bindings:
// only a global rule keeps them, and each must be a LOOP the rule's project
// can run (its own, a shared LOOP or a generic template).
func (r *CatalogRepo) ValidateRuleWorkflowBindings(v domain.RuleDefinition) error {
	if !v.Global {
		if len(v.WorkflowIDs) > 0 {
			return errors.New("only a global rule can bind LOOPs")
		}
		return nil
	}
	for _, id := range v.WorkflowIDs {
		wf, ok := r.Workflow(strings.TrimSpace(id))
		if !ok {
			return fmt.Errorf("LOOP %q does not exist", id)
		}
		if !wf.Generic && wf.ProjectID != v.ProjectID && !wf.Shared {
			return fmt.Errorf("LOOP %q is not in the rule's project and is not shared", id)
		}
	}
	return nil
}

func (r *CatalogRepo) importBundleMCP(item domain.BundleImportWrite[domain.MCPServerDefinition], written map[string]struct{}) (string, error) {
	def := item.Def
	def.FileRefs = []domain.MCPFileRef{}
	change := MCPServerChange{Definition: def}
	revisionID := ""
	if item.Overwrite {
		change.Previous = item.Previous
		files, err := r.archivedMCPFiles(item.Previous.ID)
		if err != nil {
			return "", err
		}
		// Secrets are masked: a revision is readable by catalog viewers.
		snapshot := struct {
			domain.MCPServerDefinition
			ArchivedFiles []bundleRevisionFile `json:"archivedFiles"`
		}{domain.PublicMCPServer(item.Previous), files}
		if revisionID, err = r.snapshotRevisionKeep("mcp", item.Previous.ID, item.Previous.Name, 0, 0, snapshot, maxFileRevisionsPerEntity); err != nil {
			return "", err
		}
	}
	saved, err := r.saveMCPServer(r.DB, change, written)
	if err != nil {
		return "", err
	}
	written[saved.ID] = struct{}{}
	if len(item.Files) > 0 {
		return revisionID, r.PutMCPFiles(saved.ID, bundleFileInputs(item.Files))
	}
	return revisionID, r.DB.Where("mcp_id = ?", saved.ID).Delete(&mcpFileRow{}).Error
}

func (r *CatalogRepo) importBundleSkill(item domain.BundleImportWrite[domain.SkillDefinition]) (string, error) {
	revisionID := ""
	if item.Overwrite {
		files, err := r.archivedSkillFiles(item.Previous.ID)
		if err != nil {
			return "", err
		}
		snapshot := struct {
			domain.SkillDefinition
			ArchivedFiles []bundleRevisionFile `json:"archivedFiles"`
		}{item.Previous, files}
		if revisionID, err = r.snapshotRevisionKeep("skill", item.Previous.ID, item.Previous.Name, 0, 0, snapshot, maxFileRevisionsPerEntity); err != nil {
			return "", err
		}
	}
	def := item.Def
	def.FileRefs = nil
	if err := r.PutSkill(def); err != nil {
		return "", err
	}
	if len(item.Files) > 0 {
		return revisionID, r.PutSkillFiles(def.ID, bundleFileInputs(item.Files))
	}
	return revisionID, r.DeleteSkillFiles(def.ID)
}

func (r *CatalogRepo) importBundleWorkflow(item domain.BundleImportWrite[domain.WorkflowDefinition]) error {
	def := item.Def
	old, exists := r.storedWorkflow(def.ID)
	if err := bundleImportFresh(item.Ref, item.Overwrite, exists); err != nil {
		return err
	}
	if exists {
		def.Revision = old.Revision
	}
	if err := r.validateBundleWorkflow(def); err != nil {
		return bundleInvalidWrite(item.Ref, err)
	}
	if def.Status == "published" {
		def.PublishedRevision = 0
		def.Version = 1
		if exists {
			def.PublishedRevision = old.PublishedRevision
			def.Version = nextWorkflowVersion(old)
		}
		return r.putWorkflow(def, true)
	}
	if exists {
		def.Version = 0 // keep the stored release number of a draft
	}
	return r.putWorkflow(def, false)
}

// validateBundleWorkflow runs the repo-side checks of a LOOP save on an
// imported LOOP: definition and sandbox, sharing, role scopes and
// notification bindings. Routing checks need the engine and run while
// planning.
func (r *CatalogRepo) validateBundleWorkflow(def domain.WorkflowDefinition) error {
	if err := r.ValidateWorkflowWrite(def, def.Status == "published"); err != nil {
		return err
	}
	if err := r.ValidateWorkflowSharing(def); err != nil {
		return err
	}
	if err := r.ValidateWorkflowAgentScopes(def); err != nil {
		return err
	}
	return r.validateWorkflowNotifications(def)
}

func bundleFileInputs(files []domain.BundleImportFile) []SkillFileInput {
	out := make([]SkillFileInput, len(files))
	for i, f := range files {
		out[i] = SkillFileInput{Path: f.Path, Content: f.Content, Mode: f.Mode}
	}
	return out
}
