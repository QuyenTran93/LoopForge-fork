package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"agentflow/internal/apperr"
	"agentflow/internal/domain"
	"agentflow/internal/locale"
)

type workflowRunnerBinding struct {
	runnerID string
	step     string
}

// graphView resolves the roles and nested LOOPs of a run graph, and the
// store lookups the runner-binding checks make for them.
type graphView struct {
	roles      func(wf domain.WorkflowDefinition, id string) (domain.AgentDefinition, bool)
	workflows  func(id string) (domain.WorkflowDefinition, bool)
	sopRoleIDs func(wf domain.WorkflowDefinition) map[string]bool
	executor   func(node domain.WorkflowNode, role domain.AgentDefinition) (domain.ExecutorDefinition, error)
	runner     func(id string) (domain.Runner, bool)
	// step is called once per visited node; a non-nil error stops the walk.
	// Nil for the stored graph of a single save or run.
	step func() error
	// lang is the language of the errors; "" keeps the Chinese copy the
	// save and run paths have always used.
	lang locale.Language
}

func (e *Engine) storedGraph() graphView {
	return graphView{
		roles: func(wf domain.WorkflowDefinition, id string) (domain.AgentDefinition, bool) {
			return workflowAgent(e.repo, wf, id)
		},
		workflows: e.repo.Workflow,
		sopRoleIDs: func(wf domain.WorkflowDefinition) map[string]bool {
			return templateSOPRoleIDs(e.repo, wf)
		},
		executor: func(node domain.WorkflowNode, role domain.AgentDefinition) (domain.ExecutorDefinition, error) {
			return resolveNodeExecutor(e.repo, node, role)
		},
		runner: e.repo.Runner,
	}
}

// text picks the copy of an error for the view's language.
func (v graphView) text(zh, en string) string {
	if v.lang == "" {
		return zh
	}
	return v.lang.Text(zh, en)
}

// ErrRunnerCheckBudget is returned by a RunnerBindingCheck whose LOOPs make
// the runner-binding checks visit more than RunnerCheckMaxSteps steps.
var ErrRunnerCheckBudget = errors.New("runner-binding check budget exceeded")

// RunnerCheckMaxSteps caps the nodes all checks of one RunnerBindingCheck
// visit together. Each LOOP's check walks its nested LOOPs again, so the
// total grows with LOOPs times nesting, not with the bundle size; the cap is
// ten times the nodes and edges a bundle may hold.
const RunnerCheckMaxSteps = 200000

// RunnerBindingCheck is the save-time runner-binding check for LOOPs saved
// together with roles and LOOPs that are not stored yet (a bundle import):
// those are used before the stored ones with the same IDs. All its checks
// share one cache of store lookups and one step budget, and stop when ctx
// ends.
type RunnerBindingCheck struct {
	e    *Engine
	view graphView
}

// NewRunnerBindingCheck prepares the checks of one import. Errors are worded
// in lang.
func (e *Engine) NewRunnerBindingCheck(ctx context.Context, lang locale.Language, roles map[string]domain.AgentDefinition, workflows map[string]domain.WorkflowDefinition) *RunnerBindingCheck {
	if lang == "" {
		lang = locale.Default()
	}
	view := cachedGraph(e.overlayGraph(roles, workflows))
	view.lang = lang
	steps := 0
	view.step = func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if steps++; steps > RunnerCheckMaxSteps {
			return ErrRunnerCheckBudget
		}
		return nil
	}
	return &RunnerBindingCheck{e: e, view: view}
}

// Validate is ValidateWorkflowRunnerBinding for wf with the planned roles and
// LOOPs in place. A context error or ErrRunnerCheckBudget means the check did
// not finish; any other error is the reason wf cannot be saved.
func (c *RunnerBindingCheck) Validate(wf domain.WorkflowDefinition) error {
	return c.e.validateWorkflowRunnerBindingIn(wf, c.view)
}

// overlayGraph is storedGraph with roles and LOOPs that are about to be
// written (a bundle import) used before the stored ones with the same IDs.
func (e *Engine) overlayGraph(roles map[string]domain.AgentDefinition, workflows map[string]domain.WorkflowDefinition) graphView {
	view := e.storedGraph()
	stored := view
	view.roles = func(wf domain.WorkflowDefinition, id string) (domain.AgentDefinition, bool) {
		if role, ok := roles[id]; ok && !domain.IsPreviewBuildAgent(id) {
			return role, true
		}
		return stored.roles(wf, id)
	}
	view.workflows = func(id string) (domain.WorkflowDefinition, bool) {
		if wf, ok := workflows[id]; ok {
			return wf, true
		}
		return stored.workflows(id)
	}
	return view
}

type graphLookup[T any] struct {
	value T
	ok    bool
}

type graphExecutor struct {
	ex  domain.ExecutorDefinition
	err error
}

// cachedGraph answers each lookup of view once. It is meant for one batch of
// checks over definitions that do not change meanwhile (one import request).
// Keys hold IDs only, never free text an import does not bound (a role's
// model or effort, LOOP tags), so a hit costs the same however long they are.
func cachedGraph(view graphView) graphView {
	type roleKey struct {
		workflow, project string
		generic           bool
		role              string
	}
	type sopRolesKey struct {
		project string
		generic bool
		source  string
	}
	type executorKey struct {
		role, roleExecutor, nodeExecutor string
		modelSet                         bool
	}
	roles := map[roleKey]graphLookup[domain.AgentDefinition]{}
	workflows := map[string]graphLookup[domain.WorkflowDefinition]{}
	sopRoles := map[sopRolesKey]map[string]bool{}
	executors := map[executorKey]graphExecutor{}
	runners := map[string]graphLookup[domain.Runner]{}
	out := view
	// A role lookup depends on the LOOP's ID, project and generic flag (a
	// template's own roles, shadowed project roles). The baseline LOOP's
	// resolve role also takes the CLI of its node, so only that role keeps
	// the uncached lookup.
	out.roles = func(wf domain.WorkflowDefinition, id string) (domain.AgentDefinition, bool) {
		if wf.ID == BaselineAlignWorkflowID && id == BaselineAlignAgentID {
			return view.roles(wf, id)
		}
		key := roleKey{wf.ID, wf.ProjectID, wf.Generic, id}
		if hit, ok := roles[key]; ok {
			return hit.value, hit.ok
		}
		role, ok := view.roles(wf, id)
		roles[key] = graphLookup[domain.AgentDefinition]{role, ok}
		return role, ok
	}
	out.workflows = func(id string) (domain.WorkflowDefinition, bool) {
		if hit, ok := workflows[id]; ok {
			return hit.value, hit.ok
		}
		wf, ok := view.workflows(id)
		workflows[id] = graphLookup[domain.WorkflowDefinition]{wf, ok}
		return wf, ok
	}
	// templateSOPRoleIDs reads the project, the generic flag and the
	// template the LOOP comes from: its own ID when generic, else its first
	// generic-source tag.
	out.sopRoleIDs = func(wf domain.WorkflowDefinition) map[string]bool {
		source := templateSource(wf)
		if len(source) > maxTemplateIDBytes {
			return nil // no stored LOOP has such an ID
		}
		key := sopRolesKey{project: wf.ProjectID, generic: wf.Generic, source: source}
		if ids, ok := sopRoles[key]; ok {
			return ids
		}
		ids := view.sopRoleIDs(wf)
		sopRoles[key] = ids
		return ids
	}
	// resolveNodeExecutor picks the executor from the role's or the node's
	// executor ID and reads the role's model only to tell whether it is set
	// (a legacy executor's model applies otherwise); a set model and effort
	// replace the executor's. The cached entry is resolved without them and
	// they are applied on each lookup.
	out.executor = func(node domain.WorkflowNode, role domain.AgentDefinition) (domain.ExecutorDefinition, error) {
		modelSet := strings.TrimSpace(role.Model) != ""
		key := executorKey{role.ID, role.ExecutorID, node.ExecutorID, modelSet}
		hit, ok := executors[key]
		if !ok {
			base := domain.AgentDefinition{ID: role.ID, ExecutorID: role.ExecutorID}
			if modelSet {
				base.Model = role.Model
			}
			hit.ex, hit.err = view.executor(node, base)
			if hit.err == nil && modelSet {
				hit.ex.Model = ""
			}
			executors[key] = hit
		}
		if hit.err != nil {
			return hit.ex, hit.err
		}
		ex := hit.ex
		if modelSet {
			ex.Model = role.Model
		}
		if strings.TrimSpace(role.Effort) != "" {
			ex.Effort = role.Effort
		}
		return ex, nil
	}
	out.runner = func(id string) (domain.Runner, bool) {
		if hit, ok := runners[id]; ok {
			return hit.value, hit.ok
		}
		runner, ok := view.runner(id)
		runners[id] = graphLookup[domain.Runner]{runner, ok}
		return runner, ok
	}
	return out
}

// maxTemplateIDBytes bounds the bytes of a stored LOOP ID: the id columns
// hold domain.MaxResourceIDLength characters of at most 4 bytes each.
const maxTemplateIDBytes = 4 * domain.MaxResourceIDLength

// nestedLOOPVisible follows the project catalog: a LOOP node may run its own
// project's LOOPs, shared LOOPs and generic templates.
func nestedLOOPVisible(wf domain.WorkflowDefinition, projectID string) bool {
	return wf.Generic || wf.Shared || wf.ProjectID == projectID
}

// walkWorkflowGraph visits wf and each nested LOOP visible to projectID once,
// in node order. A nested LOOP includes the preview step its own run adds.
func (e *Engine) walkWorkflowGraph(wf domain.WorkflowDefinition, projectID string, view graphView, visitNode func(domain.WorkflowDefinition, domain.WorkflowNode) error) error {
	seen := make(map[string]bool)
	var visit func(domain.WorkflowDefinition, int) error
	visit = func(wf domain.WorkflowDefinition, depth int) error {
		if depth > maxSOPNesting || seen[wf.ID] {
			return nil
		}
		seen[wf.ID] = true
		if err := domain.ValidateWorkflowRunnerBindings(wf); err != nil {
			return err
		}
		for _, node := range wf.Nodes {
			if view.step != nil {
				if err := view.step(); err != nil {
					return err
				}
			}
			if err := visitNode(wf, node); err != nil {
				return err
			}
			if node.Type != "sop" {
				continue
			}
			child, ok := view.workflows(strings.TrimSpace(node.SOPWorkflowID))
			if !ok || seen[child.ID] || !nestedLOOPVisible(child, projectID) {
				continue
			}
			if attached, err := domain.AttachPreviewBuild(child); err == nil {
				child = attached
			}
			if err := visit(child, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	return visit(wf, 0)
}

// nodeRunnerBinding returns the machine a step binds. A node override takes
// precedence over its role; bindings only count inside their own project.
func nodeRunnerBinding(wf domain.WorkflowDefinition, node domain.WorkflowNode, projectID string, view graphView) string {
	var runnerID string
	if wf.ProjectID == projectID {
		runnerID = strings.TrimSpace(node.ExecutionRunnerID)
	}
	if runnerID == "" && node.Type == "agent" {
		if role, ok := view.roles(wf, node.AgentID); ok && role.ProjectID == projectID {
			runnerID = strings.TrimSpace(role.ExecutionRunnerID)
		}
	}
	return runnerID
}

// The parent and any nested LOOPs share one checkout, so all bindings in the
// graph must agree.
func (e *Engine) workflowRunnerBinding(wf domain.WorkflowDefinition, projectID string) (workflowRunnerBinding, error) {
	return e.workflowRunnerBindingIn(wf, projectID, e.storedGraph())
}

func (e *Engine) workflowRunnerBindingIn(wf domain.WorkflowDefinition, projectID string, view graphView) (workflowRunnerBinding, error) {
	var binding workflowRunnerBinding
	err := e.walkWorkflowGraph(wf, projectID, view, func(wf domain.WorkflowDefinition, node domain.WorkflowNode) error {
		runnerID := nodeRunnerBinding(wf, node, projectID, view)
		if runnerID == "" {
			return nil
		}
		step := workflowStepLabel(wf, node)
		if binding.runnerID != "" && binding.runnerID != runnerID {
			return runnerConflictError(view, binding.step, step)
		}
		binding = workflowRunnerBinding{runnerID: runnerID, step: step}
		return nil
	})
	return binding, err
}

func runnerConflictError(view graphView, first, second string) error {
	return apperr.New(apperr.Conflict, fmt.Sprintf(view.text("「%s」与「%s」绑定了不同的执行机器。共享工作区的步骤必须使用同一台机器",
		"\"%s\" and \"%s\" are bound to different machines. Steps that share a workspace must use the same machine"), first, second))
}

func workflowStepLabel(wf domain.WorkflowDefinition, node domain.WorkflowNode) string {
	return cmp.Or(wf.Name, wf.ID) + " / " + cmp.Or(node.Name, node.ID)
}

// ValidateWorkflowRunnerBinding is the save-time check for a project LOOP's
// own run graph: its bindings must agree, and every step, including those of
// visible nested LOOPs, must find its CLI on the bound machine. LOOPs that run
// this one as a nested LOOP are checked when they start. Machines that never
// reported their CLIs are checked again at start.
func (e *Engine) ValidateWorkflowRunnerBinding(wf domain.WorkflowDefinition) error {
	return e.validateWorkflowRunnerBindingIn(wf, e.storedGraph())
}

func (e *Engine) validateWorkflowRunnerBindingIn(wf domain.WorkflowDefinition, view graphView) error {
	projectID := strings.TrimSpace(wf.ProjectID)
	if projectID == "" {
		return nil
	}
	// Saved LOOPs omit the preview step that runs add, so check it as a run would.
	if attached, err := domain.AttachPreviewBuild(wf); err == nil {
		wf = attached
	}
	binding, err := e.workflowRunnerBindingIn(wf, projectID, view)
	if err != nil || binding.runnerID == "" {
		return err
	}
	runner, ok := view.runner(binding.runnerID)
	if !ok || len(runner.Runtimes) == 0 {
		return nil
	}
	noCLI := len(RunnerEnabledCLIs(runner)) == 0
	return e.walkRunnerAgentStepsIn(wf, projectID, view, func(step string, ex domain.ExecutorDefinition, followsDefault bool) error {
		if followsDefault {
			if noCLI {
				return runnerWithoutCLIErrorIn(view, step, runner)
			}
			return nil
		}
		return runnerExecutorMismatchIn(view, runner, ex, step)
	})
}

// walkRunnerAgentSteps visits each agent step of the run graph with the CLI it
// names. followsDefault reports a step that takes the responsible user's
// default executor instead; ex is empty for it.
func (e *Engine) walkRunnerAgentSteps(wf domain.WorkflowDefinition, projectID string, visit func(step string, ex domain.ExecutorDefinition, followsDefault bool) error) error {
	return e.walkRunnerAgentStepsIn(wf, projectID, e.storedGraph(), visit)
}

func (e *Engine) walkRunnerAgentStepsIn(wf domain.WorkflowDefinition, projectID string, view graphView, visit func(step string, ex domain.ExecutorDefinition, followsDefault bool) error) error {
	roleIDs := make(map[string]map[string]bool)
	return e.walkWorkflowGraph(wf, projectID, view, func(current domain.WorkflowDefinition, node domain.WorkflowNode) error {
		if node.Type != "agent" {
			return nil
		}
		role, found := view.roles(current, node.AgentID)
		if !found {
			return nil
		}
		if roleIDs[current.ID] == nil {
			roleIDs[current.ID] = view.sopRoleIDs(current)
		}
		step := cmp.Or(node.Name, node.ID)
		if current.ID != wf.ID {
			step = workflowStepLabel(current, node)
		}
		if usesSOPExecutorDefault(roleIDs[current.ID], current, node, role) {
			return visit(step, domain.ExecutorDefinition{}, true)
		}
		ex, err := view.executor(node, role)
		if err != nil {
			return nil
		}
		return visit(step, ex, false)
	})
}

// ValidateRoleRunnerBinding checks a role's own machine against the CLI it
// names. LOOPs that use the role are checked when they are saved or started.
func (e *Engine) ValidateRoleRunnerBinding(role domain.AgentDefinition) error {
	if strings.TrimSpace(role.ProjectID) == "" {
		return nil
	}
	runner, ok := e.repo.Runner(strings.TrimSpace(role.ExecutionRunnerID))
	if !ok || len(runner.Runtimes) == 0 {
		return nil
	}
	node := domain.WorkflowNode{Type: "agent", AgentID: role.ID}
	if usesSOPExecutorDefault(nil, domain.WorkflowDefinition{}, node, role) {
		return nil
	}
	ex, err := resolveNodeExecutor(e.repo, node, role)
	if err != nil {
		return nil
	}
	return RunnerExecutorMismatch(runner, ex, cmp.Or(role.Name, role.ID))
}

// applyWorkflowRunnerBinding runs before selecting the normal project default
// and auto-assignment. The requirement's machine wins over step and role
// bindings. A borrowed or existing workspace keeps its machine.
func (e *Engine) applyWorkflowRunnerBinding(wf domain.WorkflowDefinition, execution *domain.TelemetryContext) error {
	projectID := cmp.Or(execution.ProjectID, wf.ProjectID)
	if projectID == "" || execution.IsEvolutionReplay() {
		return nil
	}
	runnerID, source := strings.TrimSpace(execution.IssueRunnerID), "需求指定的执行机器"
	if runnerID == "" {
		binding, err := e.workflowRunnerBinding(wf, projectID)
		if err != nil || binding.runnerID == "" {
			return err
		}
		runnerID, source = binding.runnerID, "「"+binding.step+"」绑定的执行机器"
	}
	if execution.ExecutionPinned || execution.WorkflowRunnerPinned || execution.ParentRunID != "" || execution.WorkspaceRunID != "" {
		if execution.ExecutionRunnerID != runnerID {
			return apperr.New(apperr.Conflict, source+"与现有工作区所在机器不同。请使用工作区所在机器，或从新的工作区启动 LOOP")
		}
	}
	if err := e.requireWorkflowRunner(projectID, execution.ResponsibleUserID, runnerID); err != nil {
		return fmt.Errorf("%s%w", source, err)
	}
	execution.ProjectID = projectID
	execution.ExecutionRunnerID = runnerID
	execution.WorkflowRunnerPinned = true
	execution.ExecutionPool = ""
	return nil
}

func (e *Engine) requireWorkflowRunner(projectID string, userID int64, runnerID string) error {
	runner, found := e.repo.Runner(runnerID)
	if !found || !e.repo.CanUseRunner(runner, projectID, userID) {
		return apperr.New(apperr.Forbidden, "在当前项目不可用。请检查机器是否共享给本项目，或更改绑定")
	}
	if runner.Status != domain.RunnerStatusOnline {
		return apperr.New(apperr.Conflict, "已离线。请启动执行机器服务或更改绑定")
	}
	if !runner.SupportsConversationWorkspace() {
		return apperr.Newf(apperr.Conflict, "需升级至 Runner %s 或更新版本", domain.RunnerVersionDefaultSelection)
	}
	return nil
}
