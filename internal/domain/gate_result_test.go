package domain

import (
	"strings"
	"testing"
)

func TestParseGateResultValid(t *testing.T) {
	t.Parallel()
	result, err := ParseGateResult([]byte(`{"decision":" PASS ","reason":"looks good","summary":" done "}`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Decision != "pass" {
		t.Fatalf("decision not normalized: %q", result.Decision)
	}
	if result.Reason != "looks good" {
		t.Fatalf("reason not trimmed: %q", result.Reason)
	}
	if result.Summary != "done" {
		t.Fatalf("summary not trimmed: %q", result.Summary)
	}
}

func TestParseGateResultHumanRequiresActionRequired(t *testing.T) {
	t.Parallel()
	if _, err := ParseGateResult([]byte(`{"decision":"human","reason":"need a person"}`)); err == nil {
		t.Fatal("human decision without actionRequired accepted")
	}
	result, err := ParseGateResult([]byte(`{"decision":"human","reason":"need a person","actionRequired":"approve the release"}`))
	if err != nil {
		t.Fatalf("valid human decision rejected: %v", err)
	}
	if result.ActionRequired != "approve the release" {
		t.Fatalf("actionRequired=%q", result.ActionRequired)
	}
}

func TestParseGateResultInvalid(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"malformed json":   `{`,
		"empty decision":   `{"decision":"","reason":"x"}`,
		"unknown decision": `{"decision":"maybe","reason":"x"}`,
		"missing reason":   `{"decision":"pass"}`,
		"reason too long":  `{"decision":"pass","reason":"` + strings.Repeat("a", 4001) + `"}`,
	}
	for name, raw := range cases {
		if _, err := ParseGateResult([]byte(raw)); err == nil {
			t.Fatalf("%s: expected error, got nil", name)
		}
	}
}

func TestParseGateResultTooManyFindings(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	b.WriteString(`{"decision":"fail","reason":"bad","findings":[`)
	for i := 0; i < 51; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"title":"t"}`)
	}
	b.WriteString(`]}`)
	if _, err := ParseGateResult([]byte(b.String())); err == nil {
		t.Fatal("too many findings accepted")
	}
}

func TestParseGateResultInvalidFinding(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"empty title": `{"decision":"fail","reason":"bad","findings":[{"title":"  "}]}`,
		"long title":  `{"decision":"fail","reason":"bad","findings":[{"title":"` + strings.Repeat("t", 501) + `"}]}`,
	}
	for name, raw := range cases {
		if _, err := ParseGateResult([]byte(raw)); err == nil {
			t.Fatalf("%s: invalid finding accepted", name)
		}
	}
	valid := `{"decision":"fail","reason":"bad","findings":[{"title":"boom","severity":"high","evidence":"stack"}]}`
	result, err := ParseGateResult([]byte(valid))
	if err != nil || len(result.Findings) != 1 {
		t.Fatalf("valid finding rejected: %+v err=%v", result, err)
	}
}

func TestParseGateResultDefer(t *testing.T) {
	t.Parallel()
	eleven := `"1","2","3","4","5","6","7","8","9","10","11"`
	cases := []struct {
		name    string
		raw     string
		want    []string
		wantErr bool
	}{
		{name: "valid trims and dedupes", raw: `{"decision":" DEFER ","reason":"needs #3","waitFor":[" issue-3 ","#4","issue-3"]}`, want: []string{"issue-3", "#4"}},
		{name: "ten entries", raw: `{"decision":"defer","reason":"x","waitFor":["1","2","3","4","5","6","7","8","9","10"]}`, want: []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10"}},
		{name: "repeats count once", raw: `{"decision":"defer","reason":"x","waitFor":["1","1","2"]}`, want: []string{"1", "2"}},
		{name: "missing reason", raw: `{"decision":"defer","waitFor":["#3"]}`, wantErr: true},
		{name: "missing waitFor", raw: `{"decision":"defer","reason":"x"}`, wantErr: true},
		{name: "empty waitFor", raw: `{"decision":"defer","reason":"x","waitFor":[]}`, wantErr: true},
		{name: "blank entry", raw: `{"decision":"defer","reason":"x","waitFor":["#3","  "]}`, wantErr: true},
		{name: "too many", raw: `{"decision":"defer","reason":"x","waitFor":[` + eleven + `]}`, wantErr: true},
		{name: "route forbidden", raw: `{"decision":"defer","reason":"x","waitFor":["#3"],"route":"next"}`, wantErr: true},
		{name: "waitFor not array", raw: `{"decision":"defer","reason":"x","waitFor":"#3"}`, wantErr: true},
		{name: "pass with waitFor", raw: `{"decision":"pass","reason":"x","waitFor":["#3"]}`, wantErr: true},
		{name: "rework with waitFor", raw: `{"decision":"rework","reason":"x","waitFor":["#3"]}`, wantErr: true},
		{name: "fail with waitFor", raw: `{"decision":"fail","reason":"x","waitFor":["#3"]}`, wantErr: true},
		{name: "human with waitFor", raw: `{"decision":"human","reason":"x","actionRequired":"y","waitFor":["#3"]}`, wantErr: true},
		{name: "pass with empty waitFor", raw: `{"decision":"pass","reason":"x","waitFor":[]}`},
		{name: "pass unchanged", raw: `{"decision":"pass","reason":"x","route":"next"}`},
		{name: "rework unchanged", raw: `{"decision":"rework","reason":"x"}`},
		{name: "fail unchanged", raw: `{"decision":"fail","reason":"x"}`},
		{name: "human unchanged", raw: `{"decision":"human","reason":"x","actionRequired":"y","route":["a","b"]}`},
		{name: "rework route still forbidden", raw: `{"decision":"rework","reason":"x","route":"next"}`, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := ParseGateResult([]byte(tc.raw))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %+v", result)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(tc.want) > 0 && strings.Join(result.WaitFor, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("waitFor=%v want %v", result.WaitFor, tc.want)
			}
			if len(tc.want) == 0 && len(result.WaitFor) != 0 {
				t.Fatalf("waitFor=%v want empty", result.WaitFor)
			}
		})
	}
}
