// The server saves the generation's stop or failure text on an unfinished
// reply and sends it in the reader's display language (zh|en|vi, see
// localizeAssistantUnfinished in internal/httpapi/assistant_localize.go).
// Recognize every form so the turn keeps its failed or stopped label.
// Keep in sync with internal/locale/catalog/{en,vi}/assistant.json.
const generationFailed = new Set([
  "AI 助手生成失败，请稍后重试",
  "The AI assistant could not generate a reply. Try again later.",
  "Trợ lý AI không tạo được câu trả lời. Hãy thử lại sau.",
]);

const generationFailedSeeDiagnostics = new Set([
  "AI 助手生成失败，具体原因见诊断信息",
  "AI assistant generation failed. Check the diagnostics for details.",
  "Trợ lý AI tạo câu trả lời thất bại. Xem thông tin chẩn đoán để biết chi tiết.",
]);

const generationStopped = new Set([
  "生成已停止",
  "Generation stopped",
  "Đã dừng tạo",
  "The reply was stopped.",
  "Câu trả lời đã bị dừng.",
]);

export function isGenerationFailedText(text) {
  return generationFailed.has(String(text || "").trim());
}

// The generic generation failures that a finished CLI install replaces.
export function isGenericGenerationFailure(text) {
  const value = String(text || "").trim();
  return generationFailed.has(value) || generationFailedSeeDiagnostics.has(value);
}

export function isGenerationStoppedText(text) {
  return generationStopped.has(String(text || "").trim());
}

export const unfinishedOutcomeCopy = {
  failed: [...generationFailed],
  failedSeeDiagnostics: [...generationFailedSeeDiagnostics],
  stopped: [...generationStopped],
};
