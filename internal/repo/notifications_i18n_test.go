package repo

import (
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/locale"
)

func TestNotificationStatusInEachLanguage(t *testing.T) {
	cases := []struct {
		lang          locale.Language
		trigger, want string
	}{
		{locale.Chinese, "pr_opened", "PR/MR 已创建"},
		{locale.English, "pr_opened", "PR/MR opened"},
		{locale.Vietnamese, "pr_opened", "Đã mở PR/MR"},
		{locale.Chinese, "waiting", "需要人工处理"},
		{locale.English, "waiting", "Human action needed"},
		{locale.Vietnamese, "waiting", "Cần người xử lý"},
	}
	for _, tc := range cases {
		if got := notificationStatus(tc.trigger, "", tc.lang); got != tc.want {
			t.Errorf("%s %s: %q, want %q", tc.lang, tc.trigger, got, tc.want)
		}
	}
}

func TestNodeReminderTemplateInEachLanguage(t *testing.T) {
	want := map[locale.Language]string{
		locale.Chinese:    "### {{status}}\n需求：{{issue.title}}\nLOOP：{{workflow}}\n节点：{{node}}\n{{error}}\n查看详情：{{url}}",
		locale.English:    "### {{status}}\nRequirement: {{issue.title}}\nLOOP: {{workflow}}\nNode: {{node}}\n{{error}}\nView details: {{url}}",
		locale.Vietnamese: "### {{status}}\nYêu cầu: {{issue.title}}\nLOOP: {{workflow}}\nNút: {{node}}\n{{error}}\nXem chi tiết: {{url}}",
	}
	for lang, template := range want {
		got := domain.NodeReminderBindings([]domain.NotificationBinding{{BotID: "b"}}, lang)
		if len(got) != 1 || got[0].Template != template {
			t.Errorf("%s: %+v", lang, got)
		}
	}
}
