package botinteraction

import (
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/locale"
)

func TestCardStatusAndFollowUpInEachLanguage(t *testing.T) {
	actor := domain.RunActor{Kind: domain.RunActorUser, Name: "Alice", Channel: domain.BotChannelSlack}
	cases := map[string][]string{
		"zh": {"已处理：", "已确认通过，流程继续", " · 操作人：Alice（Slack）"},
		"en": {"Handled: ", "approved; the flow continues", " by Alice (Slack)"},
		"vi": {"Đã xử lý: ", "đã phê duyệt; quy trình tiếp tục", " bởi Alice (Slack)"},
	}
	for lang, want := range cases {
		got := CardStatusText(domain.GateCardResolution{Outcome: domain.CardOutcomeApproved, Language: lang, Actor: actor})
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q lacks %q", lang, got, w)
			}
		}
	}
	paused := CardStatusText(domain.GateCardResolution{Outcome: domain.CardOutcomePaused, Language: "vi", Actor: domain.EngineActor()})
	if paused != "Đã xử lý: lần chạy đã bị tạm dừng bởi LoopForge" {
		t.Errorf("vi paused: %q", paused)
	}
	res := domain.GateCardResolution{Outcome: domain.CardOutcomeRetried, Language: "vi", Actor: domain.RunActor{Kind: domain.RunActorAutomation}}
	follow := WeComGateFollowUpText(domain.NotificationDelivery{SourceName: "Review"}, res)
	if follow != "Cổng \"Review\" — Đã xử lý: nút đang được thử lại bởi tự động hóa. Các nút trên thẻ trước đó không còn cần thiết nữa." {
		t.Errorf("vi follow-up: %q", follow)
	}
	res.Language = "zh"
	if follow := WeComGateFollowUpText(domain.NotificationDelivery{SourceName: "Review"}, res); follow != "关卡「Review」已处理：已重试当前节点 · 操作人：自动化。此前卡片上的按钮已不再需要。" {
		t.Errorf("zh follow-up: %q", follow)
	}
}

func TestClarifyCardLabelsInEachLanguage(t *testing.T) {
	want := map[locale.Language][]string{
		locale.Chinese:    {"提交回答，进入下一轮", "结束澄清", "保存澄清结果", "保存并启动 LOOP", "是", "不是"},
		locale.English:    {"Submit answers and continue", "End clarification", "Save clarification", "Save and start LOOP", "Yes", "No"},
		locale.Vietnamese: {"Gửi câu trả lời và tiếp tục", "Kết thúc làm rõ", "Lưu kết quả làm rõ", "Lưu và khởi động LOOP", "Có", "Không"},
	}
	keys := []string{ClarifyActionNext, ClarifyActionEnd, ClarifyActionSave, ClarifyActionSaveStart, ClarifyActionYes, ClarifyActionNo}
	for lang, labels := range want {
		for i, key := range keys {
			if got := ClarifyActionLabel(lang, key); got != labels[i] {
				t.Errorf("%s %s: %q, want %q", lang, key, got, labels[i])
			}
		}
	}
	card := clarifyConfirmCard(locale.Vietnamese, "s1", domain.BotClarifyPending{ID: "m1", N: 2, Text: "1000"})
	if card == nil || !strings.Contains(card.Title+card.Reason+card.Tag, "Đây có phải là câu trả lời cho Q2 không?") {
		t.Errorf("vi confirm card: %+v", card)
	}
}
