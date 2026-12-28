package notification

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/locale"
)

// The fallback completion message is rendered in the recipient language:
// Chinese stays verbatim, English and Vietnamese come from the catalog.
func TestGenerateReportFallbackInEachLanguage(t *testing.T) {
	svc, _, _, run := serviceFixture(t)
	svc.GenerateReport = nil
	cases := map[locale.Language]string{
		locale.Chinese:    "需求「CSV」的 LOOP「Delivery」已完成。\n整体 AI 汇报暂不可用，请查看运行结果。\n",
		locale.English:    "The LOOP for CSV (Delivery) completed. The AI report is unavailable. View the run results.\n",
		locale.Vietnamese: "LOOP cho CSV (Delivery) đã hoàn tất. Báo cáo AI không khả dụng. Hãy xem kết quả lần chạy.\n",
	}
	for lang, want := range cases {
		raw, _ := json.Marshal(domain.NotificationReportRequest{Context: domain.NotificationContext{Language: lang, Values: map[string]string{"issue.title": "CSV"}}})
		item := &domain.NotificationDelivery{RunID: run.ID, SourceName: "Delivery", ReportRequest: string(raw)}
		if err := svc.generateReport(context.Background(), item); err != nil {
			t.Fatal(err)
		}
		if item.ReportState != "fallback" || !strings.HasPrefix(item.Content, want) || !strings.HasSuffix(item.Content, domain.NotificationURLMarker) {
			t.Errorf("%s: content %q, want prefix %q", lang, item.Content, want)
		}
	}
}

func TestWaitingEndedNoticeLanguage(t *testing.T) {
	cases := map[string]string{
		"请确认部署":               "\n\n此消息记录进入等待的状态",
		"Confirm the deploy":  "\n\nThis message records entering a waiting state",
		"Xác nhận triển khai": "\n\nTin nhắn này ghi lại lúc chuyển sang trạng thái chờ",
	}
	for content, want := range cases {
		got := locale.ForMessage(content).Text("\n\n此消息记录进入等待的状态；当前该次等待已结束，无需按旧提醒操作。", "\n\nThis message records entering a waiting state; that wait has already ended, so do not act on the old reminder.")
		if !strings.HasPrefix(got, want) {
			t.Errorf("%q: %q", content, got)
		}
	}
}
