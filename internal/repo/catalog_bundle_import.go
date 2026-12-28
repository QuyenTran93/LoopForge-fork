package repo

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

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
	// MCPIDAlternates lists, per row ID of MCPIDs, the alternate IDs to try
	// in order when that ID is taken; the first one no MCP server uses is
	// reported in MCPIDAlternates of the state.
	MCPIDAlternates map[string][]string
}

// BundleTargetState reads what an import of refs would collide with or
// resolve to in the target. Writable flags, executors and sandbox are left to
// the caller. A failed read is returned as an error: the planner would
// otherwise take an unread asset for one that does not exist.
func (r *CatalogRepo) BundleTargetState(refs []domain.BundleItemRef, opts BundleTargetOptions) (domain.BundleTargetState, error) {
	project := strings.TrimSpace(opts.ProjectID)
	state := domain.BundleTargetState{
		ProjectID: project, Shared: opts.Shared, MCPScope: opts.MCPScope, MCPOwner: project,
		Existing:    map[domain.BundleItemRef]domain.BundleTargetAsset{},
		Reserved:    map[domain.BundleItemRef]bool{},
		TemplateIDs: map[domain.BundleItemRef]string{},
		Available:   map[domain.BundleItemRef]bool{},
		MCPIDTaken:  map[string]bool{},
		Executors:   map[string]bool{},

		MCPIDAlternates: map[string]string{},
	}
	if opts.MCPScope == domain.BundleMCPScopePersonal {
		state.MCPOwner = fmt.Sprintf("%d", opts.UserID)
		state.MCPOwnerUserID = opts.UserID
	}
	var servers []domain.MCPServerDefinition
	serversRead := false
	templates, err := r.bundleTemplateIDs(refs)
	if err != nil {
		return domain.BundleTargetState{}, err
	}
	for _, ref := range refs {
		switch ref.Type {
		case domain.BundleAssetWorkflow:
			v, ok, err := payloadOneErr[domain.WorkflowDefinition](r.DB, "workflows", ref.ID)
			if err != nil {
				return domain.BundleTargetState{}, err
			}
			if ok {
				v = normalizeWorkflowDefinition(v)
				state.Existing[ref] = domain.BundleTargetAsset{ID: v.ID, ProjectID: v.ProjectID, Shared: v.Shared, Definition: v}
			}
			generic, err := r.bundleGenericTemplateExists(ref.ID)
			if err != nil {
				return domain.BundleTargetState{}, err
			}
			if generic {
				// Workflow() resolves the template first; it is visible everywhere.
				state.Reserved[ref], state.Available[ref] = true, true
			} else if ok && domain.CatalogVisible(v.ProjectID, v.Shared, project) {
				state.Available[ref] = true
			}
		case domain.BundleAssetAgent:
			v, ok, err := payloadOneErr[domain.AgentDefinition](r.DB, "agents", ref.ID)
			if err != nil {
				return domain.BundleTargetState{}, err
			}
			if ok {
				state.Existing[ref] = domain.BundleTargetAsset{ID: v.ID, ProjectID: v.ProjectID, Shared: v.Shared, Definition: v}
				state.Available[ref] = domain.CatalogVisible(v.ProjectID, v.Shared, project)
			}
			if id := templates[ref]; id != "" {
				state.Reserved[ref], state.TemplateIDs[ref] = true, id
			}
		case domain.BundleAssetRule:
			v, ok, err := payloadOneErr[domain.RuleDefinition](r.DB, "rules", ref.ID)
			if err != nil {
				return domain.BundleTargetState{}, err
			}
			if ok {
				state.Existing[ref] = domain.BundleTargetAsset{ID: v.ID, ProjectID: v.ProjectID, Shared: v.Shared, Definition: v}
				state.Available[ref] = domain.CatalogVisible(v.ProjectID, v.Shared, project)
			}
			if id := templates[ref]; id != "" {
				state.Reserved[ref], state.TemplateIDs[ref] = true, id
			}
		case domain.BundleAssetSkill:
			v, ok, err := payloadOneErr[domain.SkillDefinition](r.DB, "skills", ref.ID)
			if err != nil {
				return domain.BundleTargetState{}, err
			}
			if ok {
				var size int64
				if err := r.DB.Table("skill_files").Where("skill_id = ?", v.ID).
					Select("COALESCE(SUM(size),0)").Scan(&size).Error; err != nil {
					return domain.BundleTargetState{}, fmt.Errorf("skill_files read: %w", err)
				}
				state.Existing[ref] = domain.BundleTargetAsset{ID: v.ID, ProjectID: v.ProjectID, Shared: v.Shared, Definition: v, FileBytes: size}
				state.Available[ref] = domain.CatalogVisible(v.ProjectID, v.Shared, project)
			}
			if id := templates[ref]; id != "" {
				state.Reserved[ref], state.TemplateIDs[ref] = true, id
			}
		case domain.BundleAssetSandbox:
			if err := r.bundleTargetSandbox(&state, ref); err != nil {
				return domain.BundleTargetState{}, err
			}
		case domain.BundleAssetMCP:
			if !serversRead {
				if servers, err = payloadListErr[domain.MCPServerDefinition](r.DB, "mcp_servers"); err != nil {
					return domain.BundleTargetState{}, err
				}
				for i := range servers {
					servers[i].Scope = strings.TrimSpace(servers[i].Scope)
				}
				serversRead = true
			}
			if err := r.bundleTargetMCP(&state, servers, ref, opts.UserID); err != nil {
				return domain.BundleTargetState{}, err
			}
		}
	}
	for id, key := range opts.MCPIDs {
		v, ok, err := payloadOneErr[domain.MCPServerDefinition](r.DB, "mcp_servers", id)
		if err != nil {
			return domain.BundleTargetState{}, err
		}
		v.Scope = strings.TrimSpace(v.Scope)
		if ok && (!bundleMCPInScope(v, state) || domain.MCPServerKey(v) != domain.NormalizeMCPKey(key)) {
			state.MCPIDTaken[id] = true
		}
	}
	// Pick alternates after every planned ID is known, so an alternate never
	// takes another planned ID or one already picked.
	picked := map[string]bool{}
	for id := range state.MCPIDTaken {
		for _, alt := range opts.MCPIDAlternates[id] {
			if _, planned := opts.MCPIDs[alt]; planned || picked[alt] {
				continue
			}
			_, used, err := payloadOneErr[domain.MCPServerDefinition](r.DB, "mcp_servers", alt)
			if err != nil {
				return domain.BundleTargetState{}, err
			}
			if !used {
				state.MCPIDAlternates[id] = alt
				picked[alt] = true
				break
			}
		}
	}
	for _, e := range BuiltInExecutors() {
		state.Executors[e.ID] = true
	}
	executors, err := payloadListErr[domain.ExecutorDefinition](r.DB, "executors")
	if err != nil {
		return domain.BundleTargetState{}, err
	}
	for _, e := range executors {
		state.Executors[e.ID] = true
	}
	return state, nil
}

// bundleGenericTemplateExists reports whether a generic template has the
// LOOP ID. As GenericTemplateByWorkflow, an undecodable template does not
// count; a failed read is an error.
func (r *CatalogRepo) bundleGenericTemplateExists(id string) (bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return false, nil
	}
	var row genericTemplateRow
	err := r.DB.Where("id = ?", id).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("generic template read: %w", err)
	}
	if len(row.Payload) == 0 {
		return false, nil
	}
	_, err = decodeGenericTemplate(row.Payload)
	return err == nil, nil
}

// bundleTargetSandbox records the stored sandbox with the ID (the raw row, so
// an overwrite can compare it with the locked row) and whether the target
// project sees it. The platform default ID is reserved: it can be skipped to
// (every project sees it) but never created or overwritten.
func (r *CatalogRepo) bundleTargetSandbox(state *domain.BundleTargetState, ref domain.BundleItemRef) error {
	reserved, err := r.IsReservedSandboxID(ref.ID)
	if err != nil {
		return fmt.Errorf("sandbox read: %w", err)
	}
	if reserved {
		state.Reserved[ref], state.Available[ref] = true, true
		state.TemplateIDs[ref] = DefaultSandboxProfileID
		return nil
	}
	v, ok, err := payloadOneErr[domain.SandboxProfile](r.DB, "sandboxes", ref.ID)
	if err != nil {
		return err
	}
	if ok {
		state.Existing[ref] = domain.BundleTargetAsset{ID: v.ID, ProjectID: v.ProjectID, Shared: v.Shared, Definition: v}
		state.Available[ref] = domain.CatalogVisible(v.ProjectID, v.Shared, state.ProjectID)
	}
	return nil
}

// bundleTargetMCP finds the server with the key in the target MCP scope
// (lowest ID) and whether a role in the target project resolves the key at
// run time (project, the caller's personal or a platform-wide server).
func (r *CatalogRepo) bundleTargetMCP(state *domain.BundleTargetState, servers []domain.MCPServerDefinition, ref domain.BundleItemRef, userID int64) error {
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
		refs, err := r.MCPFileRefs(found.ID)
		if err != nil {
			return fmt.Errorf("mcp_files read: %w", err)
		}
		var size int64
		for _, f := range refs {
			size += f.Size
		}
		state.Existing[ref] = domain.BundleTargetAsset{ID: found.ID, ProjectID: found.ProjectID, Definition: found, FileBytes: size}
	}
	return nil
}

// bundleTemplateIDs reads the generic templates once and maps the template
// roles, rules and skills among refs to the template's own ID, which run-time
// template lookups (GenericRuleByID and friends) match exactly.
func (r *CatalogRepo) bundleTemplateIDs(refs []domain.BundleItemRef) (map[domain.BundleItemRef]string, error) {
	out := map[domain.BundleItemRef]string{}
	need := false
	for _, ref := range refs {
		switch ref.Type {
		case domain.BundleAssetAgent, domain.BundleAssetRule, domain.BundleAssetSkill:
			need = true
		}
	}
	if !need {
		return out, nil
	}
	// IDs compare case-insensitively, like the ID columns.
	ids := map[domain.BundleItemRef]string{}
	exact := map[domain.BundleItemRef]bool{}
	add := func(assetType, id string) {
		if id = strings.TrimSpace(id); id == "" {
			return
		}
		exact[domain.BundleItemRef{Type: assetType, ID: id}] = true
		key := domain.BundleItemRef{Type: assetType, ID: strings.ToLower(id)}
		if _, seen := ids[key]; !seen {
			ids[key] = id // the first template wins, as in GenericRuleByID
		}
	}
	var rows []genericTemplateRow
	if err := r.DB.Order("id ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("generic templates read: %w", err)
	}
	for _, row := range rows {
		template, err := decodeGenericTemplate(row.Payload)
		if err != nil {
			continue // skipped, as GenericTemplates does
		}
		for _, v := range template.Agents {
			add(domain.BundleAssetAgent, v.ID)
		}
		for _, v := range template.Rules {
			add(domain.BundleAssetRule, v.ID)
		}
		for _, v := range template.Skills {
			add(domain.BundleAssetSkill, v.ID)
		}
	}
	for _, ref := range refs {
		if exact[ref] {
			out[ref] = ref.ID
		} else if id, ok := ids[domain.BundleItemRef{Type: ref.Type, ID: strings.ToLower(ref.ID)}]; ok {
			out[ref] = id
		}
	}
	return out, nil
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
	if err := bundleImportProjectError(w); err != nil {
		return result, err
	}
	// The transaction locks every target row it writes, so two imports (or
	// an import and a save) can deadlock on MySQL; the victim was rolled
	// back whole and is rerun (RetryDeadlock retries only error 1213).
	err := retryDeadlockOutsideTx(r.DB, func() error {
		return r.importBundleTx(w, &result)
	})
	if err != nil {
		return domain.BundleImportResult{}, err
	}
	return result, nil
}

// importBundleTx is one attempt of ImportBundle; result is reset by it.
func (r *CatalogRepo) importBundleTx(w domain.BundleImportWrites, resultOut *domain.BundleImportResult) error {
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
		// Sandboxes before LOOPs: an imported LOOP's save checks see the
		// sandbox it points at inside this transaction.
		for _, item := range w.Sandboxes {
			if err := catalog.importBundleSandbox(item); err != nil {
				return err
			}
			// Sandboxes keep no revisions: an overwrite has no revisionId.
			written := domain.BundleImportResultItem{Type: item.Ref.Type, ID: item.Ref.ID, TargetID: item.Def.ID}
			if item.Overwrite {
				result.Overwritten = append(result.Overwritten, written)
			} else {
				result.Created = append(result.Created, written)
			}
		}
		for _, item := range w.Rules {
			if strings.TrimSpace(item.Def.Name) == "" {
				return bundleInvalidWrite(item.Ref, errBundleNameRequired)
			}
			previous, err := lockBundleTarget(&catalog, item.Ref, "rules", item.Def.ID, item.Overwrite, item.Previous)
			if err != nil {
				return err
			}
			revisionID := ""
			var writeErr error
			if item.Overwrite {
				id, err := catalog.snapshotRevisionKeep("rule", previous.ID, previous.Name, 0, 0, previous, maxRevisionsPerEntity)
				if err != nil {
					return err
				}
				revisionID = id
				writeErr = catalog.PutRule(item.Def)
			} else {
				writeErr = catalog.insertRule(item.Def)
			}
			if writeErr != nil {
				return bundleImportError(item.Ref, writeErr)
			}
			if err := record(item.Ref, item.Def.ID, "", "rule", item.Overwrite, revisionID); err != nil {
				return err
			}
		}
		for _, item := range w.Skills {
			if strings.TrimSpace(item.Def.Name) == "" {
				return bundleInvalidWrite(item.Ref, errBundleNameRequired)
			}
			previous, err := lockBundleTarget(&catalog, item.Ref, "skills", item.Def.ID, item.Overwrite, item.Previous)
			if err != nil {
				return err
			}
			item.Previous = previous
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
			if _, err := lockBundleTarget(&catalog, item.Ref, "agents", item.Def.ID, item.Overwrite, item.Previous); err != nil {
				return err
			}
			if err := domain.ValidateVerificationGates(item.Def.Verification); err != nil {
				return bundleInvalidWrite(item.Ref, err)
			}
			if err := ValidateAgentDefinition(item.Def); err != nil {
				return bundleInvalidWrite(item.Ref, err)
			}
			if err := catalog.importBundleAgent(item); err != nil {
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
		return catalog.validateBundleRuleBindings(w.Rules)
	})
	if err != nil {
		return err
	}
	*resultOut = result
	return nil
}

// bundleImportProjectError refuses roles, rules, skills and LOOPs without a
// target project: an import never writes platform-wide assets (only MCP
// servers may target the personal scope).
func bundleImportProjectError(w domain.BundleImportWrites) error {
	check := func(ref domain.BundleItemRef, projectID string) error {
		if strings.TrimSpace(projectID) == "" {
			return bundleInvalidWrite(ref, errors.New("an imported asset needs a target project"))
		}
		return nil
	}
	for _, item := range w.Sandboxes {
		if err := check(item.Ref, item.Def.ProjectID); err != nil {
			return err
		}
	}
	for _, item := range w.Rules {
		if err := check(item.Ref, item.Def.ProjectID); err != nil {
			return err
		}
	}
	for _, item := range w.Skills {
		if err := check(item.Ref, item.Def.ProjectID); err != nil {
			return err
		}
	}
	for _, item := range w.Agents {
		if err := check(item.Ref, item.Def.ProjectID); err != nil {
			return err
		}
	}
	for _, item := range w.Workflows {
		if err := check(item.Ref, item.Def.ProjectID); err != nil {
			return err
		}
	}
	return nil
}

// lockBundleTarget locks the row an import writes (FOR UPDATE on MySQL) and
// checks it is still what the plan saw: absent for a create, present and
// unchanged for an overwrite. It returns the locked definition, which the
// overwrite archives. Creates then use a plain insert, so a row created
// concurrently is never replaced.
func lockBundleTarget[T any](r *CatalogRepo, ref domain.BundleItemRef, table, id string, overwrite bool, planned T) (T, error) {
	var zero T
	var row payloadRow
	err := r.locking(r.DB.Table(table)).Where("id = ?", id).Take(&row).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return zero, err
	}
	if err := bundleImportFresh(ref, overwrite, err == nil); err != nil || !overwrite {
		return zero, err
	}
	var stored T
	if json.Unmarshal(row.Payload, &stored) != nil || !bytes.Equal(mustJSON(stored), mustJSON(planned)) {
		return zero, bundleTargetChanged(ref)
	}
	return stored, nil
}

// importBundleSandbox writes one sandbox profile: it locks the target row,
// checks it is still what the plan saw, applies the checks of a sandbox save
// (reserved ID, environment, driver and recipe) and inserts it (create) or
// replaces it (overwrite, no revision: sandboxes have none).
func (r *CatalogRepo) importBundleSandbox(item domain.BundleImportWrite[domain.SandboxProfile]) error {
	def := item.Def
	if strings.TrimSpace(def.ID) == "" || strings.TrimSpace(def.Name) == "" {
		return bundleInvalidWrite(item.Ref, errors.New("sandbox id and name are required"))
	}
	reserved, err := r.IsReservedSandboxID(def.ID)
	if err != nil {
		return err
	}
	if reserved {
		return bundleInvalidWrite(item.Ref, fmt.Errorf("sandbox id %s is reserved for the platform default sandbox", DefaultSandboxProfileID))
	}
	if _, err := lockBundleTarget(r, item.Ref, "sandboxes", def.ID, item.Overwrite, item.Previous); err != nil {
		return err
	}
	if err := domain.ValidateEnvironmentVariables(def.Environment); err != nil {
		return bundleInvalidWrite(item.Ref, fmt.Errorf("sandbox environment: %w", err))
	}
	if strings.TrimSpace(def.Driver) == domain.SandboxDriverLocal {
		return bundleInvalidWrite(item.Ref, errors.New("local sandbox was removed; use a native sandbox instead"))
	}
	stored := normalizeSandboxProfile(def)
	if err := domain.ValidateSandboxAssets(stored); err != nil {
		return bundleInvalidWrite(item.Ref, err)
	}
	if item.Overwrite {
		if err := r.PutSandbox(stored); err != nil {
			return bundleImportError(item.Ref, err)
		}
		return nil
	}
	if err := insertCatalogRow(r.DB, "sandboxes", map[string]any{
		"id": stored.ID, "name": stored.Name, "payload": mustJSON(stored),
	}); err != nil {
		return bundleImportError(item.Ref, err)
	}
	return nil
}

// insertRule creates a rule with a plain insert (see insertCatalogRow).
func (r *CatalogRepo) insertRule(v domain.RuleDefinition) error {
	v.UpdatedAt = time.Now().UTC()
	return insertCatalogRow(r.DB, "rules", map[string]any{
		"id": v.ID, "name": v.Name, "payload": mustJSON(v), "updated_at": timePtr(v.UpdatedAt),
	})
}

// importBundleAgent writes a role as a role save does (sharing its rules and
// skills when shared); a create is a plain insert.
func (r *CatalogRepo) importBundleAgent(item domain.BundleImportWrite[domain.AgentDefinition]) error {
	if item.Overwrite {
		return r.PutAgentWithSharing(item.Def)
	}
	if item.Def.Shared {
		if err := r.ShareAgentAssets(item.Def); err != nil {
			return err
		}
	}
	return r.putAgent(item.Def, true)
}

// errBundleNameRequired: a rule or skill save requires a name.
var errBundleNameRequired = errors.New("name is required")

func bundleTargetChanged(ref domain.BundleItemRef) error {
	return &domain.BundleError{Code: domain.BundleErrConflict, Message: ref.String() + ": the target changed during the import; preview again", Items: []domain.BundleItemRef{ref}}
}

// bundleImportFresh rejects a write whose target changed after the plan: a
// create whose ID now exists, or an overwrite whose asset is gone.
func bundleImportFresh(ref domain.BundleItemRef, overwrite, exists bool) error {
	if overwrite == exists {
		return nil
	}
	return bundleTargetChanged(ref)
}

// bundleImportError maps a write failure: BundleErrors pass through, a target
// changed since the plan is a conflict, anything else is a storage failure
// kept as a plain error so the handler answers 500 without its text.
func bundleImportError(ref domain.BundleItemRef, err error) error {
	var be *domain.BundleError
	if errors.As(err, &be) {
		return err
	}
	if errors.Is(err, errCatalogRowExists) || errors.Is(err, ErrSkillExists) {
		return bundleTargetChanged(ref)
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
	loops, err := r.WorkflowsByIDs(v.WorkflowIDs)
	if err != nil {
		return err
	}
	return RuleWorkflowBindingsError(v, nil, loops, nil)
}

// RuleWorkflowBindingsError checks the LOOP bindings of rule v against loops
// (WorkflowsByIDs of every bound ID). IDs in pending are LOOPs the import
// writes into the rule's project; IDs in kept are bindings the target rule
// already had, kept by an overwrite and not re-checked: the import does not
// add them, so a LOOP since deleted or unshared does not fail the import.
func RuleWorkflowBindingsError(v domain.RuleDefinition, pending map[string]bool, loops map[string]domain.WorkflowDefinition, kept []string) error {
	if !v.Global {
		if len(v.WorkflowIDs) > 0 {
			return errors.New("only a global rule can bind LOOPs")
		}
		return nil
	}
	keep := map[string]bool{}
	for _, id := range kept {
		keep[strings.TrimSpace(id)] = true
	}
	for _, raw := range v.WorkflowIDs {
		id := strings.TrimSpace(raw)
		if pending[id] || keep[id] {
			continue
		}
		wf, ok := loops[id]
		if !ok {
			return fmt.Errorf("LOOP %q does not exist", raw)
		}
		if !wf.Generic && wf.ProjectID != v.ProjectID && !wf.Shared {
			return fmt.Errorf("LOOP %q is not in the rule's project and is not shared", raw)
		}
	}
	return nil
}

// WorkflowsByIDs reads the LOOPs with the given IDs in one pass: generic
// templates once and stored LOOPs with batched IN queries, instead of a
// Workflow lookup per ID. Missing IDs are absent from the map.
func (r *CatalogRepo) WorkflowsByIDs(ids []string) (map[string]domain.WorkflowDefinition, error) {
	out := map[string]domain.WorkflowDefinition{}
	want := map[string]bool{}
	for _, raw := range ids {
		if id := strings.TrimSpace(raw); id != "" {
			want[id] = true
		}
	}
	if len(want) == 0 {
		return out, nil
	}
	for _, wf := range r.GenericWorkflows() {
		if want[wf.ID] {
			out[wf.ID] = wf
		}
	}
	stored := make([]string, 0, len(want))
	for id := range want {
		if _, generic := out[id]; !generic {
			stored = append(stored, id)
		}
	}
	sort.Strings(stored)
	for start := 0; start < len(stored); start += 500 {
		end := min(start+500, len(stored))
		var rows []payloadRow
		if err := r.DB.Table("workflows").Where("id IN ?", stored[start:end]).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			var wf domain.WorkflowDefinition
			if json.Unmarshal(row.Payload, &wf) == nil {
				out[row.ID] = normalizeWorkflowDefinition(wf)
			}
		}
	}
	return out, nil
}

// validateBundleRuleBindings runs the rule binding check on every imported
// rule with one read of all bound LOOPs, not a query per binding while the
// transaction holds its locks.
func (r *CatalogRepo) validateBundleRuleBindings(rules []domain.BundleImportWrite[domain.RuleDefinition]) error {
	var ids []string
	for _, item := range rules {
		ids = append(ids, item.Def.WorkflowIDs...)
	}
	loops, err := r.WorkflowsByIDs(ids)
	if err != nil {
		return err
	}
	for _, item := range rules {
		if err := RuleWorkflowBindingsError(item.Def, nil, loops, item.Previous.WorkflowIDs); err != nil {
			return bundleInvalidWrite(item.Ref, err)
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
		previous, err := r.lockBundleMCP(item)
		if err != nil {
			return "", err
		}
		change.Previous = previous
		files, err := r.archivedMCPFiles(previous.ID)
		if err != nil {
			return "", err
		}
		// Secrets are masked: a revision is readable by catalog viewers.
		snapshot := struct {
			domain.MCPServerDefinition
			ArchivedFiles []bundleRevisionFile `json:"archivedFiles"`
		}{domain.PublicMCPServer(previous), files}
		if revisionID, err = r.snapshotRevisionKeep("mcp", previous.ID, previous.Name, 0, 0, snapshot, maxFileRevisionsPerEntity); err != nil {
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

// lockBundleMCP locks the MCP server an overwrite replaces and checks its
// whole definition (scope trimmed, as the plan read it) is still the planned
// one: a concurrent edit of its name, URL, headers or files is a conflict,
// not something the import silently replaces. It returns the locked
// definition, which the overwrite archives.
func (r *CatalogRepo) lockBundleMCP(item domain.BundleImportWrite[domain.MCPServerDefinition]) (domain.MCPServerDefinition, error) {
	var row mcpServerRow
	err := r.locking(r.DB.Model(&mcpServerRow{})).Where("id = ?", item.Previous.ID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.MCPServerDefinition{}, bundleTargetChanged(item.Ref)
	}
	if err != nil {
		return domain.MCPServerDefinition{}, err
	}
	var current domain.MCPServerDefinition
	if json.Unmarshal(row.Payload, &current) != nil {
		return domain.MCPServerDefinition{}, bundleTargetChanged(item.Ref)
	}
	current.Scope = strings.TrimSpace(current.Scope)
	planned := item.Previous
	planned.Scope = strings.TrimSpace(planned.Scope)
	if !bytes.Equal(mustJSON(current), mustJSON(planned)) {
		return domain.MCPServerDefinition{}, bundleTargetChanged(item.Ref)
	}
	return current, nil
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
	if item.Overwrite {
		if err := r.PutSkill(def); err != nil {
			return "", err
		}
	} else {
		def.UpdatedAt = time.Now().UTC()
		if err := insertSkill(r.DB, def); err != nil {
			return "", err
		}
	}
	if len(item.Files) > 0 {
		return revisionID, r.PutSkillFiles(def.ID, bundleFileInputs(item.Files))
	}
	return revisionID, r.DeleteSkillFiles(def.ID)
}

func (r *CatalogRepo) importBundleWorkflow(item domain.BundleImportWrite[domain.WorkflowDefinition]) error {
	def := item.Def
	var row workflowRow
	err := r.locking(r.DB.Model(&workflowRow{})).Where("id = ?", def.ID).Take(&row).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	exists := err == nil
	if err := bundleImportFresh(item.Ref, item.Overwrite, exists); err != nil {
		return err
	}
	// Compare with the locked row, not a plain read: under MySQL REPEATABLE
	// READ a plain SELECT may return the transaction's older snapshot and miss
	// a save committed since the plan.
	var old domain.WorkflowDefinition
	if exists {
		if json.Unmarshal(row.Payload, &old) != nil {
			return bundleTargetChanged(item.Ref)
		}
		old = normalizeWorkflowDefinition(old)
		if row.Revision != item.Previous.Revision || old.Revision != item.Previous.Revision {
			return bundleTargetChanged(item.Ref) // saved since the plan
		}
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
		return r.putWorkflowRow(def, true, !exists)
	}
	if exists {
		def.Version = 0 // keep the stored release number of a draft
	}
	return r.putWorkflowRow(def, false, !exists)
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
