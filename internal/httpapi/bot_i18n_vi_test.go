package httpapi

import (
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/locale"
)

// A chat written in Vietnamese gets Vietnamese clarification replies and
// cards, while the turns sent to the agent stay English (Content()).
func TestVietnameseBotClarificationRepliesInVietnamese(t *testing.T) {
	f := newClarifyChatFixture(t, domain.BotChannelDingTalk)
	issue, _ := f.s.Issue("iss-7")
	issue.Title, issue.Description = "Đăng nhập bằng số điện thoại", "Cho phép đăng nhập bằng số điện thoại."
	if err := f.s.PutIssue(issue); err != nil {
		t.Fatal(err)
	}
	f.rounds = []map[string]any{
		{"summary": "Confirm the row cap.", "ready": false, "questions": []any{
			map[string]any{"id": "q1", "question": "What cap should we use?", "options": []any{"1000", "2000"}},
		}},
		{"summary": "Cap the export at 1000 rows.", "ready": true},
	}
	reply, item := f.say(t, "single", "cid-vi", "ou_owner", "/clarify Đăng nhập bằng số điện thoại")
	if locale.ContainsHan(reply) || !strings.Contains(reply, "Đã bắt đầu làm rõ cho ") || !strings.Contains(reply, "Hãy trả lời trong cuộc trò chuyện này.") {
		t.Fatalf("start reply: %s", reply)
	}
	asking := f.waitStatus(t, item.ConversationID, domain.BotClarifyAsking)
	if asking.Language != string(locale.Vietnamese) {
		t.Fatalf("stored session language: %q", asking.Language)
	}
	if asking.RoundMessage == "" || locale.ContainsHan(asking.RoundMessage) {
		t.Fatalf("kickoff sent to the agent must be English: %q", asking.RoundMessage)
	}
	posts := f.waitPosts(t, item.ConversationID, 1)
	if q := posts[0].Content; locale.ContainsHan(q) || !strings.Contains(q, "Vòng làm rõ 1") || !strings.Contains(q, "Lựa chọn: 1000 / 2000") || !strings.Contains(q, "Gửi /clarify end để dừng.") {
		t.Fatalf("question post: %s", q)
	}
	reply, _ = f.say(t, "single", "cid-vi", "ou_owner", "1000")
	if locale.ContainsHan(reply) || !strings.Contains(reply, "Đã ghi nhận câu trả lời cho Q1") {
		t.Fatalf("answer reply: %s", reply)
	}
	f.waitStatus(t, item.ConversationID, domain.BotClarifyConcluded)
	f.mu.Lock()
	answers := f.inputs[len(f.inputs)-1]
	f.mu.Unlock()
	if !strings.HasPrefix(answers.Message, "The answers to the previous questions are below") || answers.language != locale.Vietnamese {
		t.Fatalf("answers sent to the agent must stay English (display %q): %q", answers.language, answers.Message)
	}
	for _, post := range f.waitPosts(t, item.ConversationID, 2) {
		if locale.ContainsHan(post.Content) {
			t.Fatalf("unexpected Chinese in post: %s", post.Content)
		}
	}
	conclusion := f.waitPosts(t, item.ConversationID, 2)[1].Content
	if !strings.Contains(conclusion, " · Kết luận làm rõ\n") || !strings.Contains(conclusion, "/clarify save") {
		t.Fatalf("conclusion post: %s", conclusion)
	}
	reply, _ = f.say(t, "single", "cid-vi", "ou_owner", "/clarify save")
	if locale.ContainsHan(reply) || !strings.Contains(reply, "Kết quả làm rõ cho ") {
		t.Fatalf("save reply: %s", reply)
	}
}

func TestBotNodeAnswerTextsInEachLanguage(t *testing.T) {
	h := &assistantHandlers{}
	open := []botNodeQuestion{{delivery: domain.NotificationDelivery{SourceName: "Review"}, question: "Ship it?"}}
	cases := map[locale.Language]string{
		locale.Chinese:    "这个会话有 1 个待回答的节点问题，请发送「回答 序号：你的答案」：",
		locale.English:    "This chat has open node questions.",
		locale.Vietnamese: "Cuộc trò chuyện này có 1 câu hỏi của nút đang chờ trả lời. Hãy gửi “Answer SỐ: câu trả lời”.",
	}
	for lang, want := range cases {
		if got := h.botNodeQuestionList(open, lang); !strings.Contains(got, want) {
			t.Errorf("%s: %q lacks %q", lang, got, want)
		}
	}
	if got := locale.Vietnamese.Text("已把答案提交给「Review」，节点会带着答案继续执行。", "The answer was submitted to Review. The node will continue with it."); got != "Đã gửi câu trả lời tới Review. Nút sẽ tiếp tục chạy với câu trả lời này." {
		t.Errorf("vi answer receipt: %q", got)
	}
	if got := locale.Vietnamese.Text("回答人：Alice。", " Answered by Alice."); got != " Người trả lời: Alice." {
		t.Errorf("vi answered by: %q", got)
	}
	if got := locale.Vietnamese.Text("「Review」在等待人工确认，没有需要回答的问题。请用卡片按钮或到平台处理。", "Review is waiting for approval. Use the approval card or open the run in LoopForge."); got != "Review đang chờ phê duyệt. Hãy dùng thẻ phê duyệt hoặc mở lần chạy trong LoopForge." {
		t.Errorf("vi waiting for approval: %q", got)
	}
	if got := h.botNodeQuestionList(open, locale.Vietnamese); !strings.Contains(got, "\n1. Review: Ship it?") {
		t.Errorf("vi question item: %q", got)
	}
	for _, lang := range []locale.Language{locale.Chinese, locale.English, locale.Vietnamese} {
		got := botNodeQuestionStale(domain.Run{Status: "cancelled"}, domain.NotificationDelivery{}, lang)
		want := map[locale.Language]string{locale.Chinese: "运行已取消，答案未提交。", locale.English: "The run was cancelled.", locale.Vietnamese: "Lần chạy đã bị hủy."}[lang]
		if !strings.Contains(got, want) {
			t.Errorf("%s stale: %q lacks %q", lang, got, want)
		}
	}
}

// Stream events and clarification errors shown in the browser use the
// display language: Vietnamese copy comes from the bots catalog.
func TestClarifyStreamCopyInEachLanguage(t *testing.T) {
	cases := []struct {
		zh, en, vi string
	}{
		{"正在调用 ", "Calling ", "Đang gọi "},
		{"仓库代码拉取失败：", "Could not fetch repository code. ", "Không thể lấy mã nguồn của kho. "},
		{"本轮未生成可回答的澄清问题，请重新分析或补充说明后再试", "The model returned no usable clarification questions. Try again or add more detail to the work item.", "Mô hình không trả về câu hỏi làm rõ nào dùng được. Hãy thử lại hoặc bổ sung chi tiết cho hạng mục công việc."},
	}
	for _, tc := range cases {
		if got := locale.Chinese.Text(tc.zh, tc.en); got != tc.zh {
			t.Errorf("zh %q", got)
		}
		if got := locale.English.Text(tc.zh, tc.en); got != tc.en {
			t.Errorf("en %q", got)
		}
		if got := locale.Vietnamese.Text(tc.zh, tc.en); got != tc.vi {
			t.Errorf("vi %q = %q", tc.zh, got)
		}
	}
	if got := botClarifyError(locale.Vietnamese, errString("托管 CodeBuddy 尚未安装，请检查 worker 的 CLI 安装状态")); got != "CodeBuddy được quản lý chưa được cài đặt. Hãy kiểm tra cài đặt CLI trên worker." {
		t.Errorf("vi clarify error: %q", got)
	}
	if got := botClarifyError(locale.English, errString("读取托管 CLI 配置失败: disk")); got != "Could not read the managed CLI configuration: disk" {
		t.Errorf("en clarify error: %q", got)
	}
	if got := botClarifyError(locale.Chinese, errString("发起澄清的平台账号不可用")); got != "发起澄清的平台账号不可用" {
		t.Errorf("zh clarify error: %q", got)
	}
}

type errString string

func (e errString) Error() string { return string(e) }
