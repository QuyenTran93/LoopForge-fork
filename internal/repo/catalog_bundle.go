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
	project string // project context of the referencing asset
	parent  *domain.WorkflowDefinition
	root    bool
}

// BundleClosure reads the selected catalog items and, when requested, every
// asset they reference: workflow nodes (agent, nested sop LOOP), the rules,
// skills and MCP servers of each agent, and global rules bound to a LOOP in
// the closure. Generic template LOOPs, roles, rules and skills resolve like
// at run time. A missing root returns BundleErrItemNotFound; a missing
// dependency is reported as an external reference.
func (r *CatalogRepo) BundleClosure(items []domain.BundleItemRef, opts BundleClosureOptions) (domain.BundleSources, error) {
	src := domain.BundleSources{
		DependsOn:  map[domain.BundleItemRef][]domain.BundleDependency{},
		MCPAliases: map[string]string{},
		Files:      map[domain.BundleItemRef]map[string][]byte{},
	}
	var missing []domain.BundleItemRef
	seen := map[domain.BundleItemRef]bool{}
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
			if !seen[ref] {
				seen[ref] = true
				src.Roots = append(src.Roots, ref)
				r.addBundleMCP(&src, server)
			}
			continue
		}
		if !domain.ValidBundleAssetType(ref.Type) || !r.bundleAssetExistsFor(ref, "", nil) {
			missing = append(missing, ref)
			continue
		}
		if !seen[ref] {
			seen[ref] = true
			src.Roots = append(src.Roots, ref)
			queue = append(queue, bundleQueueItem{ref: ref, project: strings.TrimSpace(opts.ProjectID), root: true})
		}
	}
	if len(missing) > 0 {
		return domain.BundleSources{}, &domain.BundleError{Code: domain.BundleErrItemNotFound, Message: "bundle item not found: " + bundleRefList(missing), Items: missing}
	}
	var allMCP []domain.MCPServerDefinition
	mcpServers := func() []domain.MCPServerDefinition {
		if allMCP == nil {
			allMCP = r.MCPServers()
		}
		return allMCP
	}
	for len(queue) > 0 {
		item := queue[0]
		queue = queue[1:]
		var deps []domain.BundleDependency
		follow := func(ref domain.BundleItemRef, project string, parent *domain.WorkflowDefinition) {
			deps = append(deps, domain.BundleDependency{Type: ref.Type, ID: ref.ID})
			if opts.IncludeDependencies && !seen[ref] {
				seen[ref] = true
				queue = append(queue, bundleQueueItem{ref: ref, project: project, parent: parent})
			}
		}
		switch item.ref.Type {
		case domain.BundleAssetWorkflow:
			wf, _ := r.Workflow(item.ref.ID)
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
				if !r.bundleAssetExistsFor(ref, project, &wf) {
					deps = append(deps, domain.BundleDependency{Type: ref.Type, ID: ref.ID, External: true})
					continue
				}
				wfCopy := wf
				follow(ref, project, &wfCopy)
			}
			if opts.IncludeDependencies {
				for _, rule := range r.Rules() {
					if rule.Global && containsTrimmed(rule.WorkflowIDs, wf.ID) && (wf.Generic || domain.CatalogVisible(rule.ProjectID, rule.Shared, wf.ProjectID)) {
						follow(domain.BundleItemRef{Type: domain.BundleAssetRule, ID: rule.ID}, project, nil)
					}
				}
			}
		case domain.BundleAssetAgent:
			agent, _ := r.bundleAgent(item.ref.ID, item.parent)
			src.Agents = append(src.Agents, agent)
			project := bundleFirstNonEmpty(item.project, agent.ProjectID)
			if item.root {
				project = bundleFirstNonEmpty(agent.ProjectID, item.project)
			}
			for _, id := range agent.Rules {
				ref := domain.BundleItemRef{Type: domain.BundleAssetRule, ID: strings.TrimSpace(id)}
				if _, ok := r.bundleRule(ref.ID, project); ok {
					follow(ref, project, nil)
				} else {
					deps = append(deps, domain.BundleDependency{Type: ref.Type, ID: ref.ID, External: true})
				}
			}
			for _, id := range agent.Skills {
				ref := domain.BundleItemRef{Type: domain.BundleAssetSkill, ID: strings.TrimSpace(id)}
				if _, ok := r.bundleSkill(ref.ID, project); ok {
					follow(ref, project, nil)
				} else {
					deps = append(deps, domain.BundleDependency{Type: ref.Type, ID: ref.ID, External: true})
				}
			}
			for _, raw := range agent.MCPServers {
				raw = strings.TrimSpace(raw)
				if raw == "" {
					continue
				}
				server, ok := resolveBundleMCP(r, mcpServers(), raw, project, opts.MCPVisible)
				if !ok {
					id := domain.NormalizeMCPKey(raw)
					if explicit, found := r.MCPServer(raw); found {
						id = domain.BundleMCPID(explicit)
					}
					src.MCPAliases[raw] = id
					deps = append(deps, domain.BundleDependency{Type: domain.BundleAssetMCP, ID: id, External: true})
					continue
				}
				ref := domain.BundleItemRef{Type: domain.BundleAssetMCP, ID: domain.BundleMCPID(server)}
				src.MCPAliases[raw] = ref.ID
				deps = append(deps, domain.BundleDependency{Type: ref.Type, ID: ref.ID})
				if opts.IncludeDependencies && !seen[ref] {
					seen[ref] = true
					r.addBundleMCP(&src, server)
				}
			}
		case domain.BundleAssetRule:
			rule, _ := r.bundleRule(item.ref.ID, bundleContext(item))
			src.Rules = append(src.Rules, rule)
		case domain.BundleAssetSkill:
			skill, _ := r.bundleSkill(item.ref.ID, bundleContext(item))
			src.Skills = append(src.Skills, skill)
			if len(skill.FileRefs) > 0 {
				if files := r.SkillFileContents(skill.ID); len(files) > 0 {
					src.Files[item.ref] = files
				}
			}
		}
		src.DependsOn[item.ref] = dedupeBundleDeps(deps)
	}
	return src, nil
}

func (r *CatalogRepo) addBundleMCP(src *domain.BundleSources, server domain.MCPServerDefinition) {
	src.MCPServers = append(src.MCPServers, server)
	if len(server.FileRefs) > 0 {
		if files := r.MCPFileContents(server.ID); len(files) > 0 {
			src.Files[domain.BundleItemRef{Type: domain.BundleAssetMCP, ID: domain.BundleMCPID(server)}] = files
		}
	}
}

// bundleContext resolves a selected rule/skill by its stored ID; a
// dependency resolves in the project of the asset that references it.
func bundleContext(item bundleQueueItem) string {
	if item.root {
		return ""
	}
	return item.project
}

func bundleFirstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

func (r *CatalogRepo) bundleAssetExistsFor(ref domain.BundleItemRef, project string, parent *domain.WorkflowDefinition) bool {
	var ok bool
	switch ref.Type {
	case domain.BundleAssetWorkflow:
		_, ok = r.Workflow(ref.ID)
	case domain.BundleAssetAgent:
		_, ok = r.bundleAgent(ref.ID, parent)
	case domain.BundleAssetRule:
		_, ok = r.bundleRule(ref.ID, project)
	case domain.BundleAssetSkill:
		_, ok = r.bundleSkill(ref.ID, project)
	}
	return ok
}

// bundleAgent resolves a role like the engine does for a LOOP node: the
// generic template's own role first, then the stored role, then any
// template role with that ID.
func (r *CatalogRepo) bundleAgent(id string, parent *domain.WorkflowDefinition) (domain.AgentDefinition, bool) {
	if parent != nil && parent.Generic {
		if template, ok := r.GenericTemplateByWorkflow(parent.ID); ok {
			for _, role := range template.Agents {
				if role.ID == id {
					return role, true
				}
			}
		}
	}
	if agent, ok := r.Agent(id); ok {
		if parent != nil && r.AgentShadowsTemplateOutside(agent, parent.ProjectID) {
			return r.GenericAgentByID(id)
		}
		return agent, true
	}
	return r.GenericAgentByID(id)
}

// bundleRule resolves a role rule as the engine does: a stored rule visible
// to the project, else the template rule with that ID.
func (r *CatalogRepo) bundleRule(id, project string) (domain.RuleDefinition, bool) {
	if v, ok := r.Rule(id); ok && (project == "" || v.ProjectID == project || v.Shared || v.ProjectID == "") {
		return v, true
	}
	return r.GenericRuleByID(id)
}

func (r *CatalogRepo) bundleSkill(id, project string) (domain.SkillDefinition, bool) {
	if v, ok := r.Skill(id); ok && (project == "" || v.ProjectID == project || v.Shared || v.ProjectID == "") {
		return v, true
	}
	return r.GenericSkillByID(id)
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
