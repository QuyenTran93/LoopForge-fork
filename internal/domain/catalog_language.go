package domain

import (
	"slices"

	"agentflow/internal/locale"
)

// LocalizedTemplate returns localized catalog copy without changing the stored
// template or identifiers used by the graph and artifact lookup. Names and
// descriptions follow the display language; prompts and scripts follow the
// content language, so a Vietnamese reader still runs English instructions.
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
		node.TaskPrompt = content.Message(node.TaskPrompt)
		node.NodePrompt = content.Message(node.NodePrompt)
		if w.ID == BaselineAlignWorkflowID {
			node.Script = content.Message(node.Script)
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
	a.Prompt = content.Message(a.Prompt)
	a.Verification = slices.Clone(a.Verification)
	for i := range a.Verification {
		gate := &a.Verification[i]
		gate.Name = lang.Message(gate.Name)
		gate.Commands = slices.Clone(gate.Commands)
		for j, command := range gate.Commands {
			gate.Commands[j] = content.Message(command)
		}
	}
	return a
}
