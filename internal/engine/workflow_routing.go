package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

// routingRoleFingerprint includes the role's executable definition, not just
// its declared outputs: verification commands and prompts can write them too.
// Version and update time alone are not evidence of a content change.
func routingRoleFingerprint(role domain.AgentDefinition) string {
	role.Description = "" // Display-only; the taskbook uses the role name and prompt.
	return legacyRoutingRoleFingerprint(role)
}

func legacyRoutingRoleFingerprint(role domain.AgentDefinition) string {
	role.Version, role.UpdatedAt = 0, time.Time{}
	payload, err := json.Marshal(role)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(payload))
}

// Accept the original fingerprint for snapshots created before descriptions
// were excluded, provided the stored configuration still matches it exactly.
func matchesRoutingRoleFingerprint(role domain.AgentDefinition, expected string) bool {
	return routingRoleFingerprint(role) == expected || legacyRoutingRoleFingerprint(role) == expected
}

func captureRoutingRoleFingerprints(st *repo.Store, wf domain.WorkflowDefinition) map[string]string {
	sources := frozenArtifactContractSources(wf)
	if len(sources) == 0 {
		return nil
	}
	fingerprints := map[string]string{}
	for _, node := range wf.Nodes {
		if node.Type != "agent" || !sources[node.ID] {
			continue
		}
		if role, ok := workflowAgent(st, wf, node.AgentID); ok {
			fingerprints[node.ID] = routingRoleFingerprint(role)
		}
	}
	return fingerprints
}

func missingRoutingRoleFingerprint(nodeID string) error {
	return fmt.Errorf("Node \"%s\" has no saved configuration for the original routing role, so it cannot be safely rerun; create a new Run", nodeID)
}

func (e *Engine) checkedRoutingRole(wf domain.WorkflowDefinition, node domain.WorkflowNode, expected string) (domain.AgentDefinition, error) {
	role, ok := workflowAgent(e.repo, wf, node.AgentID)
	if !ok || !matchesRoutingRoleFingerprint(role, expected) {
		return domain.AgentDefinition{}, fmt.Errorf("The routing role configuration of node \"%s\" has changed or is unavailable; restore the original role configuration, or create a new Run", node.ID)
	}
	return role, nil
}

// Check the replay entry synchronously. Resetting descendants does not mean
// they will run: only the new routing decision establishes that.
func (e *Engine) guardRoutingRoleDrift(r domain.Run, nodeID string) error {
	wf := r.WorkflowSnapshot
	if !frozenArtifactContractSources(wf)[nodeID] {
		return nil
	}
	for _, node := range wf.Nodes {
		if node.ID != nodeID || node.Type != "agent" {
			continue
		}
		if expected := wf.RoutingRoleFingerprints[nodeID]; expected != "" {
			_, err := e.checkedRoutingRole(wf, node, expected)
			return err
		}
		if nr := r.Nodes[nodeID]; nr != nil && nr.Attempt > 0 {
			return missingRoutingRoleFingerprint(nodeID)
		}
	}
	return nil
}

// Mark only explicit resets of previously attempted legacy routers. Normal
// pause recovery and retry within the first execution are not replay requests.
func markLegacyRoutingReplays(r *domain.Run, reset map[string]bool) {
	wf := r.WorkflowSnapshot
	sources := frozenArtifactContractSources(wf)
	for _, node := range wf.Nodes {
		if node.Type == "agent" && reset[node.ID] && sources[node.ID] && wf.RoutingRoleFingerprints[node.ID] == "" {
			if nr := r.Nodes[node.ID]; nr != nil && nr.Attempt > 0 {
				nr.LegacyRoutingReplay = true
			}
		}
	}
}

func routeLabels(wf domain.WorkflowDefinition, nodeID string) []string {
	labels := map[string]bool{}
	for _, edge := range wf.Edges {
		if edge.Source == nodeID && edge.Condition != nil && edge.Condition.Type == "route" {
			for _, value := range edge.Condition.Values {
				labels[value] = true
			}
		}
	}
	values := make([]string, 0, len(labels))
	for value := range labels {
		values = append(values, value)
	}
	sort.Strings(values)
	return values
}

// missingRouteDecision identifies an inconsistent frozen graph without
// treating sources that are still executing or waiting for approval as errors.
func missingRouteDecision(wf domain.WorkflowDefinition, run domain.Run) string {
	for _, edge := range wf.Edges {
		if edge.Condition == nil {
			continue
		}
		if node := run.Nodes[edge.Source]; node != nil && node.Status == "succeeded" && node.RouteDecision == nil {
			return edge.Source
		}
	}
	return ""
}

func missingRouteDecisionMessage(nodeID string) string {
	return fmt.Sprintf("Node \"%s\" succeeded but has no routing decision; rerun from this node", nodeID)
}

// Prefixed namespaces keep numeric IDs distinct from index fallbacks.
func routeEdgeKey(edge domain.WorkflowEdge, index int) string {
	if edge.ID != "" {
		return "id:" + edge.ID
	}
	return "index:" + strconv.Itoa(index)
}

func routeEdgeSelected(decision *domain.RouteDecision, edge domain.WorkflowEdge, index int) bool {
	if decision.EdgeKeyVersion == 0 {
		return decision.SelectedEdges[strconv.Itoa(index)]
	}
	return decision.SelectedEdges[routeEdgeKey(edge, index)]
}

// routingArtifactsForNode returns only artifacts produced by this node's
// current attempt. Approval-time reconstruction must not inspect an upstream
// artifact with the same name.
func routingArtifactsForNode(run domain.Run, nodeID string) []domain.Artifact {
	nr := run.Nodes[nodeID]
	if nr == nil {
		return nil
	}
	artifacts := make([]domain.Artifact, 0)
	for _, artifact := range run.Artifacts {
		if artifact.NodeID == nodeID && artifact.Attempt == nr.Attempt {
			artifacts = append(artifacts, artifact)
		}
	}
	return artifacts
}

func routingArtifactNames(wf domain.WorkflowDefinition, nodeID string) map[string]bool {
	names := map[string]bool{}
	for _, edge := range wf.Edges {
		if edge.Source == nodeID && edge.Condition != nil && edge.Condition.Type == "artifact" {
			names[edge.Condition.Artifact] = true
		}
	}
	return names
}

// Route on the contents of the selected artifact contracts, even when the
// collector has archived their bodies as blobs. Keep the original artifacts
// untouched so run persistence can retain blob references.
func (e *Engine) decideNodeRoute(ctx context.Context, runID string, wf domain.WorkflowDefinition, node domain.WorkflowNode, route domain.RouteValues, artifacts []domain.Artifact) (*domain.RouteDecision, error) {
	refs := routingArtifactNames(wf, node.ID)
	if len(refs) == 0 {
		return decideRoute(wf, node, route, nil)
	}
	routingArtifacts := make([]domain.Artifact, 0, len(refs))
	for _, artifact := range artifacts {
		if !refs[artifact.Name] {
			continue
		}
		if artifact.BlobID != "" && artifact.Content == "" {
			_, body, err := e.repo.OpenArtifactBlob(ctx, runID, artifact.BlobID)
			if err != nil {
				return nil, fmt.Errorf("%w: failed to read routing artifact %s: %w", errArtifactTransfer, artifact.Name, err)
			}
			content, err := readWorkspaceOutput(body)
			_ = body.Close()
			if err != nil {
				return nil, fmt.Errorf("%w: failed to read routing artifact %s: %w", errArtifactTransfer, artifact.Name, err)
			}
			artifact.Content = string(content)
		}
		routingArtifacts = append(routingArtifacts, artifact)
	}
	return decideRoute(wf, node, route, routingArtifacts)
}

func decideRoute(wf domain.WorkflowDefinition, node domain.WorkflowNode, route domain.RouteValues, artifacts []domain.Artifact) (*domain.RouteDecision, error) {
	labels := routeLabels(wf, node.ID)
	allowed := map[string]bool{}
	for _, label := range labels {
		allowed[label] = true
	}
	for _, value := range route {
		if len(labels) > 0 && !allowed[value] {
			return nil, fmt.Errorf("Node %s has an invalid route value: allowed values %v, submitted %v", node.ID, labels, route)
		}
	}
	decision := &domain.RouteDecision{Values: route, SelectedEdges: map[string]bool{}, EdgeKeyVersion: 1}
	hasConditions, matched := false, false
	for i, edge := range wf.Edges {
		if edge.Source != node.ID || edge.Condition == nil {
			continue
		}
		hasConditions = true
		condition := edge.Condition
		selected := false
		switch condition.Type {
		case "route":
			for _, value := range route {
				for _, option := range condition.Values {
					if value == option {
						selected = true
					}
				}
			}
		case "artifact":
			for _, artifact := range artifacts {
				if artifact.Name != condition.Artifact {
					continue
				}
				var value any
				if err := json.Unmarshal([]byte(artifact.Content), &value); err != nil {
					return nil, fmt.Errorf("Artifact %s is not valid JSON: %w", condition.Artifact, err)
				}
				value, found := jsonPointer(value, condition.Pointer)
				var expected any
				if err := json.Unmarshal(condition.Equals, &expected); err != nil {
					return nil, fmt.Errorf("Invalid condition value: %w", err)
				}
				if found && jsonEqual(value, expected) {
					selected = true
				}
			}
		default:
			return nil, fmt.Errorf("Unsupported condition type %q", condition.Type)
		}
		decision.SelectedEdges[routeEdgeKey(edge, i)] = selected
		matched = matched || selected
	}
	if !hasConditions {
		return nil, nil
	}
	if !matched && node.DefaultTarget != "" {
		for i, edge := range wf.Edges {
			if edge.Source == node.ID && edge.Target == node.DefaultTarget {
				decision.SelectedEdges[routeEdgeKey(edge, i)] = true
				matched = true
			}
		}
	}
	if !matched {
		return nil, fmt.Errorf("Node %s has no matching condition and no default branch; allowed routes %v, submitted %v", node.ID, labels, route)
	}
	return decision, nil
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

func jsonPointer(value any, pointer string) (any, bool) {
	if pointer == "" {
		return value, true
	}
	if !strings.HasPrefix(pointer, "/") {
		return nil, false
	}
	for _, part := range strings.Split(pointer[1:], "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		switch v := value.(type) {
		case map[string]any:
			var ok bool
			value, ok = v[part]
			if !ok {
				return nil, false
			}
		case []any:
			i, err := strconv.Atoi(part)
			if err != nil || i < 0 || i >= len(v) {
				return nil, false
			}
			value = v[i]
		default:
			return nil, false
		}
	}
	return value, true
}

// nodeReadiness waits for all incoming decisions before deciding whether to skip.
func nodeReadiness(wf domain.WorkflowDefinition, run domain.Run, node domain.WorkflowNode) (ready, skip bool, reason string) {
	incoming, selected, skipped := 0, 0, 0
	var reasons []string
	for i, edge := range wf.Edges {
		if edge.Target != node.ID {
			continue
		}
		incoming++
		up := run.Nodes[edge.Source]
		if up == nil {
			return false, false, ""
		}
		switch up.Status {
		case "skipped":
			skipped++
			reason := edge.Source + " was skipped"
			if up.SkipReason != "" {
				reason += " (" + up.SkipReason + ")"
			}
			reasons = append(reasons, reason)
		case "succeeded":
			conditional := edge.Condition != nil
			for _, source := range wf.Nodes {
				if source.ID == edge.Source && source.DefaultTarget == edge.Target {
					conditional = true
					break
				}
			}
			if conditional {
				if up.RouteDecision == nil {
					return false, false, ""
				}
				if !routeEdgeSelected(up.RouteDecision, edge, i) {
					skipped++
					if edge.Condition != nil && edge.Condition.Type == "artifact" {
						reasons = append(reasons, fmt.Sprintf("%s artifact %s field %s did not match condition %s", edge.Source, edge.Condition.Artifact, edge.Condition.Pointer, edge.Condition.Equals))
					} else if edge.Condition == nil {
						reasons = append(reasons, fmt.Sprintf("%s matched another condition; default branch not selected", edge.Source))
					} else {
						reasons = append(reasons, fmt.Sprintf("%s route %v did not select this branch", edge.Source, up.RouteDecision.Values))
					}
					continue
				}
			}
			selected++
		default:
			return false, false, ""
		}
	}
	if incoming == 0 {
		return true, false, ""
	}
	if node.JoinRule == "none_failed_min_one_success" && selected > 0 {
		return true, false, ""
	}
	if skipped == 0 {
		return true, false, ""
	}
	return false, true, strings.Join(reasons, "; ")
}

func validateJoinRule(node domain.WorkflowNode) error {
	if node.JoinRule != "" && node.JoinRule != "all_success" && node.JoinRule != "none_failed_min_one_success" {
		return fmt.Errorf("node %s has invalid joinRule %q", node.ID, node.JoinRule)
	}
	return nil
}

func validateRouting(wf domain.WorkflowDefinition) error {
	return validateRoutingWithArtifacts(wf, nil)
}

// roleArtifactResolver returns the role whose artifact contracts an agent step
// inherits. key identifies the resolved role: steps (and LOOPs, when the
// resolver is shared) with the same key share one index of its contracts, and
// load (which may read the store) runs only for the first of them.
type roleArtifactResolver func(wf domain.WorkflowDefinition, node domain.WorkflowNode) (key string, load func() ([]domain.ArtifactContract, bool))

// artifactIndex is the outcome of mergeArtifactContracts over one contract
// list: the final contract name per merge key, and the keys per name.
type artifactIndex struct {
	final  map[string]string
	byName map[string][]string
}

func newArtifactIndex(contracts []domain.ArtifactContract) *artifactIndex {
	idx := &artifactIndex{final: make(map[string]string, len(contracts)), byName: map[string][]string{}}
	for _, contract := range contracts {
		key := artifactMergeKey(contract)
		if _, exists := idx.final[key]; !exists {
			idx.byName[contract.Name] = append(idx.byName[contract.Name], key)
		} else if prev := idx.final[key]; prev != contract.Name {
			idx.byName[prev] = slices.DeleteFunc(idx.byName[prev], func(k string) bool { return k == key })
			if len(idx.byName[prev]) == 0 {
				delete(idx.byName, prev)
			}
			idx.byName[contract.Name] = append(idx.byName[contract.Name], key)
		}
		idx.final[key] = contract.Name
	}
	return idx
}

// artifactMergeKey is the key mergeArtifactContracts merges contracts by.
func artifactMergeKey(contract domain.ArtifactContract) string {
	if key := strings.TrimSpace(contract.Name); key != "" {
		return key
	}
	return strings.TrimSpace(contract.Path)
}

// artifactDeclared reports whether mergeArtifactContracts(role, node) holds a
// contract named name, without building the merged list.
func artifactDeclared(role, node *artifactIndex, name string) bool {
	if len(node.byName[name]) > 0 {
		return true
	}
	if role == nil {
		return false
	}
	for _, key := range role.byName[name] {
		if _, refined := node.final[key]; !refined {
			return true
		}
	}
	return false
}

// artifactAvailable lists the trimmed names of the merged contracts, sorted
// and without duplicates, for the error message.
func artifactAvailable(role, node *artifactIndex) []string {
	set := map[string]bool{}
	for _, name := range node.final {
		set[strings.TrimSpace(name)] = true
	}
	if role != nil {
		for key, name := range role.final {
			if _, refined := node.final[key]; !refined {
				set[strings.TrimSpace(name)] = true
			}
		}
	}
	delete(set, "")
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// sourceArtifacts holds the artifact indexes of one routing source step: its
// own contracts and its role's (nil without a role).
type sourceArtifacts struct {
	node *artifactIndex
	role *artifactIndex
}

// undeclaredArtifactMaxNames and undeclaredArtifactMaxRunes bound the
// undeclared-artifact error: it lists at most that many names, each and the
// quoted IDs cut to that many characters, so its size does not grow with the
// role's contracts (an import keeps one such error per LOOP).
const (
	undeclaredArtifactMaxNames = 20
	undeclaredArtifactMaxRunes = 80
)

func undeclaredArtifactError(edgeID, artifact, nodeID string, available []string) error {
	edgeID = truncateRunes(edgeID, undeclaredArtifactMaxRunes)
	artifact = truncateRunes(artifact, undeclaredArtifactMaxRunes)
	nodeID = truncateRunes(nodeID, undeclaredArtifactMaxRunes)
	if len(available) == 0 {
		return fmt.Errorf("edge %s references undeclared artifact %q (node %s declares no artifacts)", edgeID, artifact, nodeID)
	}
	shown := available
	if len(shown) > undeclaredArtifactMaxNames {
		shown = shown[:undeclaredArtifactMaxNames]
	}
	names := make([]string, len(shown))
	for i, name := range shown {
		names[i] = truncateRunes(name, undeclaredArtifactMaxRunes)
	}
	list := strings.Join(names, ", ")
	if more := len(available) - len(shown); more > 0 {
		list += fmt.Sprintf(", and %d more", more)
	}
	return fmt.Errorf("edge %s references undeclared artifact %q (node %s declares: %s)", edgeID, artifact, nodeID, list)
}

// truncateRunes cuts s to at most n characters, marking a cut with "…". It
// reads at most n characters of s and returns a copy, never s's tail.
func truncateRunes(s string, n int) string {
	count := 0
	for i := range s {
		if count == n {
			return strings.Clone(s[:i]) + "…"
		}
		count++
	}
	return s
}

// routingArtifactIndex caches the role artifact indexes of a routing check.
// One instance may serve the LOOPs of a bundle import so that a role used by
// many steps or LOOPs is resolved and indexed once.
type routingArtifactIndex struct {
	resolve roleArtifactResolver
	roles   map[string]*artifactIndex
}

func (r *routingArtifactIndex) role(wf domain.WorkflowDefinition, node domain.WorkflowNode) *artifactIndex {
	if r == nil || r.resolve == nil || node.Type != "agent" {
		return nil
	}
	key, load := r.resolve(wf, node)
	if idx, cached := r.roles[key]; cached {
		return idx // nil when the role was not found
	}
	var idx *artifactIndex
	if contracts, ok := load(); ok {
		idx = newArtifactIndex(contracts)
	}
	if r.roles == nil {
		r.roles = map[string]*artifactIndex{}
	}
	r.roles[key] = idx
	return idx
}

// validateRoutingWithArtifacts validates edge conditions against the same
// effective artifact contract used during execution. The resolver is supplied
// by save-time callers so role contracts (including shared/generic roles) can
// be resolved without coupling the static workflow validator to a Store.
func validateRoutingWithArtifacts(wf domain.WorkflowDefinition, idx *routingArtifactIndex) error {
	nodes := map[string]domain.WorkflowNode{}
	for _, node := range wf.Nodes {
		nodes[node.ID] = node
		if err := validateJoinRule(node); err != nil {
			return err
		}
	}
	// A source's routing decisions must identify each outgoing edge uniquely.
	routingSources := map[string]bool{}
	for _, edge := range wf.Edges {
		if edge.Condition != nil {
			routingSources[edge.Source] = true
		}
	}
	edgeIDs := map[string]map[string]bool{}
	for _, edge := range wf.Edges {
		if !routingSources[edge.Source] || edge.ID == "" {
			continue
		}
		if edgeIDs[edge.Source] == nil {
			edgeIDs[edge.Source] = map[string]bool{}
		}
		if edgeIDs[edge.Source][edge.ID] {
			return fmt.Errorf("node %s has duplicate routing edge id %q", edge.Source, edge.ID)
		}
		edgeIDs[edge.Source][edge.ID] = true
	}
	labels := map[string]map[string]bool{}
	conditions := map[string]bool{}
	defaults := map[string]bool{}
	nodeArtifacts := map[string]sourceArtifacts{}
	for _, edge := range wf.Edges {
		source := nodes[edge.Source]
		if source.DefaultTarget != "" && source.DefaultTarget == edge.Target {
			if edge.Condition != nil {
				return fmt.Errorf("default edge %s must be unconditional", edge.ID)
			}
			defaults[edge.Source] = true
		}
		if edge.Condition == nil {
			continue
		}
		if edge.When != "" && edge.When != "success" {
			return fmt.Errorf("edge %s condition requires success", edge.ID)
		}
		conditions[edge.Source] = true
		if source.Type != "agent" && source.Type != "script" && source.Type != "command" {
			return fmt.Errorf("node %s cannot evaluate conditional edges", source.ID)
		}
		c := edge.Condition
		switch c.Type {
		case "route":
			if source.Type != "agent" && source.Type != "script" && source.Type != "command" {
				return fmt.Errorf("node %s cannot produce route labels", source.ID)
			}
			if source.Type != "agent" && source.ExecutionScope == domain.ExecutionScopeRepositories {
				return fmt.Errorf("node %s route is ambiguous for repository-scoped scripts", source.ID)
			}
			if len(c.Values) == 0 {
				return fmt.Errorf("edge %s has no route labels", edge.ID)
			}
			if labels[edge.Source] == nil {
				labels[edge.Source] = map[string]bool{}
			}
			for _, label := range c.Values {
				if strings.TrimSpace(label) == "" || labels[edge.Source][label] {
					return fmt.Errorf("node %s has empty or duplicate route label %q", edge.Source, label)
				}
				labels[edge.Source][label] = true
			}
		case "artifact":
			// The source's own contracts are indexed once per source step and
			// its role's contracts once per role (shared across the LOOPs of
			// one check), never once per edge or per step: a role may declare
			// many artifacts and many steps may use it.
			// The role is looked up once per source step too: resolving it
			// trims and compares the step's raw role ID.
			sourceIdx, seen := nodeArtifacts[source.ID]
			if !seen {
				sourceIdx = sourceArtifacts{node: newArtifactIndex(source.ArtifactOutputs), role: idx.role(wf, source)}
				nodeArtifacts[source.ID] = sourceIdx
			}
			if !artifactDeclared(sourceIdx.role, sourceIdx.node, c.Artifact) {
				return undeclaredArtifactError(edge.ID, c.Artifact, source.ID, artifactAvailable(sourceIdx.role, sourceIdx.node))
			}
			if source.ExecutionScope == domain.ExecutionScopeRepositories {
				return fmt.Errorf("edge %s artifact condition is ambiguous for repository-scoped outputs", edge.ID)
			}
			if c.Pointer != "" && !strings.HasPrefix(c.Pointer, "/") {
				return fmt.Errorf("edge %s has invalid JSON pointer", edge.ID)
			}
			var v any
			if len(c.Equals) == 0 || json.Unmarshal(c.Equals, &v) != nil {
				return fmt.Errorf("edge %s has invalid comparison value", edge.ID)
			}
			switch v.(type) {
			case nil, bool, float64, string:
			default:
				return fmt.Errorf("edge %s comparison must be a JSON scalar", edge.ID)
			}
		default:
			return fmt.Errorf("edge %s has invalid condition type %q", edge.ID, c.Type)
		}
	}
	for _, node := range wf.Nodes {
		if node.DefaultTarget != "" && (!defaults[node.ID] || !conditions[node.ID]) {
			return fmt.Errorf("node %s has invalid defaultTarget", node.ID)
		}
	}
	return nil
}

// WorkflowRoutingWarnings points out joins that will themselves be skipped
// when one of their conditional branches is not selected.
func WorkflowRoutingWarnings(wf domain.WorkflowDefinition) []string {
	adj := map[string][]string{}
	incoming := map[string]int{}
	for _, edge := range wf.Edges {
		adj[edge.Source] = append(adj[edge.Source], edge.Target)
		incoming[edge.Target]++
	}
	branched := map[string]bool{}
	var walk func(string)
	walk = func(id string) {
		if branched[id] {
			return
		}
		branched[id] = true
		for _, next := range adj[id] {
			walk(next)
		}
	}
	for _, edge := range wf.Edges {
		source := nodesByID(wf)[edge.Source]
		if edge.Condition != nil || (source.DefaultTarget != "" && source.DefaultTarget == edge.Target) {
			walk(edge.Target)
		}
	}
	var warnings []string
	for _, node := range wf.Nodes {
		if branched[node.ID] && incoming[node.ID] > 1 && (node.JoinRule == "" || node.JoinRule == "all_success") {
			warnings = append(warnings, fmt.Sprintf("Node %s is a join point of conditional branches; all_success will skip this node when an upstream node is skipped", node.ID))
		}
	}
	return warnings
}

func nodesByID(wf domain.WorkflowDefinition) map[string]domain.WorkflowNode {
	byID := make(map[string]domain.WorkflowNode, len(wf.Nodes))
	for _, node := range wf.Nodes {
		byID[node.ID] = node
	}
	return byID
}

// ValidateWorkflowRouting checks routing configuration at both save and run time.
func ValidateWorkflowRouting(wf domain.WorkflowDefinition) error { return validateRouting(wf) }

// ValidateWorkflowRoutingWithStore resolves agent roles before checking
// artifact conditions. This is the save-time validator used by HTTP handlers.
func ValidateWorkflowRoutingWithStore(st *repo.Store, wf domain.WorkflowDefinition) error {
	return NewRoutingArtifactCheck(st, nil).Validate(wf)
}

// ValidateWorkflowRoutingWithAgents is ValidateWorkflowRoutingWithStore for a
// LOOP whose roles may not be stored yet (a bundle import): roles in pending
// are used before the stored ones.
func ValidateWorkflowRoutingWithAgents(st *repo.Store, wf domain.WorkflowDefinition, pending map[string]domain.AgentDefinition) error {
	return NewRoutingArtifactCheck(st, pending).Validate(wf)
}

// RoutingArtifactCheck is the routing check of ValidateWorkflowRoutingWithAgents
// for many LOOPs at once (a bundle import): each role's artifact contracts are
// resolved and indexed once for all the LOOPs and steps that use it, so time
// and memory grow with the size of the bundle, not with steps times artifacts.
type RoutingArtifactCheck struct {
	idx routingArtifactIndex
}

// NewRoutingArtifactCheck prepares a routing check that uses the roles in
// pending before the stored ones. pending must not change while it is used.
func NewRoutingArtifactCheck(st *repo.Store, pending map[string]domain.AgentDefinition) *RoutingArtifactCheck {
	return &RoutingArtifactCheck{idx: routingArtifactIndex{resolve: func(wf domain.WorkflowDefinition, node domain.WorkflowNode) (string, func() ([]domain.ArtifactContract, bool)) {
		if role, ok := pending[node.AgentID]; ok {
			return "pending\x00" + node.AgentID, func() ([]domain.ArtifactContract, bool) { return role.ArtifactOutputs, true }
		}
		// workflowAgent depends on the LOOP only for generic and baseline
		// LOOPs and preview-build roles; otherwise on the project.
		key := "project\x00" + wf.ProjectID + "\x00" + node.AgentID
		if wf.Generic || wf.ID == BaselineAlignWorkflowID || domain.IsPreviewBuildAgent(node.AgentID) {
			key = "workflow\x00" + wf.ID + "\x00" + node.AgentID
		}
		return key, func() ([]domain.ArtifactContract, bool) {
			role, ok := workflowAgent(st, wf, node.AgentID)
			return role.ArtifactOutputs, ok
		}
	}}}
}

// Validate checks the routing of one LOOP.
func (c *RoutingArtifactCheck) Validate(wf domain.WorkflowDefinition) error {
	return validateRoutingWithArtifacts(wf, &c.idx)
}

// NormalizeWorkflowRoutingEdgeIDs assigns deterministic IDs to legacy edges
// that lack one, and disambiguates duplicate IDs within a routing source.
// Existing unique IDs are preserved verbatim.
func NormalizeWorkflowRoutingEdgeIDs(wf *domain.WorkflowDefinition) {
	if wf == nil {
		return
	}
	used := map[string]bool{}
	for _, edge := range wf.Edges {
		if edge.ID != "" {
			used[edge.Source+"\x00"+edge.ID] = true
		}
	}
	counts := map[string]int{}
	for i := range wf.Edges {
		edge := &wf.Edges[i]
		key := edge.Source + "\x00" + edge.ID
		if edge.ID != "" && counts[key] == 0 {
			counts[key] = 1
			continue
		}
		base := "edge-" + edge.Source + "-" + strconv.Itoa(i+1)
		candidate := base
		for n := 2; used[edge.Source+"\x00"+candidate]; n++ {
			candidate = base + "-" + strconv.Itoa(n)
		}
		edge.ID = candidate
		used[edge.Source+"\x00"+candidate] = true
		counts[edge.Source+"\x00"+candidate] = 1
	}
}

func propagateSkipped(wf domain.WorkflowDefinition, run *domain.Run) bool {
	changed := false
	for {
		pass := false
		for _, node := range wf.Nodes {
			nr := run.Nodes[node.ID]
			if nr == nil || nr.Status != "pending" {
				continue
			}
			_, skip, reason := nodeReadiness(wf, *run, node)
			if !skip {
				continue
			}
			nr.Status, nr.SkipReason, nr.FinishedAt = "skipped", reason, time.Now().UTC()
			pass, changed = true, true
		}
		if !pass {
			break
		}
	}
	return changed
}

// outgoingEdges returns the edges leaving nodeID together with their index in
// wf.Edges, which legacy route decisions use as keys.
func outgoingEdges(wf domain.WorkflowDefinition, nodeID string) ([]domain.WorkflowEdge, []int) {
	var edges []domain.WorkflowEdge
	var indexes []int
	for i, edge := range wf.Edges {
		if edge.Source == nodeID {
			edges = append(edges, edge)
			indexes = append(indexes, i)
		}
	}
	return edges, indexes
}

// equivalentRouteEdge is the owner-approved test for "the same edge" across
// two LOOP versions: same non-empty ID, source, target and trigger, and the
// same condition including its artifact, JSON pointer and expected value.
func equivalentRouteEdge(a, b domain.WorkflowEdge) bool {
	if a.ID == "" || a.ID != b.ID || a.Source != b.Source || a.Target != b.Target || a.When != b.When {
		return false
	}
	if (a.Condition == nil) != (b.Condition == nil) {
		return false
	}
	if a.Condition == nil {
		return true
	}
	x, y := a.Condition, b.Condition
	return x.Type == y.Type && slices.Equal(x.Values, y.Values) && x.Artifact == y.Artifact && x.Pointer == y.Pointer && jsonRawEqual(x.Equals, y.Equals)
}

// jsonRawEqual compares two condition values by meaning, so formatting-only
// differences ("true" vs " true") do not count as a changed edge.
func jsonRawEqual(a, b json.RawMessage) bool {
	if len(bytes.TrimSpace(a)) == 0 || len(bytes.TrimSpace(b)) == 0 {
		return len(bytes.TrimSpace(a)) == len(bytes.TrimSpace(b))
	}
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return bytes.Equal(a, b)
	}
	return jsonEqual(x, y)
}

// equivalentRoutingNode reports whether the fields that produce or interpret
// a route decision are unchanged. DefaultTarget is included because it turns
// a plain edge into the fallback branch of the decision.
func equivalentRoutingNode(a, b domain.WorkflowNode) bool {
	a, b = normalizedRoutingNode(a), normalizedRoutingNode(b)
	return a.ID == b.ID && a.Type == b.Type && a.AgentID == b.AgentID && a.ExecutorID == b.ExecutorID &&
		a.Script == b.Script && a.ScriptLanguage == b.ScriptLanguage && a.NodePrompt == b.NodePrompt &&
		a.TaskPrompt == b.TaskPrompt && a.Command == b.Command && a.SOPWorkflowID == b.SOPWorkflowID &&
		a.DefaultTarget == b.DefaultTarget
}

// normalizedRoutingNode applies the defaults the catalog fills in on save
// (legacy command nodes become shell scripts), so a frozen snapshot taken
// before that normalisation still compares equal to the stored latest.
func normalizedRoutingNode(node domain.WorkflowNode) domain.WorkflowNode {
	if node.Type == "command" {
		node.Type = "script"
		if strings.TrimSpace(node.Script) == "" {
			node.Script = node.Command
		}
	}
	if node.Type == "script" {
		if strings.TrimSpace(node.ScriptLanguage) == "" {
			node.ScriptLanguage = "shell"
		}
		node.Command = ""
	}
	return node
}

// remapRouteDecision carries nodeID's committed decision from the frozen
// graph to latest when the routing node and every edge leaving it are
// equivalent one-to-one. It returns nil when the decision cannot be carried
// over and the node has to run again (a rewind). The returned decision always
// uses ID keys, so a legacy index-keyed decision survives reordered edges.
func remapRouteDecision(frozen, latest domain.WorkflowDefinition, nodeID string, decision *domain.RouteDecision) *domain.RouteDecision {
	if decision == nil {
		return nil
	}
	before, ok := workflowNodeByID(frozen, nodeID)
	if !ok {
		return nil
	}
	after, ok := workflowNodeByID(latest, nodeID)
	if !ok || !equivalentRoutingNode(before, after) {
		return nil
	}
	oldEdges, oldIndexes := outgoingEdges(frozen, nodeID)
	newEdges, _ := outgoingEdges(latest, nodeID)
	if len(oldEdges) != len(newEdges) {
		return nil
	}
	byID := make(map[string]domain.WorkflowEdge, len(newEdges))
	for _, edge := range newEdges {
		if edge.ID == "" {
			return nil
		}
		if _, dup := byID[edge.ID]; dup {
			return nil
		}
		byID[edge.ID] = edge
	}
	remapped := &domain.RouteDecision{Values: append(domain.RouteValues(nil), decision.Values...), SelectedEdges: map[string]bool{}, EdgeKeyVersion: 1}
	seen := map[string]bool{}
	for i, edge := range oldEdges {
		next, ok := byID[edge.ID]
		if !ok || seen[edge.ID] || !equivalentRouteEdge(edge, next) {
			return nil
		}
		seen[edge.ID] = true
		if edge.Condition == nil && before.DefaultTarget != edge.Target {
			// Plain edges are not part of the decision.
			continue
		}
		remapped.SelectedEdges[routeEdgeKey(next, 0)] = routeEdgeSelected(decision, edge, oldIndexes[i])
	}
	return remapped
}
