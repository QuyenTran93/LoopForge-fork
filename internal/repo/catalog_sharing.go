package repo

import (
	"fmt"
	"slices"
	"strings"

	"agentflow/internal/domain"
)

// PutAgentWithSharing preserves the catalog save path: a shared agent shares
// its owned rules and skills before its definition is saved.
func (r *CatalogRepo) PutAgentWithSharing(v domain.AgentDefinition) error {
	if v.Shared {
		if err := r.ShareAgentAssets(v); err != nil {
			return err
		}
	}
	return r.PutAgent(v)
}

// ShareAgent shares a stored agent through the same boundary as catalog saves.
// Already-shared agents are reused without replaying their dependency writes.
func (r *CatalogRepo) ShareAgent(id string) error {
	return r.ShareAgents([]string{id})
}

// ShareAgents shares stored agents (a shared LOOP save shares all its private
// roles at once). Locks follow the order of a role save and an import: the
// rules of all the roles, then their skills (each read FOR UPDATE on MySQL
// and written back shared), then each role row read FOR UPDATE and written
// back, so two such transactions cannot deadlock on each other and the
// payload written back cannot undo a concurrent save.
func (r *CatalogRepo) ShareAgents(ids []string) error {
	var pending []domain.AgentDefinition
	for _, id := range ids {
		v, ok, err := payloadOneErr[domain.AgentDefinition](r.DB, "agents", id)
		if err != nil {
			return fmt.Errorf("share role %q: %w", id, err)
		}
		if !ok {
			return fmt.Errorf("agent %q not found", id)
		}
		if !v.Shared {
			pending = append(pending, v)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	if err := r.shareAgentsAssets(pending); err != nil {
		return err
	}
	for _, v := range pending {
		locked, ok, err := payloadOneErr[domain.AgentDefinition](r.locking(r.DB), "agents", v.ID)
		if err != nil {
			return fmt.Errorf("share role %q: %w", v.ID, err)
		}
		if !ok {
			return fmt.Errorf("agent %q not found", v.ID)
		}
		if locked.Shared {
			continue
		}
		if !slices.Equal(locked.Rules, v.Rules) || !slices.Equal(locked.Skills, v.Skills) || locked.ProjectID != v.ProjectID {
			// A save changed the role between the two reads: share what it
			// binds now. Only this rare case locks a rule or skill after a role.
			if err := r.ShareAgentAssets(locked); err != nil {
				return err
			}
		}
		locked.Shared = true
		if err := r.PutAgent(locked); err != nil {
			return fmt.Errorf("share role %q: %w", v.ID, err)
		}
	}
	return nil
}

// ShareAgentAssets is the existing catalog policy for direct agent bindings.
// Each rule and skill is read FOR UPDATE (MySQL) before it is written back.
func (r *CatalogRepo) ShareAgentAssets(agent domain.AgentDefinition) error {
	return r.shareAgentsAssets([]domain.AgentDefinition{agent})
}

// shareAgentsAssets shares the rules of all agents, then their skills, so
// every rule is locked before any skill whatever the number of roles.
func (r *CatalogRepo) shareAgentsAssets(agents []domain.AgentDefinition) error {
	for _, agent := range agents {
		for _, id := range agent.Rules {
			item, ok, err := payloadOneErr[domain.RuleDefinition](r.locking(r.DB), "rules", id)
			if err != nil {
				return fmt.Errorf("share rule %q: %w", id, err)
			}
			if !ok || item.Shared || (item.ProjectID != "" && item.ProjectID != agent.ProjectID) {
				continue
			}
			item.Shared = true
			if err := r.PutRule(item); err != nil {
				return fmt.Errorf("share rule %q: %w", id, err)
			}
		}
	}
	for _, agent := range agents {
		for _, id := range agent.Skills {
			item, ok, err := payloadOneErr[domain.SkillDefinition](r.locking(r.DB), "skills", id)
			if err != nil {
				return fmt.Errorf("share skill %q: %w", id, err)
			}
			if !ok || item.Shared || (item.ProjectID != "" && item.ProjectID != agent.ProjectID) {
				continue
			}
			item.Shared = true
			if err := r.PutSkill(item); err != nil {
				return fmt.Errorf("share skill %q: %w", id, err)
			}
		}
	}
	return nil
}

// ShareSkill keeps the stored definition and file manifest intact when only
// its sharing state changes. Skill file contents remain in their own table.
func (r *CatalogRepo) ShareSkill(id string) error {
	v, ok := r.Skill(id)
	if !ok {
		return fmt.Errorf("skill %q not found", id)
	}
	if v.Shared {
		return nil
	}
	v.Shared = true
	return r.PutSkill(v)
}

// ValidateWorkflowAgentScopes is shared by LOOP saves and sharing transitions.
func (r *CatalogRepo) ValidateWorkflowAgentScopes(workflow domain.WorkflowDefinition) error {
	_, err := r.privateWorkflowAgents(workflow)
	return err
}

// privateWorkflowAgents validates direct role bindings and returns the roles
// owned by the LOOP project that still need to be shared.
func (r *CatalogRepo) privateWorkflowAgents(workflow domain.WorkflowDefinition) ([]string, error) {
	projectID := strings.TrimSpace(workflow.ProjectID)
	if projectID == "" {
		return nil, nil
	}
	seen := map[string]bool{}
	var private []string
	for _, node := range workflow.Nodes {
		if node.Type != "agent" {
			continue
		}
		agentID := strings.TrimSpace(node.AgentID)
		if agentID == "" || domain.IsPreviewBuildAgent(agentID) {
			continue
		}
		agent, ok := r.Agent(agentID)
		if !ok {
			return nil, fmt.Errorf("Role %q does not exist", agentID)
		}
		owner := strings.TrimSpace(agent.ProjectID)
		if owner == "" || (owner != projectID && !agent.Shared) {
			return nil, fmt.Errorf("Role %q is not in the current project and is not shared yet", agent.Name)
		}
		if !agent.Shared && !seen[agentID] {
			seen[agentID] = true
			private = append(private, agentID)
		}
	}
	return private, nil
}

// ValidateWorkflowSharing checks the sandbox bound to a fixed LOOP. Automatic
// LOOPs resolve and validate a sandbox in the target project at run admission.
func (r *CatalogRepo) ValidateWorkflowSharing(v domain.WorkflowDefinition) error {
	if v.AutoSelectSandbox {
		return nil
	}
	if strings.TrimSpace(v.SandboxProfileID) == "" {
		return fmt.Errorf("workflow sandboxProfileId is required")
	}
	profile, ok := r.Sandbox(v.SandboxProfileID)
	if !ok {
		return fmt.Errorf("sandbox profile not found")
	}
	if v.ProjectID != "" && profile.ProjectID != "" && profile.ProjectID != v.ProjectID && !profile.Shared {
		return fmt.Errorf("Sandbox is not in the current project and is not shared yet")
	}
	if v.Shared && !profile.Shared {
		return fmt.Errorf("Shared LOOPs can only use shared sandboxes")
	}
	return nil
}

// ShareWorkflow shares a stored LOOP through the catalog save path. Repeating
// the operation also shares any still-private direct roles from an older save.
func (r *CatalogRepo) ShareWorkflow(id string) error {
	v, ok := r.Workflow(id)
	if !ok {
		return fmt.Errorf("workflow %q not found", id)
	}
	if v.Generic {
		return nil
	}
	if !v.Shared {
		v.Shared = true
		if err := r.ValidateWorkflowSharing(v); err != nil {
			return err
		}
	}
	return r.PutWorkflow(v)
}
