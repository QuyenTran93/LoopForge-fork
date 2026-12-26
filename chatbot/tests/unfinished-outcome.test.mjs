import { readFileSync } from "node:fs";
import path from "node:path";
import { expect, test } from "vitest";
import { cliFailureSettles, isCLIInstallNotice } from "../src/cli-install.jsx";
import {
  isGenerationFailedText,
  isGenerationStoppedText,
  unfinishedOutcomeCopy,
} from "../src/unfinished-outcome.js";

const catalog = (lang) =>
  JSON.parse(readFileSync(path.resolve(__dirname, `../../internal/locale/catalog/${lang}/assistant.json`), "utf8"));

// The server translates the saved unfinished text for en|vi readers, so every
// catalog form must keep the failed or stopped label.
test("recognizes the failed and stopped unfinished text in zh, en and vi", () => {
  for (const lang of ["en", "vi"]) {
    const entries = catalog(lang);
    expect(isGenerationFailedText(entries["AI 助手生成失败，请稍后重试"])).toBe(true);
    expect(isGenerationStoppedText(entries["生成已停止"])).toBe(true);
    expect(unfinishedOutcomeCopy.failedSeeDiagnostics).toContain(entries["AI 助手生成失败，具体原因见诊断信息"]);
    expect(cliFailureSettles(entries["AI 助手生成失败，请稍后重试"], "codex", true)).toBe(true);
    expect(cliFailureSettles(entries["AI 助手生成失败，具体原因见诊断信息"], "codex", true)).toBe(true);
    expect(isCLIInstallNotice(entries["%s 已安装，请重新发送。"].replace("%s", "Codex"))).toBe(true);
  }
  expect(isGenerationFailedText("AI 助手生成失败，请稍后重试")).toBe(true);
  expect(isGenerationStoppedText("生成已停止")).toBe(true);
  expect(isGenerationStoppedText("生成未完成")).toBe(false);
  expect(isGenerationFailedText("")).toBe(false);
  expect(cliFailureSettles("AI 助手生成失败，请稍后重试", "codex", false)).toBe(false);
});
