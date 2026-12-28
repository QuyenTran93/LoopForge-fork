package repo

import (
	"fmt"
	"strings"

	"agentflow/internal/domain"
)

// BundleClosureOptions controls BundleClosure.
type BundleClosureOptions struct {
	// IncludeDependencies follows references from the selected items.
	IncludeDependencies bool
	// ProjectID is the preferred project when a root has none (generic
	// templates, platform-wide assets) and MCP keys must be resolved.
	ProjectID string
	// UserID is the caller: role MCP keys bind to their personal servers
	// after the project's, as at run time.
	UserID int64
	// MCPVisible limits MCP key resolution to servers the caller may see.
	// Nil allows every server.
	MCPVisible func(domain.MCPServerDefinition) bool
	// IncludeSandbox pulls the fixed sandbox of each LOOP in the closure into
	// the bundle (plan D4) when the LOOP's project sees it and SandboxVisible
	// allows it. Otherwise the LOOP keeps a sandbox requirement.
	IncludeSandbox bool
	// SandboxVisible limits the sandboxes pulled in to those the caller may
	// read. Nil allows every sandbox.
	SandboxVisible func(domain.SandboxProfile) bool
}

type bundleQueueItem struct {
	ref     domain.BundleItemRef
	def     any    // definition resolved when the item was queued
	project string // project context of the referencing asset
	root    bool
}

// bundleResolver resolves closure references with the tables and generic
// templates read once per export.
type bundleResolver struct {
	r         *CatalogRepo
	rules     []domain.RuleDefinition
	templates []GenericTemplate
	mcp       []domain.MCPServerDefinition
	loaded    map[string]bool
	// sandboxes caches the stored sandbox behind each LOOP sandbox ID, so
	// LOOPs sharing a sandbox read it once per export.
	sandboxes map[string]bundleSandboxLookup
}

type bundleSandboxLookup struct {
	profile domain.SandboxProfile
	ok      bool
	err     error
}

func (b *bundleResolver) allRules() []domain.RuleDefinition {
	if !b.loaded["rules"] {
		b.loaded["rules"] = true
		b.rules = b.r.Rules()
	}
	return b.rules
}

func (b *bundleResolver) genericTemplates() []GenericTemplate {
	if !b.loaded["templates"] {
		b.loaded["templates"] = true
		b.templates = b.r.GenericTemplates()
	}
	return b.templates
}

func (b *bundleResolver) mcpServers() []domain.MCPServerDefinition {
	if !b.loaded["mcp"] {
		b.loaded["mcp"] = true
		b.mcp = b.r.MCPServers()
	}
	return b.mcp
}

// BundleClosure reads the selected catalog items and, when requested, every
// asset they reference: workflow nodes (agent, nested sop LOOP), the rules,
// skills and MCP servers of each agent, and global rules bound to a LOOP in
// the closure. Generic template LOOPs, roles, rules and skills resolve like
// at run time. A missing root returns BundleErrItemNotFound; a missing
// dependency is reported as an external reference. Two different
// definitions that would share one bundle ID return BundleErrConflict.
//
// File contents are not read here: callers check access and the estimated
// size first, then call LoadBundleFiles.
func (r *CatalogRepo) BundleClosure(items []domain.BundleItemRef, opts BundleClosureOptions) (domain.BundleSources, error) {
	src := domain.BundleSources{
		DependsOn:      map[domain.BundleItemRef][]domain.BundleDependency{},
		MCPAliases:     map[string]map[string]string{},
		TemplateSkills: map[string]bool{},
		Files:          map[domain.BundleItemRef]map[string][]byte{},
	}
	res := &bundleResolver{r: r, loaded: map[string]bool{}, sandboxes: map[string]bundleSandboxLookup{}}
	selectedSandbox := false
	var missing []domain.BundleItemRef
	seen := map[domain.BundleItemRef]bool{}
	identity := map[domain.BundleItemRef]string{}
	var conflict *domain.BundleError
	// claim records the definition behind a bundle ID and reports whether it
	// is new; a different definition under the same ID is a conflict.
	claim := func(ref domain.BundleItemRef, id string) bool {
		if !seen[ref] {
			seen[ref] = true
			identity[ref] = id
			return true
		}
		if identity[ref] != id && conflict == nil {
			conflict = bundleConflict(ref)
		}
		return false
	}
	var queue []bundleQueueItem
	for _, item := range items {
		ref := domain.BundleItemRef{Type: strings.TrimSpace(item.Type), ID: strings.TrimSpace(item.ID)}
		if ref.Type == domain.BundleAssetMCP {
			server, ok := r.MCPServer(ref.ID)
			if !ok {
				missing = append(missing, ref)
				continue
			}
			ref.ID = domain.BundleMCPID(server)
			if claim(ref, server.ID) {
				src.Roots = append(src.Roots, ref)
				src.MCPServers = append(src.MCPServers, server)
			}
			continue
		}
		if ref.Type == domain.BundleAssetSandbox {
			reserved, err := r.IsReservedSandboxID(ref.ID)
			if err != nil {
				return domain.BundleSources{}, err
			}
			if reserved {
				return domain.BundleSources{}, &domain.BundleError{Code: domain.BundleErrInvalidRequest,
					Message: "the platform default sandbox " + ref.ID + " cannot be exported; it exists on every instance", Items: []domain.BundleItemRef{ref}}
			}
		}
		if ref.Type == domain.BundleAssetSandbox {
			selectedSandbox = true
		}
		var def any
		ok := domain.ValidBundleAssetType(ref.Type)
		if ok {
			def, ok = res.resolve(ref, "", nil, true)
		}
		if !ok {
			missing = append(missing, ref)
			continue
		}
		if claim(ref, bundleDefIdentity(def)) {
			src.Roots = append(src.Roots, ref)
			queue = append(queue, bundleQueueItem{ref: ref, def: def, project: strings.TrimSpace(opts.ProjectID), root: true})
		}
	}
	if len(missing) > 0 {
		return domain.BundleSources{}, &domain.BundleError{Code: domain.BundleErrItemNotFound, Message: "bundle item not found: " + bundleRefList(missing), Items: missing}
	}
	if conflict != nil {
		return domain.BundleSources{}, conflict
	}
	for len(queue) > 0 && conflict == nil {
		item := queue[0]
		queue = queue[1:]
		var deps []domain.BundleDependency
		follow := func(ref domain.BundleItemRef, def any, project string) {
			deps = append(deps, domain.BundleDependency{Type: ref.Type, ID: ref.ID})
			if !opts.IncludeDependencies && !seen[ref] {
				return
			}
			if claim(ref, bundleDefIdentity(def)) {
				queue = append(queue, bundleQueueItem{ref: ref, def: def, project: project})
			}
		}
		switch item.ref.Type {
		case domain.BundleAssetWorkflow:
			wf := item.def.(domain.WorkflowDefinition)
			src.Workflows = append(src.Workflows, wf)
			project := bundleFirstNonEmpty(wf.ProjectID, item.project)
			added := map[domain.BundleItemRef]bool{}
			for _, node := range wf.Nodes {
				var ref domain.BundleItemRef
				switch {
				case node.Type == "sop" && strings.TrimSpace(node.SOPWorkflowID) != "":
					ref = domain.BundleItemRef{Type: domain.BundleAssetWorkflow, ID: strings.TrimSpace(node.SOPWorkflowID)}
				case strings.TrimSpace(node.AgentID) != "" && !domain.IsPreviewBuildAgent(node.AgentID):
					ref = domain.BundleItemRef{Type: domain.BundleAssetAgent, ID: strings.TrimSpace(node.AgentID)}
				default:
					continue
				}
				if added[ref] {
					continue
				}
				added[ref] = true
				def, ok := res.resolve(ref, project, &wf, false)
				if !ok {
					deps = append(deps, domain.BundleDependency{Type: ref.Type, ID: ref.ID, External: true})
					continue
				}
				follow(ref, def, project)
			}
			// Without includeSandbox only a selected sandbox can join the
			// LOOP, so the lookup is skipped when none was selected.
			ref, profile, ok, err := res.workflowSandbox(wf, project, opts, opts.IncludeSandbox || selectedSandbox)
			if err != nil {
				return domain.BundleSources{}, err
			}
			if ok && (opts.IncludeSandbox || seen[ref]) {
				deps = append(deps, domain.BundleDependency{Type: ref.Type, ID: ref.ID})
				// The bundled LOOP references the sandbox by its bundle ID.
				src.Workflows[len(src.Workflows)-1].SandboxProfileID = ref.ID
				if claim(ref, bundleDefIdentity(profile)) {
					queue = append(queue, bundleQueueItem{ref: ref, def: profile, project: project})
				}
			}
			if opts.IncludeDependencies {
				for _, rule := range res.allRules() {
					if !rule.Global || !containsTrimmed(rule.WorkflowIDs, wf.ID) {
						continue
					}
					// Generic LOOPs run in the export project: like the
					// engine, only that project's and shared rules apply.
					if wf.Generic && rule.ProjectID != project && !rule.Shared {
						continue
					}
					if !wf.Generic && !domain.CatalogVisible(rule.ProjectID, rule.Shared, wf.ProjectID) {
						continue
					}
					follow(domain.BundleItemRef{Type: domain.BundleAssetRule, ID: rule.ID}, rule, project)
				}
			}
		case domain.BundleAssetAgent:
			agent := item.def.(domain.AgentDefinition)
			src.Agents = append(src.Agents, agent)
			project := bundleFirstNonEmpty(item.project, agent.ProjectID)
			if item.root {
				project = bundleFirstNonEmpty(agent.ProjectID, item.project)
			}
			for _, id := range agent.Rules {
				ref := domain.BundleItemRef{Type: domain.BundleAssetRule, ID: strings.TrimSpace(id)}
				if rule, ok := res.rule(ref.ID, project, false); ok {
					follow(ref, rule, project)
				} else {
					deps = append(deps, domain.BundleDependency{Type: ref.Type, ID: ref.ID, External: true})
				}
			}
			for _, id := range agent.Skills {
				ref := domain.BundleItemRef{Type: domain.BundleAssetSkill, ID: strings.TrimSpace(id)}
				if skill, ok := res.skill(ref.ID, project, false); ok {
					follow(ref, skill, project)
				} else {
					deps = append(deps, domain.BundleDependency{Type: ref.Type, ID: ref.ID, External: true})
				}
			}
			// Like the engine, a role key binds once per agent, and a server
			// found for several keys of the role serves the first one.
			roleKeys := map[string]bool{}
			for _, raw := range agent.MCPServers {
				if key := bundleRoleMCPKey(r, raw); key != "" {
					roleKeys[key] = true
				}
			}
			keyIDs := map[string]string{}
			assetIDs := map[string]string{}
			aliases := map[string]string{}
			src.MCPAliases[agent.ID] = aliases
			for _, raw := range agent.MCPServers {
				raw = strings.TrimSpace(raw)
				if raw == "" {
					continue
				}
				roleKey := bundleRoleMCPKey(r, raw)
				server, name, ok := resolveBundleMCP(r, res.mcpServers(), raw, project, opts.UserID, opts.MCPVisible)
				var id string
				switch {
				case roleKey != "" && keyIDs[roleKey] != "":
					// The engine skips a key it already attached.
					id, ok = keyIDs[roleKey], true
					server = domain.MCPServerDefinition{}
				case ok && assetIDs[server.ID] != "":
					id = assetIDs[server.ID]
					server = domain.MCPServerDefinition{}
				case ok:
					if own := domain.MCPServerKey(server); name != "" && own != "" && own != name && roleKeys[own] {
						name = own
					}
					server = bundleMCPUnderRoleKey(server, name)
					id = domain.BundleMCPID(server)
				default:
					id = roleKey
					if explicit, found := r.MCPServer(raw); found {
						id = domain.BundleMCPID(explicit)
					}
				}
				if ok {
					for _, k := range []string{roleKey, name} {
						if k != "" && keyIDs[k] == "" {
							keyIDs[k] = id
						}
					}
					if server.ID != "" {
						assetIDs[server.ID] = id
					}
				}
				if _, set := aliases[raw]; !set {
					aliases[raw] = id
				}
				ref := domain.BundleItemRef{Type: domain.BundleAssetMCP, ID: id}
				if !ok {
					deps = append(deps, domain.BundleDependency{Type: ref.Type, ID: ref.ID, External: true})
					continue
				}
				deps = append(deps, domain.BundleDependency{Type: ref.Type, ID: ref.ID})
				if server.ID != "" && (opts.IncludeDependencies || seen[ref]) && claim(ref, server.ID) {
					src.MCPServers = append(src.MCPServers, server)
				}
			}
		case domain.BundleAssetSandbox:
			src.Sandboxes = append(src.Sandboxes, item.def.(domain.SandboxProfile))
		case domain.BundleAssetRule:
			src.Rules = append(src.Rules, item.def.(domain.RuleDefinition))
		case domain.BundleAssetSkill:
			skill := item.def.(domain.SkillDefinition)
			src.Skills = append(src.Skills, skill)
			if !r.bundleStoredSkill(skill) {
				src.TemplateSkills[skill.ID] = true
			}
		}
		src.DependsOn[item.ref] = dedupeBundleDeps(deps)
	}
	if conflict != nil {
		return domain.BundleSources{}, conflict
	}
	return src, nil
}

// BundleFileBytes is the base64-encoded size of every stored file of the
// skills and MCP servers in src. It sums the server-computed size column of
// the file tables, never the client-writable fileRefs of the payloads, so an
// export can be refused before any file content is read.
func (r *CatalogRepo) BundleFileBytes(src domain.BundleSources) (int64, error) {
	var raw int64
	sum := func(table, column string, ids []string) error {
		if len(ids) == 0 {
			return nil
		}
		var total int64
		if err := r.DB.Table(table).Where(column+" IN ?", ids).Select("COALESCE(SUM(size),0)").Scan(&total).Error; err != nil {
			return err
		}
		raw += total
		return nil
	}
	skillIDs := make([]string, 0, len(src.Skills))
	for _, s := range src.Skills {
		if !src.TemplateSkills[s.ID] {
			skillIDs = append(skillIDs, s.ID)
		}
	}
	mcpIDs := make([]string, 0, len(src.MCPServers))
	for _, s := range src.MCPServers {
		mcpIDs = append(mcpIDs, s.ID)
	}
	if err := sum("skill_files", "skill_id", skillIDs); err != nil {
		return 0, err
	}
	if err := sum("mcp_files", "mcp_id", mcpIDs); err != nil {
		return 0, err
	}
	return domain.BundleBase64Size(raw), nil
}

// LoadBundleFiles reads the file contents of the skills and MCP servers in
// src. Call it after the access check and BundleFileBytes. Files are read
// from the file tables whatever the payload fileRefs say, one asset at a
// time; once the encoded total passes limit it stops with
// BundleErrTooLarge (files can change between the size check and the read).
// A failed read aborts the export: a bundle never silently drops files.
func (r *CatalogRepo) LoadBundleFiles(src *domain.BundleSources, limit int64) error {
	if src.Files == nil {
		src.Files = map[domain.BundleItemRef]map[string][]byte{}
	}
	var raw int64
	add := func(ref domain.BundleItemRef, files map[string][]byte) error {
		if len(files) == 0 {
			return nil
		}
		for _, content := range files {
			raw += int64(len(content))
		}
		if limit > 0 && domain.BundleBase64Size(raw) > limit {
			return &domain.BundleError{Code: domain.BundleErrTooLarge, Message: "bundle exceeds the 64 MiB limit"}
		}
		src.Files[ref] = files
		return nil
	}
	for _, skill := range src.Skills {
		if src.TemplateSkills[skill.ID] {
			continue // a template skill carries its files inline
		}
		files, err := r.SkillFileContents(skill.ID)
		if err != nil {
			return fmt.Errorf("read files of skill %s: %w", skill.ID, err)
		}
		if err := add(domain.BundleItemRef{Type: domain.BundleAssetSkill, ID: skill.ID}, files); err != nil {
			return err
		}
	}
	for _, server := range src.MCPServers {
		files, err := r.MCPFileContents(server.ID)
		if err != nil {
			return fmt.Errorf("read files of MCP server %s: %w", domain.BundleMCPID(server), err)
		}
		if err := add(domain.BundleItemRef{Type: domain.BundleAssetMCP, ID: domain.BundleMCPID(server)}, files); err != nil {
			return err
		}
	}
	return nil
}

// bundleStoredSkill reports whether a resolved skill is the stored skill
// with its ID rather than a generic template skill. A role can resolve to a
// template skill that shares the ID of a stored skill of another project.
func (r *CatalogRepo) bundleStoredSkill(skill domain.SkillDefinition) bool {
	stored, ok := r.Skill(skill.ID)
	if !ok {
		return false
	}
	want := bundleDefIdentity(skill)
	return want != "" && bundleDefIdentity(stored) == want
}

func bundleConflict(ref domain.BundleItemRef) *domain.BundleError {
	return &domain.BundleError{
		Code:    domain.BundleErrConflict,
		Message: "different definitions resolve to the same bundle asset " + ref.String() + "; export them separately",
		Items:   []domain.BundleItemRef{ref},
	}
}

// bundleDefIdentity fingerprints a resolved definition so two lookups of
// one bundle ID can be compared.
func bundleDefIdentity(def any) string {
	sum, err := domain.BundleAssetSHA256(def)
	if err != nil {
		return ""
	}
	return sum
}

func bundleFirstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

// resolve looks up a reference in the context of the referencing asset.
// Roots (parent == nil, project == "") are the caller's own selection and
// resolve by ID.
func (b *bundleResolver) resolve(ref domain.BundleItemRef, project string, parent *domain.WorkflowDefinition, root bool) (any, bool) {
	switch ref.Type {
	case domain.BundleAssetWorkflow:
		return b.r.Workflow(ref.ID)
	case domain.BundleAssetAgent:
		return b.agent(ref.ID, parent)
	case domain.BundleAssetRule:
		return b.rule(ref.ID, project, root)
	case domain.BundleAssetSkill:
		return b.skill(ref.ID, project, root)
	case domain.BundleAssetSandbox:
		return b.r.Sandbox(ref.ID)
	}
	return nil, false
}

// workflowSandbox resolves the fixed sandbox of a LOOP for the closure: a
// stored, non-default sandbox the LOOP's project sees (project is the LOOP
// project, or the export project for a generic LOOP) and the caller may read.
// The platform default exists on every instance and never travels. A failed
// read is an error, never "no sandbox", so the export cannot silently drop a
// sandbox. lookup false skips the read (the sandbox could not join).
func (b *bundleResolver) workflowSandbox(wf domain.WorkflowDefinition, project string, opts BundleClosureOptions, lookup bool) (domain.BundleItemRef, domain.SandboxProfile, bool, error) {
	id := strings.TrimSpace(wf.SandboxProfileID)
	if !lookup || wf.AutoSelectSandbox || id == "" {
		return domain.BundleItemRef{}, domain.SandboxProfile{}, false, nil
	}
	found, cached := b.sandboxes[id]
	if !cached {
		found = b.r.bundleSandbox(id)
		b.sandboxes[id] = found
	}
	if found.err != nil {
		return domain.BundleItemRef{}, domain.SandboxProfile{}, false, found.err
	}
	profile := found.profile
	if !found.ok || !domain.CatalogVisible(profile.ProjectID, profile.Shared, project) {
		return domain.BundleItemRef{}, domain.SandboxProfile{}, false, nil
	}
	if opts.SandboxVisible != nil && !opts.SandboxVisible(profile) {
		return domain.BundleItemRef{}, domain.SandboxProfile{}, false, nil
	}
	// The stored spelling of the ID: the LOOP may reference it in another
	// case (case-insensitive ID columns).
	return domain.BundleItemRef{Type: domain.BundleAssetSandbox, ID: strings.TrimSpace(profile.ID)}, profile, true, nil
}

// bundleSandbox reads a LOOP's stored, non-reserved sandbox. Unlike Sandbox,
// a database or payload error is returned instead of reported as not found.
func (r *CatalogRepo) bundleSandbox(id string) bundleSandboxLookup {
	reserved, err := r.IsReservedSandboxID(id)
	if err != nil {
		return bundleSandboxLookup{err: fmt.Errorf("sandbox %q lookup: %w", id, err)}
	}
	if reserved {
		return bundleSandboxLookup{}
	}
	profile, ok, err := payloadOneErr[domain.SandboxProfile](r.DB, "sandboxes", id)
	if err != nil {
		return bundleSandboxLookup{err: err}
	}
	return bundleSandboxLookup{profile: platformSandboxProfile(profile), ok: ok}
}

// agent resolves a role like the engine does for a LOOP node: the generic
// template's own role first, then the stored role, then any template role
// with that ID.
func (b *bundleResolver) agent(id string, parent *domain.WorkflowDefinition) (domain.AgentDefinition, bool) {
	if parent != nil && parent.Generic {
		for _, template := range b.genericTemplates() {
			if template.Workflow.ID != parent.ID {
				continue
			}
			for _, role := range template.Agents {
				if role.ID == id {
					return role, true
				}
			}
		}
	}
	if agent, ok := b.r.Agent(id); ok {
		// A project role reusing a template role ID only binds inside its
		// own project (see AgentShadowsTemplateOutside).
		if parent != nil && strings.TrimSpace(agent.ProjectID) != "" && !agent.Shared && agent.ProjectID != parent.ProjectID {
			if role, found := b.genericAgent(id); found {
				return role, true
			}
		}
		return agent, true
	}
	return b.genericAgent(id)
}

func (b *bundleResolver) genericAgent(id string) (domain.AgentDefinition, bool) {
	for _, template := range b.genericTemplates() {
		for _, v := range template.Agents {
			if v.ID == id {
				return v, true
			}
		}
	}
	return domain.AgentDefinition{}, false
}

// rule resolves a role rule exactly as the engine does (resolveAssets): a
// stored rule of the project or a shared one, else the template rule with
// that ID. A stored rule of another project, or a platform-wide rule when the
// role runs inside a project, does not bind; without a template rule the
// reference stays external. root selects a rule by ID regardless of project.
func (b *bundleResolver) rule(id, project string, root bool) (domain.RuleDefinition, bool) {
	if v, ok := b.r.Rule(id); ok && (root || v.ProjectID == project || v.Shared) {
		return v, true
	}
	for _, template := range b.genericTemplates() {
		for _, v := range template.Rules {
			if v.ID == id {
				return v, true
			}
		}
	}
	return domain.RuleDefinition{}, false
}

// skill resolves a role skill with the engine's visibility, like rule.
func (b *bundleResolver) skill(id, project string, root bool) (domain.SkillDefinition, bool) {
	if v, ok := b.r.Skill(id); ok && (root || v.ProjectID == project || v.Shared) {
		return v, true
	}
	for _, template := range b.genericTemplates() {
		for _, v := range template.Skills {
			if v.ID == id {
				return v, true
			}
		}
	}
	return domain.SkillDefinition{}, false
}

// resolveBundleMCP maps a role's mcpServers entry (stored ID or logical key)
// to the server the engine binds when the role runs in project for userID
// (engine.resolveRoleMCPServers):
//  1. the project's MCP with the key, else with the referenced asset's URL,
//  2. the user's own personal (non-market) MCP the same way,
//  3. the referenced asset itself when it is visible in that project,
//  4. a project install of a market entry matched by ID/URL.
//
// Ties pick the lowest ID. name is the key the engine attaches the server
// under: the role's key, or "" for a legacy market install. When the server
// the engine binds is not visible to the caller, the reference stays
// external (ok is false): another server never stands in for it.
func resolveBundleMCP(r *CatalogRepo, all []domain.MCPServerDefinition, raw, project string, userID int64, visible func(domain.MCPServerDefinition) bool) (server domain.MCPServerDefinition, name string, ok bool) {
	server, name, ok = bundleEngineMCP(r, all, raw, project, userID)
	if !ok || (visible != nil && !visible(server)) {
		return domain.MCPServerDefinition{}, "", false
	}
	return server, name, true
}

func bundleEngineMCP(r *CatalogRepo, all []domain.MCPServerDefinition, raw, project string, userID int64) (domain.MCPServerDefinition, string, bool) {
	project = strings.TrimSpace(project)
	key := domain.NormalizeMCPKey(raw)
	explicit, hasExplicit := r.MCPServer(raw)
	if hasExplicit {
		key = domain.MCPServerKey(explicit)
	}
	wantURL := bundleMCPURL(explicit.URL)
	const scopeProject, scopePersonal, byKey, byURL = 0, 1, 0, 1
	var found [2][2]domain.MCPServerDefinition
	var has [2][2]bool
	if key != "" || wantURL != "" {
		for _, s := range all {
			scope := -1
			switch strings.TrimSpace(s.Scope) {
			case "project":
				if project != "" && strings.TrimSpace(s.ProjectID) == project {
					scope = scopeProject
				}
			case "personal":
				if userID > 0 && s.OwnerUserID == userID && strings.TrimSpace(s.MarketID) == "" {
					scope = scopePersonal
				}
			}
			if scope < 0 {
				continue
			}
			if key != "" && domain.MCPServerKey(s) == key && (!has[scope][byKey] || s.ID < found[scope][byKey].ID) {
				found[scope][byKey], has[scope][byKey] = s, true
			}
			if wantURL != "" && s.Transport == "http" && bundleMCPURL(s.URL) == wantURL && (!has[scope][byURL] || s.ID < found[scope][byURL].ID) {
				found[scope][byURL], has[scope][byURL] = s, true
			}
		}
	}
	for _, scope := range []int{scopeProject, scopePersonal} {
		for _, match := range []int{byKey, byURL} {
			if has[scope][match] {
				return found[scope][match], key, true
			}
		}
	}
	if hasExplicit && bundleRoleMCPVisible(explicit, project, userID) {
		return explicit, key, true
	}
	if ref := strings.TrimSpace(raw); ref != "" && project != "" {
		for _, s := range all {
			if s.Scope == "project" && s.ProjectID == project && bundleMarketMCPMatches(s, ref) {
				return s, "", true
			}
		}
	}
	return domain.MCPServerDefinition{}, "", false
}

// bundleRoleMCPKey is the logical key a role's mcpServers entry stands for:
// the stored asset's key for an asset ID, else the normalized entry.
func bundleRoleMCPKey(r *CatalogRepo, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if explicit, ok := r.MCPServer(raw); ok {
		return domain.MCPServerKey(explicit)
	}
	return domain.NormalizeMCPKey(raw)
}

// bundleMCPUnderRoleKey mirrors engine.attachUnderRoleKey: the server is
// exported under the key the run attaches it under, so the agent's tools keep
// their mcp__<key>__* names after import. Market installs, reserved runtime
// names and empty keys keep the server's own key.
func bundleMCPUnderRoleKey(server domain.MCPServerDefinition, key string) domain.MCPServerDefinition {
	if key == "" || domain.MCPServerKey(server) == key || strings.TrimSpace(server.MarketID) != "" || domain.ReservedRuntimeMCPName(key) {
		return server
	}
	server.Key = key
	return server
}

// bundleRoleMCPVisible mirrors engine.roleMCPServerVisible.
func bundleRoleMCPVisible(server domain.MCPServerDefinition, project string, userID int64) bool {
	switch server.Scope {
	case "":
		return false
	case "project":
		return server.ProjectID == project
	case "personal":
		return server.OwnerUserID == userID && server.MarketID == ""
	default:
		return true
	}
}

// bundleMarketMCPMatches mirrors engine.projectMarketMCPMatches.
func bundleMarketMCPMatches(server domain.MCPServerDefinition, ref string) bool {
	marketID := strings.TrimSpace(server.MarketID)
	if ref == "" || marketID == "" {
		return false
	}
	if strings.EqualFold(marketID, ref) {
		return true
	}
	u := strings.ToLower(strings.TrimRight(strings.TrimSpace(server.URL), "/"))
	return strings.HasSuffix(u, "/"+strings.ToLower(ref))
}

func bundleMCPURL(raw string) string {
	return strings.TrimRight(strings.ToLower(strings.TrimSpace(raw)), "/")
}

func dedupeBundleDeps(deps []domain.BundleDependency) []domain.BundleDependency {
	out := make([]domain.BundleDependency, 0, len(deps))
	seen := map[domain.BundleDependency]bool{}
	for _, d := range deps {
		if d.ID == "" || seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	return out
}

func containsTrimmed(values []string, want string) bool {
	for _, v := range values {
		if strings.TrimSpace(v) == want {
			return true
		}
	}
	return false
}

func bundleRefList(refs []domain.BundleItemRef) string {
	parts := make([]string, len(refs))
	for i, ref := range refs {
		parts[i] = ref.String()
	}
	return strings.Join(parts, ", ")
}
