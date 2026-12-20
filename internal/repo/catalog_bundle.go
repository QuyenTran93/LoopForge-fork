package repo

import (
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
	// MCPVisible limits MCP key resolution to servers the caller may see.
	// Nil allows every server.
	MCPVisible func(domain.MCPServerDefinition) bool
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
		DependsOn:  map[domain.BundleItemRef][]domain.BundleDependency{},
		MCPAliases: map[string]string{},
		Files:      map[domain.BundleItemRef]map[string][]byte{},
	}
	res := &bundleResolver{r: r, loaded: map[string]bool{}}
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
		var def any
		ok := domain.ValidBundleAssetType(ref.Type)
		if ok {
			def, ok = res.resolve(ref, "", nil)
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
				def, ok := res.resolve(ref, project, &wf)
				if !ok {
					deps = append(deps, domain.BundleDependency{Type: ref.Type, ID: ref.ID, External: true})
					continue
				}
				follow(ref, def, project)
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
				if rule, ok := res.rule(ref.ID, project); ok {
					follow(ref, rule, project)
				} else {
					deps = append(deps, domain.BundleDependency{Type: ref.Type, ID: ref.ID, External: true})
				}
			}
			for _, id := range agent.Skills {
				ref := domain.BundleItemRef{Type: domain.BundleAssetSkill, ID: strings.TrimSpace(id)}
				if skill, ok := res.skill(ref.ID, project); ok {
					follow(ref, skill, project)
				} else {
					deps = append(deps, domain.BundleDependency{Type: ref.Type, ID: ref.ID, External: true})
				}
			}
			for _, raw := range agent.MCPServers {
				raw = strings.TrimSpace(raw)
				if raw == "" {
					continue
				}
				server, ok := resolveBundleMCP(r, res.mcpServers(), raw, project, opts.MCPVisible)
				var id string
				if ok {
					id = domain.BundleMCPID(server)
				} else {
					id = domain.NormalizeMCPKey(raw)
					if explicit, found := r.MCPServer(raw); found {
						id = domain.BundleMCPID(explicit)
					}
				}
				if prev, set := src.MCPAliases[raw]; set && prev != id && conflict == nil {
					conflict = bundleConflict(domain.BundleItemRef{Type: domain.BundleAssetMCP, ID: id})
				}
				src.MCPAliases[raw] = id
				ref := domain.BundleItemRef{Type: domain.BundleAssetMCP, ID: id}
				if !ok {
					deps = append(deps, domain.BundleDependency{Type: ref.Type, ID: ref.ID, External: true})
					continue
				}
				deps = append(deps, domain.BundleDependency{Type: ref.Type, ID: ref.ID})
				if (opts.IncludeDependencies || seen[ref]) && claim(ref, server.ID) {
					src.MCPServers = append(src.MCPServers, server)
				}
			}
		case domain.BundleAssetRule:
			src.Rules = append(src.Rules, item.def.(domain.RuleDefinition))
		case domain.BundleAssetSkill:
			src.Skills = append(src.Skills, item.def.(domain.SkillDefinition))
		}
		src.DependsOn[item.ref] = dedupeBundleDeps(deps)
	}
	if conflict != nil {
		return domain.BundleSources{}, conflict
	}
	return src, nil
}

// LoadBundleFiles reads the file contents of the skills and MCP servers in
// src. Call it after the access and size checks.
func (r *CatalogRepo) LoadBundleFiles(src *domain.BundleSources) {
	if src.Files == nil {
		src.Files = map[domain.BundleItemRef]map[string][]byte{}
	}
	for _, skill := range src.Skills {
		if len(skill.FileRefs) == 0 {
			continue
		}
		if files := r.SkillFileContents(skill.ID); len(files) > 0 {
			src.Files[domain.BundleItemRef{Type: domain.BundleAssetSkill, ID: skill.ID}] = files
		}
	}
	for _, server := range src.MCPServers {
		if len(server.FileRefs) == 0 {
			continue
		}
		if files := r.MCPFileContents(server.ID); len(files) > 0 {
			src.Files[domain.BundleItemRef{Type: domain.BundleAssetMCP, ID: domain.BundleMCPID(server)}] = files
		}
	}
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
func (b *bundleResolver) resolve(ref domain.BundleItemRef, project string, parent *domain.WorkflowDefinition) (any, bool) {
	switch ref.Type {
	case domain.BundleAssetWorkflow:
		return b.r.Workflow(ref.ID)
	case domain.BundleAssetAgent:
		return b.agent(ref.ID, parent)
	case domain.BundleAssetRule:
		return b.rule(ref.ID, project)
	case domain.BundleAssetSkill:
		return b.skill(ref.ID, project)
	}
	return nil, false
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

// rule resolves a role rule as the engine does: a stored rule visible to the
// project, else the template rule with that ID.
func (b *bundleResolver) rule(id, project string) (domain.RuleDefinition, bool) {
	if v, ok := b.r.Rule(id); ok && (project == "" || v.ProjectID == project || v.Shared || v.ProjectID == "") {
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

func (b *bundleResolver) skill(id, project string) (domain.SkillDefinition, bool) {
	if v, ok := b.r.Skill(id); ok && (project == "" || v.ProjectID == project || v.Shared || v.ProjectID == "") {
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
// to a visible server, preferring the explicit ID, then the project of the
// referencing asset, then a personal copy, then any other visible server.
func resolveBundleMCP(r *CatalogRepo, all []domain.MCPServerDefinition, raw, project string, visible func(domain.MCPServerDefinition) bool) (domain.MCPServerDefinition, bool) {
	ok := func(s domain.MCPServerDefinition) bool { return visible == nil || visible(s) }
	key := domain.NormalizeMCPKey(raw)
	if explicit, found := r.MCPServer(raw); found {
		if ok(explicit) {
			return explicit, true
		}
		key = domain.MCPServerKey(explicit)
	}
	if key == "" {
		return domain.MCPServerDefinition{}, false
	}
	best, rank := domain.MCPServerDefinition{}, 0
	for _, s := range all {
		if domain.MCPServerKey(s) != key || !ok(s) {
			continue
		}
		score := 1
		switch {
		case s.Scope == "project" && project != "" && s.ProjectID == project:
			score = 3
		case s.Scope == "personal":
			score = 2
		}
		if score > rank {
			best, rank = s, score
		}
	}
	return best, rank > 0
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
