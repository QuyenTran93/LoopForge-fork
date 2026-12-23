package repo

import (
	"errors"
	"fmt"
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
	// MCPIDs are the row IDs new MCP servers would get
	// (domain.BundleImportMCPIDs); the ones used outside the target scope are
	// reported in MCPIDTaken.
	MCPIDs []string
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
				state.Existing[ref] = domain.BundleTargetAsset{ID: v.ID, ProjectID: v.ProjectID, Shared: v.Shared, Definition: v}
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
	for _, id := range opts.MCPIDs {
		if v, ok := r.MCPServer(id); ok && !bundleMCPInScope(v, state) {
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
	var found domain.MCPServerDefinition
	for _, s := range servers {
		if domain.MCPServerKey(s) != ref.ID {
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
		state.Existing[ref] = domain.BundleTargetAsset{ID: found.ID, ProjectID: found.ProjectID, Definition: found}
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
// mcp here; agents and LOOPs through PutAgent/putWorkflow). Any failure rolls
// back every definition, file and revision; validation failures return a
// BundleError with code BundleErrImportInvalid naming the asset.
func (r *CatalogRepo) ImportBundle(w domain.BundleImportWrites) (domain.BundleImportResult, error) {
	var result domain.BundleImportResult
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		catalog := *r
		catalog.deps = &deps{DB: tx}
		result = domain.BundleImportResult{Created: []domain.BundleImportResultItem{}, Overwritten: []domain.BundleImportResultItem{}}
		record := func(ref domain.BundleItemRef, targetID, storedID, kind string, overwrite bool) {
			item := domain.BundleImportResultItem{Type: ref.Type, ID: ref.ID, TargetID: targetID, StoredID: storedID}
			if !overwrite {
				result.Created = append(result.Created, item)
				return
			}
			if revs := catalog.Revisions(kind, bundleFirstNonEmpty(storedID, targetID)); len(revs) > 0 {
				item.RevisionID = revs[0].ID
			}
			result.Overwritten = append(result.Overwritten, item)
		}
		written := map[string]struct{}{}
		for _, item := range w.MCPServers {
			if err := catalog.importBundleMCP(item, written); err != nil {
				return bundleImportError(item.Ref, err)
			}
			record(item.Ref, item.Def.Key, item.Def.ID, "mcp", item.Overwrite)
		}
		for _, item := range w.Rules {
			if err := bundleImportFresh(item.Ref, item.Overwrite, catalog.ruleExists(item.Def.ID)); err != nil {
				return err
			}
			if item.Overwrite {
				if err := catalog.snapshotRevision("rule", item.Previous.ID, item.Previous.Name, 0, 0, item.Previous); err != nil {
					return err
				}
			}
			if err := catalog.PutRule(item.Def); err != nil {
				return bundleImportError(item.Ref, err)
			}
			record(item.Ref, item.Def.ID, "", "rule", item.Overwrite)
		}
		for _, item := range w.Skills {
			if err := bundleImportFresh(item.Ref, item.Overwrite, catalog.skillExists(item.Def.ID)); err != nil {
				return err
			}
			if err := catalog.importBundleSkill(item); err != nil {
				return bundleImportError(item.Ref, err)
			}
			record(item.Ref, item.Def.ID, "", "skill", item.Overwrite)
		}
		for _, item := range w.Agents {
			if err := bundleImportFresh(item.Ref, item.Overwrite, catalog.agentExists(item.Def.ID)); err != nil {
				return err
			}
			if err := domain.ValidateVerificationGates(item.Def.Verification); err != nil {
				return bundleImportError(item.Ref, err)
			}
			if err := catalog.PutAgentWithSharing(item.Def); err != nil {
				return bundleImportError(item.Ref, err)
			}
			record(item.Ref, item.Def.ID, "", "agent", item.Overwrite)
		}
		for _, item := range w.Workflows {
			if err := catalog.importBundleWorkflow(item); err != nil {
				return bundleImportError(item.Ref, err)
			}
			record(item.Ref, item.Def.ID, "", "workflow", item.Overwrite)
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

func bundleImportError(ref domain.BundleItemRef, err error) error {
	if _, ok := err.(*domain.BundleError); ok {
		return err
	}
	if errors.Is(err, ErrMCPServerChanged) || errors.Is(err, ErrMCPImportDuplicateID) {
		return &domain.BundleError{Code: domain.BundleErrConflict, Message: ref.String() + ": " + err.Error(), Items: []domain.BundleItemRef{ref}}
	}
	return &domain.BundleError{Code: domain.BundleErrImportInvalid, Message: ref.String() + ": " + err.Error(), Items: []domain.BundleItemRef{ref}}
}

func (r *CatalogRepo) importBundleMCP(item domain.BundleImportWrite[domain.MCPServerDefinition], written map[string]struct{}) error {
	def := item.Def
	if strings.Contains(string(mustJSON(def)), "${bundle-secret:") {
		return fmt.Errorf("unresolved bundle secret placeholder")
	}
	def.FileRefs = []domain.MCPFileRef{}
	change := MCPServerChange{Definition: def}
	if item.Overwrite {
		change.Previous = item.Previous
		if err := r.snapshotRevision("mcp", item.Previous.ID, item.Previous.Name, 0, 0, item.Previous); err != nil {
			return err
		}
	}
	saved, err := r.saveMCPServer(r.DB, change, written)
	if err != nil {
		return err
	}
	written[saved.ID] = struct{}{}
	if len(item.Files) > 0 {
		return r.PutMCPFiles(saved.ID, bundleFileInputs(item.Files))
	}
	return r.DB.Where("mcp_id = ?", saved.ID).Delete(&mcpFileRow{}).Error
}

func (r *CatalogRepo) importBundleSkill(item domain.BundleImportWrite[domain.SkillDefinition]) error {
	if item.Overwrite {
		if err := r.snapshotRevision("skill", item.Previous.ID, item.Previous.Name, 0, 0, item.Previous); err != nil {
			return err
		}
	}
	def := item.Def
	def.FileRefs = nil
	if err := r.PutSkill(def); err != nil {
		return err
	}
	if len(item.Files) > 0 {
		return r.PutSkillFiles(def.ID, bundleFileInputs(item.Files))
	}
	return r.DeleteSkillFiles(def.ID)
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
	if def.Shared {
		if err := r.ValidateWorkflowSharing(def); err != nil {
			return err
		}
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

func bundleFileInputs(files []domain.BundleImportFile) []SkillFileInput {
	out := make([]SkillFileInput, len(files))
	for i, f := range files {
		out[i] = SkillFileInput{Path: f.Path, Content: f.Content, Mode: f.Mode}
	}
	return out
}
