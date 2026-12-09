package repo

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"agentflow/internal/domain"
)

var ErrSharedScheduleReferences = errors.New("Shared job referenced assets are unavailable")

// sharedScheduleAssets resolves only the direct references of a shared
// schedule. Nested dependencies remain owned by the referenced asset's
// existing resolver and are intentionally not pinned into the schedule.
func (r *CatalogRepo) sharedScheduleAssets(refs []domain.AssistantReference) ([]domain.SharedScheduleAsset, error) {
	refs, err := r.directScheduleReferences(refs)
	if err != nil {
		return nil, err
	}
	out := make([]domain.SharedScheduleAsset, 0, len(refs))
	for _, ref := range refs {
		_, shared, found := r.sharedScheduleReference(ref)
		if !found || !shared {
			return nil, fmt.Errorf("%w: %s/%s does not exist or is not shared yet", ErrSharedScheduleReferences, ref.Type, ref.ID)
		}
		out = append(out, domain.SharedScheduleAsset{Type: ref.Type, ID: ref.ID, ProjectID: ref.ProjectID})
	}
	return out, nil
}

func (r *CatalogRepo) directScheduleReferences(refs []domain.AssistantReference) ([]domain.AssistantReference, error) {
	if len(refs) > 12 {
		return nil, fmt.Errorf("%w: at most 12 assets can be referenced", ErrSharedScheduleReferences)
	}
	out := make([]domain.AssistantReference, 0, len(refs))
	seen := map[string]bool{}
	for _, raw := range refs {
		ref := domain.AssistantReference{Type: strings.TrimSpace(raw.Type), ID: strings.TrimSpace(raw.ID)}
		if ref.Type != "agent" && ref.Type != "skill" && ref.Type != "sop" {
			return nil, fmt.Errorf("%w: %s cannot be shared with AI scheduled jobs", ErrSharedScheduleReferences, ref.Type)
		}
		key := ref.Type + "/" + ref.ID
		if seen[key] {
			continue
		}
		canonical, _, found := r.sharedScheduleReference(ref)
		if ref.ID == "" || !found {
			return nil, fmt.Errorf("%w: %s does not exist", ErrSharedScheduleReferences, key)
		}
		seen[key] = true
		out = append(out, canonical)
	}
	return out, nil
}

// shareScheduleReference delegates the next dependency boundary to the
// referenced asset's sharing path. The caller supplies the publish transaction.
func (r *CatalogRepo) shareScheduleReference(ref domain.AssistantReference, projectID string) error {
	canonical, shared, found := r.sharedScheduleReference(ref)
	if !found {
		return fmt.Errorf("%w: %s/%s does not exist", ErrSharedScheduleReferences, ref.Type, ref.ID)
	}
	// An owner republishing an older shared LOOP may still need to share its
	// direct roles. Reusing another project's LOOP must not change its assets.
	if shared && (ref.Type != "sop" || canonical.ProjectID != projectID) {
		return nil
	}
	if canonical.ProjectID != projectID {
		return fmt.Errorf("%w: %s/%s is not in the current project and is not shared yet", ErrSharedScheduleReferences, ref.Type, ref.ID)
	}
	var err error
	switch ref.Type {
	case "agent":
		err = r.ShareAgent(ref.ID)
	case "skill":
		err = r.ShareSkill(ref.ID)
	case "sop":
		err = r.ShareWorkflow(ref.ID)
	default:
		return fmt.Errorf("%w: %s cannot be shared with AI scheduled jobs", ErrSharedScheduleReferences, ref.Type)
	}
	if err != nil {
		return fmt.Errorf("%w: failed to share %s/%s: %w", ErrSharedScheduleReferences, ref.Type, ref.ID, err)
	}
	return nil
}

// Resolve direct references through the same catalog records used by chat.
// Template-internal roles and skills are resolved by the LOOP engine, not here.
func (r *CatalogRepo) sharedScheduleReference(ref domain.AssistantReference) (domain.AssistantReference, bool, bool) {
	ref = domain.AssistantReference{Type: strings.TrimSpace(ref.Type), ID: strings.TrimSpace(ref.ID)}
	switch ref.Type {
	case "agent":
		v, ok := r.Agent(ref.ID)
		ref.Name, ref.ProjectID = v.Name, v.ProjectID
		return ref, v.Shared, ok
	case "skill":
		v, ok := r.Skill(ref.ID)
		ref.Name, ref.ProjectID = v.Name, v.ProjectID
		return ref, v.Shared, ok
	case "sop":
		v, ok := r.Workflow(ref.ID)
		ref.Name, ref.ProjectID = v.Name, v.ProjectID
		return ref, v.Shared || v.Generic, ok
	default:
		return ref, false, false
	}
}

// ValidateSharedScheduleAssets rechecks current permissions against the
// version's direct references. Nested dependencies remain governed by the
// referenced asset's own resolver.
func (r *CatalogRepo) ValidateSharedScheduleAssets(v domain.SharedScheduleVersion) error {
	assets, err := r.sharedScheduleAssets(v.References)
	if err != nil {
		return err
	}
	if len(assets) != len(v.Assets) {
		return fmt.Errorf("%w: direct reference list does not match the shared version", ErrSharedScheduleReferences)
	}
	for _, asset := range assets {
		if !slices.Contains(v.Assets, asset) {
			return fmt.Errorf("%w: ownership of %s/%s changed; publish a new version", ErrSharedScheduleReferences, asset.Type, asset.ID)
		}
	}
	return nil
}

// PreviewSharedSchedulePublish performs a read-only preflight of the exact
// sharing side effects and blocking dependencies that PublishSharedSchedule
// would encounter, without mutating any catalog record.
func (r *CatalogRepo) PreviewSharedSchedulePublish(jobID, projectID string) (domain.SharedSchedulePublishPreview, error) {
	out := domain.SharedSchedulePublishPreview{
		AutoShared:    []domain.SharedSchedulePublishAsset{},
		AlreadyShared: []domain.SharedSchedulePublishAsset{},
		Blockers:      []domain.SharedSchedulePublishBlocker{},
	}
	job, ok := r.ScheduleJob(jobID)
	if !ok {
		return out, fmt.Errorf("Schedule does not exist")
	}
	if !job.SkipDispatch || job.SharedTaskID != "" || job.ProjectID != projectID {
		return out, fmt.Errorf("A shared version can only be published from a standalone AI schedule in the current project")
	}
	if len(job.References) > 12 {
		out.Blockers = append(out.Blockers, domain.SharedSchedulePublishBlocker{
			Message: "At most 12 assets may be referenced",
		})
	}
	autoSeen := map[string]bool{}
	alreadySeen := map[string]bool{}
	addAuto := func(typ, id, name, via string) {
		key := typ + "\x00" + id
		if autoSeen[key] {
			return
		}
		autoSeen[key] = true
		if strings.TrimSpace(name) == "" {
			name = id
		}
		out.AutoShared = append(out.AutoShared, domain.SharedSchedulePublishAsset{
			Type: typ, ID: id, Name: name, Via: via,
		})
	}
	addAlready := func(typ, id, name string) {
		key := typ + "\x00" + id
		if alreadySeen[key] || autoSeen[key] {
			return
		}
		alreadySeen[key] = true
		if strings.TrimSpace(name) == "" {
			name = id
		}
		out.AlreadyShared = append(out.AlreadyShared, domain.SharedSchedulePublishAsset{
			Type: typ, ID: id, Name: name,
		})
	}
	collectPrivateAgent := func(agent domain.AgentDefinition, via string) {
		if !agent.Shared {
			addAuto("agent", agent.ID, agent.Name, via)
		}
		agentLabel := agent.Name
		if strings.TrimSpace(agentLabel) == "" {
			agentLabel = agent.ID
		}
		depVia := fmt.Sprintf("From role \"%s\"", agentLabel)
		for _, ruleID := range agent.Rules {
			item, exists := r.Rule(ruleID)
			if !exists || item.Shared || (item.ProjectID != "" && item.ProjectID != agent.ProjectID) {
				continue
			}
			addAuto("rule", item.ID, item.Name, depVia)
		}
		for _, skillID := range agent.Skills {
			item, exists := r.Skill(skillID)
			if !exists || item.Shared || (item.ProjectID != "" && item.ProjectID != agent.ProjectID) {
				continue
			}
			addAuto("skill", item.ID, item.Name, depVia)
		}
	}

	seenRef := map[string]bool{}
	for _, raw := range job.References {
		ref := domain.AssistantReference{Type: strings.TrimSpace(raw.Type), ID: strings.TrimSpace(raw.ID)}
		key := ref.Type + "\x00" + ref.ID
		if seenRef[key] {
			continue
		}
		seenRef[key] = true
		if ref.Type != "agent" && ref.Type != "skill" && ref.Type != "sop" {
			out.Blockers = append(out.Blockers, domain.SharedSchedulePublishBlocker{
				Type:    ref.Type,
				ID:      ref.ID,
				Message: fmt.Sprintf("%s/%s cannot be shared with an AI schedule (only roles, skills, and LOOPs are supported)", ref.Type, ref.ID),
			})
			continue
		}
		canonical, shared, found := r.sharedScheduleReference(ref)
		if ref.ID == "" || !found {
			out.Blockers = append(out.Blockers, domain.SharedSchedulePublishBlocker{
				Type:    ref.Type,
				ID:      ref.ID,
				Message: fmt.Sprintf("%s/%s does not exist", ref.Type, ref.ID),
			})
			continue
		}
		if !shared && canonical.ProjectID != projectID {
			out.Blockers = append(out.Blockers, domain.SharedSchedulePublishBlocker{
				Type:    ref.Type,
				ID:      ref.ID,
				Name:    canonical.Name,
				Message: fmt.Sprintf("%s \"%s\" does not belong to the current project and has not been shared", ref.Type, canonical.Name),
			})
			continue
		}
		switch ref.Type {
		case "skill":
			if shared {
				addAlready("skill", canonical.ID, canonical.Name)
			} else {
				addAuto("skill", canonical.ID, canonical.Name, "Directly referenced")
			}
		case "agent":
			if shared {
				addAlready("agent", canonical.ID, canonical.Name)
			} else if ag, ok := r.Agent(canonical.ID); ok {
				collectPrivateAgent(ag, "Directly referenced")
			}
		case "sop":
			wf, ok := r.Workflow(canonical.ID)
			if !ok {
				continue
			}
			if shared && canonical.ProjectID != projectID {
				addAlready("sop", canonical.ID, canonical.Name)
				continue
			}
			wfLabel := wf.Name
			if strings.TrimSpace(wfLabel) == "" {
				wfLabel = wf.ID
			}
			if !shared && !wf.Generic {
				candidate := wf
				candidate.Shared = true
				if err := r.ValidateWorkflowSharing(candidate); err != nil {
					msg := fmt.Sprintf("LOOP \"%s\" cannot be shared: %s", wfLabel, err.Error())
					blocker := domain.SharedSchedulePublishBlocker{Type: "sandbox", ID: wf.SandboxProfileID, Message: msg}
					if strings.TrimSpace(wf.SandboxProfileID) != "" {
						if profile, exists := r.Sandbox(wf.SandboxProfileID); exists {
							blocker.Name = profile.Name
							if !profile.Shared {
								blocker.Message = fmt.Sprintf("The sandbox \"%[2]s\" bound to LOOP \"%[1]s\" has not been shared (a shared LOOP can only use shared sandboxes; share the sandbox first or enable automatic sandbox selection)", wfLabel, profile.Name)
							}
						}
					}
					out.Blockers = append(out.Blockers, blocker)
				}
				addAuto("sop", wf.ID, wf.Name, "Directly referenced")
			} else {
				addAlready("sop", wf.ID, wf.Name)
			}
			if !wf.Generic && strings.TrimSpace(wf.ProjectID) != "" {
				wfOwner := strings.TrimSpace(wf.ProjectID)
				agentSeen := map[string]bool{}
				for _, node := range wf.Nodes {
					if node.Type != "agent" {
						continue
					}
					agentID := strings.TrimSpace(node.AgentID)
					if agentID == "" || domain.IsPreviewBuildAgent(agentID) || agentSeen[agentID] {
						continue
					}
					agentSeen[agentID] = true
					ag, exists := r.Agent(agentID)
					if !exists {
						out.Blockers = append(out.Blockers, domain.SharedSchedulePublishBlocker{
							Type:    "agent",
							ID:      agentID,
							Message: fmt.Sprintf("The role \"%[2]s\" referenced by LOOP \"%[1]s\" does not exist", wfLabel, agentID),
						})
						continue
					}
					owner := strings.TrimSpace(ag.ProjectID)
					if owner == "" || (owner != wfOwner && !ag.Shared) {
						out.Blockers = append(out.Blockers, domain.SharedSchedulePublishBlocker{
							Type:    "agent",
							ID:      ag.ID,
							Name:    ag.Name,
							Message: fmt.Sprintf("The role \"%[2]s\" referenced by LOOP \"%[1]s\" does not belong to the current project and has not been shared", wfLabel, ag.Name),
						})
						continue
					}
					if !ag.Shared {
						collectPrivateAgent(ag, fmt.Sprintf("From LOOP \"%s\"", wfLabel))
					}
				}
			}
		}
	}
	out.CanPublish = len(out.Blockers) == 0
	return out, nil
}
