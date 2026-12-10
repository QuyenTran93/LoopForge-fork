package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/locale"
)

const (
	gateResultArtifactName = "__agentflow_gate_result"
	gateMissingRetryMarker = "__agentflow_missing_gate_result__"
)

type verificationRun struct {
	gate      domain.VerificationGate
	onFailure string
}

func gateResultPath(nodeID string, attempt int) string {
	return filepath.ToSlash(filepath.Join(".agentflow", "gate-results", safeRunnerPath(nodeID), fmt.Sprintf("attempt-%d.json", attempt)))
}

func gateResultContract(path string) domain.ArtifactContract {
	return domain.ArtifactContract{Name: gateResultArtifactName, Path: path, MediaType: "application/json", Required: false}
}

func clearGateResult(workspace, path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	return os.RemoveAll(filepath.Join(workspace, filepath.FromSlash(path)))
}

func readGateResult(workspace, path string) (*domain.GateResult, error) {
	return readGateResultFrom(workspaceOutputs(workspace), path)
}

func readGateResultFrom(outputs nodeOutputs, path string) (*domain.GateResult, error) {
	raw, err := outputs.readFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	return domain.ParseGateResult(raw)
}

// applyGateResult maps an Agent terminal decision onto the engine's failure
// pipeline. rejectTarget is the node's configured RejectTo: a rework decision
// without a valid reject target cannot be routed upstream, so it degrades to a
// terminal fail instead of failing with a misleading "upstream rework" error.
func applyGateResult(result *domain.GateResult, rejectTarget string) (error, string, bool) {
	if result == nil {
		return nil, "", false
	}
	switch result.Decision {
	case "pass":
		return nil, "", false
	case "rework":
		if strings.TrimSpace(rejectTarget) == "" {
			return fmt.Errorf("agent requested rework but this node has no rework target (rejectTo); treated as fail: %s", result.Reason), "fail", false
		}
		return fmt.Errorf("agent requested upstream rework: %s", result.Reason), "reject", true
	case "fail":
		return fmt.Errorf("agent submitted terminal failure: %s", result.Reason), "fail", false
	case "human":
		return fmt.Errorf("agent requested human confirmation: %s", result.Reason), "human", false
	case "defer":
		// applyGateDefer settles or downgrades every defer first; one that
		// reaches here was never validated, so a person decides.
		return fmt.Errorf("agent requested defer that the platform did not process: %s", result.Reason), "human", false
	default:
		return fmt.Errorf("unsupported agent terminal decision %q", result.Decision), "fail", false
	}
}

// gateDeferInstructionEN is the decision line offered only to LOOPs attached
// to an issue whose gate MCP server accepts defer (see gateDeferOffered).
const gateDeferInstructionEN = "defer: the work cannot start or continue because another requirement in this project must be delivered first (e.g. its code is not on the base branch). Put those requirements in waitFor. The platform records the dependency, ends this run and reruns it automatically when they are done. Do not use defer for any other problem."

const gateDeferInstructionZH = "defer：本项目中另一个需求必须先交付，当前工作才能开始或继续（例如它的代码还不在基线分支上）。把这些需求填入 waitFor（issue-… ID 或 #编号）。平台会记录依赖、结束本次运行，并在它们完成后自动重新运行。其他任何问题都不要使用 defer。"

// appendSubmitGateInstruction appends the terminal-decision instruction.
// allowDefer adds the defer decision; callers pass gateDeferOffered(run).
func appendSubmitGateInstruction(lang locale.Language, prompt, rejectTarget string, retry, allowDefer bool) string {
	if lang == locale.English {
		const tool = "Call submit_gate_result from the agentflow-gate MCP server. The tool may be listed as mcp__agentflow-gate__submit_gate_result, agentflow-gate_submit_gate_result, or agentflow-gate-submit_gate_result. If necessary, list the server's tools to locate it. Some CLIs load MCP configuration from HOME."
		if retry {
			decisions, deferNote := "pass, rework, fail, or human", ""
			if allowDefer {
				decisions, deferNote = "pass, rework, fail, human, or defer", " Use "+gateDeferInstructionEN
			}
			return "The node has no valid terminal result. Resume only to submit the result. " + tool +
				" Submit " + decisions + " with a specific reason in English. For human, also describe the required decision in actionRequired. For pass or human, include route labels if applicable." + deferNote + " The node completes when the call succeeds."
		}
		deferLine := ""
		if allowDefer {
			deferLine = "\n- " + gateDeferInstructionEN
		}
		rework := "- rework: unavailable because this node has no rework target. Choose fail if the run must stop."
		if strings.TrimSpace(rejectTarget) != "" {
			rework = fmt.Sprintf("- rework: an upstream problem requires changes in %q. The platform reruns that node.", rejectTarget)
		}
		return strings.TrimRight(prompt, "\n") + fmt.Sprintf(`

# Submit the node result

%s Submit exactly one terminal decision:
- pass: the task completed successfully. Include a route when applicable.
%s
- fail: the task cannot be completed or encountered an unrecoverable error. The run stops without upstream rework.
- human: a person must make a decision or verify the result. State what they need to confirm in actionRequired. An optional route takes effect after approval and is discarded if the task is sent back for rework.%s

Base the decision on what actually happened. Provide a factual reason in English. For rework, use actionRequired to describe the required changes. Include findings and evidence where relevant. Before you call the tool, stop every dev server and background process you started; after the result is submitted the runner stops any that remain shortly afterwards. A successful tool call is required even when you also provide a report. If there is no custom deliverable file and the result cites the knowledge base, give the full conclusion with its [[knowledge:<id>]] citations in the final reply.
`, tool, rework, deferLine)
	}
	if retry {
		decisions, deferNote := "pass、rework、fail 或 human", ""
		if allowDefer {
			decisions, deferNote = "pass、rework、fail、human 或 defer", "选择 "+gateDeferInstructionZH
		}
		return "刚才没有收到有效的节点终态。不要重复执行任务，也不要只输出文字；请立刻调用 MCP 服务 agentflow-gate 的工具 submit_gate_result（不同 CLI 中可能带服务前缀，如 mcp__agentflow-gate__submit_gate_result、agentflow-gate_submit_gate_result 或 Cursor 中的 agentflow-gate-submit_gate_result），提交 " + decisions + " 之一以及具体 reason。选择 pass 或 human 时可在 route 中提交路由标签。选择 human 时还必须填写 actionRequired，明确需要人工确认什么。工具列表里没直接看到时，先列出 MCP 服务 agentflow-gate 的工具再调用；不要根据进程命令行有没有 --mcp-config 判断工具是否存在，部分 CLI 从 HOME 下的配置文件加载 MCP。只有工具调用成功才算完成本节点。" + deferNote
	}
	deferLine := ""
	if allowDefer {
		deferLine = "\n- " + gateDeferInstructionZH
	}
	reworkInstruction := "- rework：存在应由上游节点返工的问题；平台会自动打回该节点；"
	if strings.TrimSpace(rejectTarget) == "" {
		reworkInstruction = "- rework：本节点没有配置返工目标，不可选择；需要直接终止时请选择 fail；"
	} else {
		reworkInstruction = fmt.Sprintf("- rework：存在应由上游节点「%s」返工的问题；平台会自动打回；", rejectTarget)
	}
	return strings.TrimRight(prompt, "\n") + fmt.Sprintf(`

# 必须提交节点终态

完成任务后必须调用 MCP 服务 agentflow-gate 提供的工具 submit_gate_result（不同 CLI 中可能带服务前缀，如 mcp__agentflow-gate__submit_gate_result、agentflow-gate_submit_gate_result 或 Cursor 中的 agentflow-gate-submit_gate_result，请以当前工具列表中的实际名称为准），提交唯一终态：
- pass：任务正常完成；平台会按 route（如有）自动流转到下游节点；
%s
- fail：本节点无法完成或出现不可恢复错误；平台会直接标记失败，不打回上游；
- human：无法可靠自动判断，或必须由人决策；平台会暂停并等待人工确认，此时 actionRequired 必填，必须明确说明需要人确认或决定什么。可以同时提交 route；人工批准后才会按该 route 流转，打回上游则丢弃该 route。%s

必须根据当前真实情况选择，不要把 fail 当成 rework，也不要用 human 掩盖明确失败。reason 必须解释作出该终态的事实依据；rework 可用 actionRequired 写清返工要求；可附带 findings 和 evidence。调用该工具前，先关闭自己启动的开发服务器和所有后台进程；提交终态后，运行器会在短时间内自动停止仍在运行的进程。不要用报告文本或最终回复代替工具调用。若节点未配置自定义交付物文件且结论引用了知识库，请将含 [[knowledge:<id>]] 标记的完整结论作为最终回复输出，不要在提交终态后仅回复简短确认语覆盖前文。只有该工具调用成功，本节点才算完成。`, reworkInstruction, deferLine)
}
