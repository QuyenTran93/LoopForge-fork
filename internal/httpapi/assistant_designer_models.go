package httpapi

import (
	"context"
	"slices"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"
)

// The designer uses the same private, per-turn execution target as ordinary
// chat. An account login belongs only to the machine owner, even on a shared
// project machine. A CLI that only supports personal API keys stays unavailable
// until the user configures that credential and a model.
func (h *assistantHandlers) addSOPDesignerRunnerModels(ctx context.Context, user domain.User, projectID string, catalog *assistantModelCatalog) {
	preferred := h.repo.ResolveConversationRunnerDefaults(user.ID, projectID).Runner.ID
	runners := slices.DeleteFunc(h.repo.Runners(), func(runner domain.Runner) bool {
		return runner.OwnerUserID != user.ID || !h.repo.CanUseConversationRunner(runner, projectID, user.ID)
	})
	if index := slices.IndexFunc(runners, func(runner domain.Runner) bool { return runner.ID == preferred }); index > 0 {
		runners[0], runners[index] = runners[index], runners[0]
	}
	for i := range catalog.Engines {
		option := &catalog.Engines[i]
		hasModels := slices.ContainsFunc(catalog.Models, func(model assistantModel) bool {
			engine, _ := assistantModelEngine(model.ID)
			return engine == option.ID
		})
		// A CLI counted as configured only through a runner login (no personal
		// credential) still needs a private per-turn runner target below.
		if option.Configured && hasModels && !option.ServerMissing && (option.Personal || option.Source != "runner") {
			continue
		}
		option.UnavailableReason = designerModelUnavailable(*option, hasModels)
		if assistantSupportsRunnerLogin(option.ID) && h.runnerControls != nil {
			h.addSOPDesignerRunnerOption(ctx, user, option, runners, catalog)
		}
		option.Configured = option.UnavailableReason == ""
	}
}

func designerModelUnavailable(option assistantEngineOption, hasModels bool) string {
	switch {
	case option.ServerMissing && option.ServerInstallable && option.Configured:
		return "The CLI is not installed in the platform execution environment. Install it in the AI workbench, or connect a runner that supports account sign-in."
	case option.ServerMissing && !option.ServerInstallable && option.Configured:
		return "The CLI is not installed in the platform execution environment. Contact an administrator or connect a runner that supports account sign-in."
	case option.Configured && !hasModels:
		return "The current credential returned no specific models; test the connection or add a model."
	case assistantSupportsRunnerLogin(option.ID):
		return "There is no configured personal model or local account sign-in available for this project."
	default:
		return "This CLI requires a personal API Key and a model catalog in the orchestration assistant. Credentials must still be configured after installing the CLI."
	}
}

func (h *assistantHandlers) addSOPDesignerRunnerOption(ctx context.Context, user domain.User, option *assistantEngineOption, runners []domain.Runner, catalog *assistantModelCatalog) {
	for _, runner := range runners {
		if !runnerUsesLocalLogin(runner, option.ID) || !runner.SupportsProvider(option.ID) {
			continue
		}
		if runner.Status != domain.RunnerStatusOnline {
			option.UnavailableReason = "The local runner is offline; start the Runner and refresh models."
			continue
		}
		if !runner.SupportsCLISettings() || !runner.SupportsConversationCLI() {
			option.UnavailableReason = "The local runner version is too old; upgrade the Runner and refresh models."
			continue
		}
		if !slices.ContainsFunc(runner.Runtimes, func(item domain.RunnerRuntime) bool {
			return item.Provider == option.ID && item.Status == domain.RuntimeStatusOnline
		}) {
			option.UnavailableReason = "The selected CLI on the runner is currently unavailable; check its installation and sign-in."
			continue
		}
		saved := runner.LoginModels[option.ID]
		if option.ID == runtime.AgentCLIAntigravity {
			saved = assistantEngineCustomModels(user, option.ID)
		}
		_, models := runnerLoginModelCatalog(ctx, h.runnerControls, runner, option.ID, saved)
		if len(models.Models) == 0 {
			option.UnavailableReason = "Local account models are unavailable. " + models.Error
			continue
		}
		catalog.Models = slices.DeleteFunc(catalog.Models, func(model assistantModel) bool {
			engine, _ := assistantModelEngine(model.ID)
			return engine == option.ID
		})
		for _, item := range models.Models {
			id := strings.TrimPrefix(item.ID, option.ID+":")
			model := option.ID + ":" + id
			catalog.Models = append(catalog.Models, assistantModel{
				ID: model, Name: firstNonEmpty(item.Name, id), Family: assistantModelFamily(id, option.ID), Engine: option.ID,
				Efforts: assistantModelEffortsInCatalog(model, models.Models, true),
			})
		}
		option.ExecutionTarget = &domain.AssistantExecutionTarget{Pool: domain.ExecutionModeRunner, RunnerID: runner.ID}
		option.ExecutionMachine = firstNonEmpty(runner.Name, runner.ID)
		option.UnavailableReason = ""
		return
	}
}
