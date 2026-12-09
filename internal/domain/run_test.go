package domain

import (
	"strings"
	"testing"
	"time"

	"agentflow/internal/locale"
)

func TestNodeQuestionWithLocalizedActivity(t *testing.T) {
	node := NodeRun{
		Status:     "waiting_approval",
		GateResult: &GateResult{Decision: "human", ActionRequired: "Which refund window applies?"},
	}
	for _, activity := range []string{"等待人工确认", "Waiting for human confirmation"} {
		node.Activity = activity
		if got := node.Question(); got != node.GateResult.ActionRequired {
			t.Fatalf("activity %q: question = %q", activity, got)
		}
	}
	node.Activity = "已由用户暂停，等待补充信息"
	if got := node.Question(); got != "" {
		t.Fatalf("paused step exposes a question: %q", got)
	}
}

func TestRunHumanEditable(t *testing.T) {
	cases := []struct {
		run  Run
		want bool
	}{
		{Run{Status: "running"}, true},
		{Run{Status: "waiting"}, true},
		{Run{Status: "succeeded"}, true},
		{Run{Status: "cancelled", CancelRequested: true}, true},
		{Run{Status: "running", CancelRequested: true}, false},
		{Run{Status: "queued"}, false},
		{Run{Status: "running", WorkspaceCleanedAt: time.Now()}, false},
	}
	for _, c := range cases {
		if got := c.run.HumanEditable(); got != c.want {
			t.Errorf("HumanEditable(%+v) = %v want %v", c.run, got, c.want)
		}
	}
}

func TestRunHasActiveNode(t *testing.T) {
	cases := []struct {
		name  string
		nodes map[string]*NodeRun
		want  bool
	}{
		{"no nodes", nil, false},
		{"nil node", map[string]*NodeRun{"a": nil}, false},
		{"running", map[string]*NodeRun{"a": {Status: "succeeded"}, "b": {Status: "running"}}, true},
		{"pending input", map[string]*NodeRun{"a": nil, "b": {Status: "pending_input"}}, true},
		{"waiting approval", map[string]*NodeRun{"a": {Status: "waiting_approval"}}, false},
		{"finished", map[string]*NodeRun{"a": {Status: "succeeded"}, "b": {Status: "failed"}, "c": {Status: "cancelled"}}, false},
	}
	for _, c := range cases {
		if got := (Run{Nodes: c.nodes}).HasActiveNode(); got != c.want {
			t.Errorf("%s: HasActiveNode() = %v want %v", c.name, got, c.want)
		}
	}
}

func TestNodeRunQuestionActivitySync(t *testing.T) {
	gate := &GateResult{Decision: "human", ActionRequired: "Need login method?"}
	cases := []struct {
		name     string
		activity string
		want     string
	}{
		{"engine producer", "Awaiting human confirmation", "Need login method?"},
		{"legacy wrong English", "Waiting for human confirmation", "Need login method?"},
		{"legacy Chinese", "等待人工确认", "Need login method?"},
		{"other activity", "Awaiting human approval", ""},
	}
	for _, c := range cases {
		n := &NodeRun{Status: "waiting_approval", Activity: c.activity, GateResult: gate}
		if got := n.Question(); got != c.want {
			t.Errorf("%s: Question() = %q want %q", c.name, got, c.want)
		}
	}
}

func TestNodeAnswerHintPrefix(t *testing.T) {
	got := NodeAnswerHint(BotChannelDingTalk, "group", locale.English)
	if !strings.HasPrefix(got, "How to reply:") {
		t.Fatalf("prefix = %q, want start %q", got, "How to reply:")
	}
	if !strings.HasPrefix(NodeAnswerHint(BotChannelDingTalk, "group"), "回答方式：") {
		t.Fatalf("chinese hint lost its prefix")
	}
	if !strings.Contains(got, "Answer: your answer") {
		t.Fatalf("hint missing Answer example: %q", got)
	}
}
