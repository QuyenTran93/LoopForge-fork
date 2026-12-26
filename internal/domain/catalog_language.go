package domain

import (
	"slices"

	"agentflow/internal/locale"
)

// LocalizedTemplate returns localized catalog copy without changing the stored
// template or identifiers used by the graph and artifact lookup. Names and
// descriptions follow the display language; prompts and scripts follow the
// content language, so a Vietnamese reader still runs English instructions.
// Prompts and scripts use exact catalog keys only, so text an administrator
// edited is never partially rewritten by a fmt pattern.
func (w WorkflowDefinition) LocalizedTemplate(lang locale.Language) WorkflowDefinition {
	if !lang.IsEnglish() || (!w.Generic && w.ID != BaselineAlignWorkflowID) {
		return w
	}
	content := lang.Content()
	w.Name = lang.Message(w.Name)
	w.Description = lang.Message(w.Description)
	w.Nodes = slices.Clone(w.Nodes)
	for i := range w.Nodes {
		node := &w.Nodes[i]
		node.Name = lang.Message(node.Name)
		node.TaskPrompt = content.ExactMessage(node.TaskPrompt)
		node.NodePrompt = content.ExactMessage(node.NodePrompt)
		if w.ID == BaselineAlignWorkflowID {
			node.Script = content.ExactMessage(node.Script)
		}
	}
	return w
}

// LocalizedTemplateRole is called only for roles from the built-in catalog.
func (a AgentDefinition) LocalizedTemplateRole(lang locale.Language) AgentDefinition {
	if !lang.IsEnglish() {
		return a
	}
	content := lang.Content()
	a.Name = lang.Message(a.Name)
	a.Description = lang.Message(a.Description)
	a.Prompt = content.ExactMessage(a.Prompt)
	a.Verification = slices.Clone(a.Verification)
	for i := range a.Verification {
		gate := &a.Verification[i]
		gate.Name = lang.Message(gate.Name)
		gate.Commands = slices.Clone(gate.Commands)
		for j, command := range gate.Commands {
			gate.Commands[j] = content.ExactMessage(command)
		}
	}
	return a
}

// restoreLocalized returns the stored source text when submitted is exactly
// the localized form shown to the reader, so saving an unchanged field keeps
// the Chinese source instead of the translation.
func restoreLocalized(submitted, stored, localized string) string {
	if submitted == localized && localized != stored {
		return stored
	}
	return submitted
}

// RestoreTemplateSource undoes LocalizedTemplate on a template the editor
// sends back: every name, description, prompt or script still equal to its
// localized form gets the stored source text again. Edited fields are kept.
func (w WorkflowDefinition) RestoreTemplateSource(stored WorkflowDefinition, lang locale.Language) WorkflowDefinition {
	localized := stored.LocalizedTemplate(lang)
	if len(localized.Nodes) != len(stored.Nodes) {
		return w
	}
	w.Name = restoreLocalized(w.Name, stored.Name, localized.Name)
	w.Description = restoreLocalized(w.Description, stored.Description, localized.Description)
	byID := make(map[string]int, len(stored.Nodes))
	for i, node := range stored.Nodes {
		byID[node.ID] = i
	}
	w.Nodes = slices.Clone(w.Nodes)
	for i := range w.Nodes {
		node := &w.Nodes[i]
		j, ok := byID[node.ID]
		if !ok {
			continue
		}
		source, shown := stored.Nodes[j], localized.Nodes[j]
		node.Name = restoreLocalized(node.Name, source.Name, shown.Name)
		node.TaskPrompt = restoreLocalized(node.TaskPrompt, source.TaskPrompt, shown.TaskPrompt)
		node.NodePrompt = restoreLocalized(node.NodePrompt, source.NodePrompt, shown.NodePrompt)
		node.Script = restoreLocalized(node.Script, source.Script, shown.Script)
	}
	return w
}

// RestoreTemplateRoleSource undoes LocalizedTemplateRole on a built-in role
// the editor sends back, keeping fields the administrator changed.
func (a AgentDefinition) RestoreTemplateRoleSource(stored AgentDefinition, lang locale.Language) AgentDefinition {
	localized := stored.LocalizedTemplateRole(lang)
	a.Name = restoreLocalized(a.Name, stored.Name, localized.Name)
	a.Description = restoreLocalized(a.Description, stored.Description, localized.Description)
	a.Prompt = restoreLocalized(a.Prompt, stored.Prompt, localized.Prompt)
	byID := make(map[string]int, len(stored.Verification))
	for i, gate := range stored.Verification {
		if gate.ID != "" {
			byID[gate.ID] = i
		}
	}
	a.Verification = slices.Clone(a.Verification)
	for i := range a.Verification {
		gate := &a.Verification[i]
		j, ok := byID[gate.ID]
		if gate.ID == "" && i < len(stored.Verification) && stored.Verification[i].ID == "" {
			j, ok = i, true
		}
		if !ok || len(localized.Verification) != len(stored.Verification) {
			continue
		}
		source, shown := stored.Verification[j], localized.Verification[j]
		gate.Name = restoreLocalized(gate.Name, source.Name, shown.Name)
		if len(gate.Commands) == len(source.Commands) {
			gate.Commands = slices.Clone(gate.Commands)
			for k := range gate.Commands {
				gate.Commands[k] = restoreLocalized(gate.Commands[k], source.Commands[k], shown.Commands[k])
			}
		}
	}
	return a
}
