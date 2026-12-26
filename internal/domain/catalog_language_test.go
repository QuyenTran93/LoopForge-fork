package domain

import (
	"slices"
	"testing"

	"agentflow/internal/locale"
)

func TestLocalizedCatalogWorkflowKeepsStoredDefinition(t *testing.T) {
	const originalPrompt = "补充信息，重跑当前节点"
	const userPrompt = "检查「退款」需求的原文"
	workflow := WorkflowDefinition{
		ID: "built-in", Name: "SOP 运行", Description: "AI 助手任务", Generic: true,
		Nodes: []WorkflowNode{{ID: "browser", Name: "Agent 浏览器", TaskPrompt: originalPrompt, NodePrompt: userPrompt}},
	}
	english := workflow.LocalizedTemplate(locale.English)
	if english.ID != workflow.ID || english.Name != "SOP run" || english.Description != "AI assistant task" ||
		english.Nodes[0].ID != "browser" || english.Nodes[0].Name != "Agent browser" ||
		english.Nodes[0].TaskPrompt != "Add context and rerun this step" || english.Nodes[0].NodePrompt != userPrompt {
		t.Fatalf("wrong localized template: %+v", english)
	}
	if workflow.Nodes[0].TaskPrompt != originalPrompt || workflow.LocalizedTemplate(locale.Chinese).Name != workflow.Name {
		t.Fatalf("the English projection modified the original workflow: %+v", workflow)
	}
	workflow.Generic = false
	if got := workflow.LocalizedTemplate(locale.English); got.Name != workflow.Name || got.Nodes[0].TaskPrompt != originalPrompt {
		t.Fatalf("a project workflow was translated: %+v", got)
	}
}

func TestLocalizedCatalogRoleKeepsVerificationAndCommand(t *testing.T) {
	const command = "git status --short"
	role := AgentDefinition{
		ID: "browser-role", Name: "Agent 浏览器", Description: "AI 助手任务", Prompt: "补充信息，重跑当前节点",
		Verification: []VerificationGate{{ID: "verify", Name: "SOP 运行", Commands: []string{command}}},
	}
	english := role.LocalizedTemplateRole(locale.English)
	if english.ID != role.ID || english.Name != "Agent browser" || english.Description != "AI assistant task" ||
		english.Prompt != "Add context and rerun this step" || english.Verification[0].ID != "verify" ||
		english.Verification[0].Name != "SOP run" || english.Verification[0].Commands[0] != command {
		t.Fatalf("wrong localized role: %+v", english)
	}
	english.Verification[0].Commands[0] = "another command"
	original := role.LocalizedTemplateRole(locale.Chinese)
	if original.Verification[0].Name != "SOP 运行" || original.Verification[0].Commands[0] != command {
		t.Fatalf("the English projection modified the stored verification: %+v", original.Verification)
	}
}

func TestVietnameseTemplateShowsVietnameseNamesButKeepsEnglishPrompts(t *testing.T) {
	workflow := WorkflowDefinition{
		ID: "built-in", Name: "SOP 运行", Generic: true,
		Nodes: []WorkflowNode{{ID: "browser", Name: "Agent 浏览器", TaskPrompt: "补充信息，重跑当前节点"}},
	}
	english := workflow.LocalizedTemplate(locale.English)
	vietnamese := workflow.LocalizedTemplate(locale.Vietnamese)
	if vietnamese.Nodes[0].TaskPrompt != english.Nodes[0].TaskPrompt {
		t.Fatalf("vi prompt = %q, want the English prompt %q", vietnamese.Nodes[0].TaskPrompt, english.Nodes[0].TaskPrompt)
	}
	if vietnamese.Name == workflow.Name || locale.ContainsHan(vietnamese.Name) || locale.ContainsHan(vietnamese.Nodes[0].Name) {
		t.Fatalf("vi template names = %q / %q", vietnamese.Name, vietnamese.Nodes[0].Name)
	}
	role := AgentDefinition{ID: "browser-role", Name: "Agent 浏览器", Prompt: "补充信息，重跑当前节点"}
	if got, want := role.LocalizedTemplateRole(locale.Vietnamese).Prompt, role.LocalizedTemplateRole(locale.English).Prompt; got != want {
		t.Fatalf("vi role prompt = %q, want %q", got, want)
	}
}

func TestLocalizedTemplateKeepsEditedPromptsAndCommands(t *testing.T) {
	const command = `grep -q "报告 必须包含 结论" out.md`
	const prompt = "报告 必须包含 结论"
	role := AgentDefinition{ID: "r", Name: "Agent 浏览器", Prompt: prompt,
		Verification: []VerificationGate{{ID: "g", Name: "SOP 运行", Commands: []string{command}}}}
	workflow := WorkflowDefinition{ID: "w", Generic: true, Name: "SOP 运行",
		Nodes: []WorkflowNode{{ID: "n", Name: "Agent 浏览器", TaskPrompt: prompt, NodePrompt: prompt}}}
	for _, lang := range []locale.Language{locale.English, locale.Vietnamese} {
		r := role.LocalizedTemplateRole(lang)
		if r.Prompt != prompt || r.Verification[0].Commands[0] != command {
			t.Fatalf("%s role prompt/command rewritten: %q / %q", lang, r.Prompt, r.Verification[0].Commands[0])
		}
		w := workflow.LocalizedTemplate(lang)
		if w.Nodes[0].TaskPrompt != prompt || w.Nodes[0].NodePrompt != prompt {
			t.Fatalf("%s node prompts rewritten: %+v", lang, w.Nodes[0])
		}
	}
}

func TestSavingLocalizedTemplateKeepsStoredSource(t *testing.T) {
	stored := WorkflowDefinition{ID: "w", Generic: true, Name: "SOP 运行", Description: "AI 助手任务",
		Nodes: []WorkflowNode{{ID: "n", Name: "Agent 浏览器", TaskPrompt: "补充信息，重跑当前节点"}}}
	role := AgentDefinition{ID: "r", Name: "Agent 浏览器", Description: "AI 助手任务", Prompt: "补充信息，重跑当前节点",
		Verification: []VerificationGate{{ID: "g", Name: "SOP 运行", Commands: []string{"git status"}}}}
	for _, lang := range []locale.Language{locale.English, locale.Vietnamese} {
		shown := stored.LocalizedTemplate(lang)
		if shown.Name == stored.Name {
			t.Fatalf("%s fixture is not localized", lang)
		}
		saved := shown.RestoreTemplateSource(stored, lang)
		if saved.Name != stored.Name || saved.Description != stored.Description ||
			saved.Nodes[0].Name != stored.Nodes[0].Name || saved.Nodes[0].TaskPrompt != stored.Nodes[0].TaskPrompt {
			t.Fatalf("%s round trip saved translated copy: %+v", lang, saved)
		}
		edited := shown
		edited.Nodes = slices.Clone(shown.Nodes)
		edited.Name, edited.Nodes[0].TaskPrompt = "Custom name", "Custom prompt"
		saved = edited.RestoreTemplateSource(stored, lang)
		if saved.Name != "Custom name" || saved.Nodes[0].TaskPrompt != "Custom prompt" || saved.Nodes[0].Name != stored.Nodes[0].Name {
			t.Fatalf("%s edits not kept: %+v", lang, saved)
		}

		shownRole := role.LocalizedTemplateRole(lang)
		savedRole := shownRole.RestoreTemplateRoleSource(role, lang)
		if savedRole.Name != role.Name || savedRole.Description != role.Description || savedRole.Prompt != role.Prompt ||
			savedRole.Verification[0].Name != role.Verification[0].Name || savedRole.Verification[0].Commands[0] != "git status" {
			t.Fatalf("%s role round trip saved translated copy: %+v", lang, savedRole)
		}
		shownRole.Name = "Custom role"
		if got := shownRole.RestoreTemplateRoleSource(role, lang).Name; got != "Custom role" {
			t.Fatalf("%s role edit lost: %q", lang, got)
		}
	}
}
