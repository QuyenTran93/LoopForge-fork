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

func TestParseGateResultRouteDecisionRule(t *testing.T) {
	t.Parallel()
	// route is only valid alongside a pass or human decision. rework/fail with
	// a route must be rejected with the upstream message.
	if _, err := ParseGateResult([]byte(`{"decision":"rework","reason":"x","route":"next"}`)); err == nil {
		t.Fatal("rework with route accepted")
	} else if !strings.Contains(err.Error(), "route is only valid with pass or human decisions") {
		t.Fatalf("unexpected error message: %v", err)
	}
	if _, err := ParseGateResult([]byte(`{"decision":"fail","reason":"x","route":"next"}`)); err == nil {
		t.Fatal("fail with route accepted")
	}

	// pass + route is accepted (single label normalized to a one-element list).
	passResult, err := ParseGateResult([]byte(`{"decision":"pass","reason":"ok","route":"deploy"}`))
	if err != nil {
		t.Fatalf("pass with route rejected: %v", err)
	}
	if len(passResult.Route) != 1 || passResult.Route[0] != "deploy" {
		t.Fatalf("pass route not parsed: %+v", passResult.Route)
	}

	// human + route (with required actionRequired) is accepted, list form.
	humanResult, err := ParseGateResult([]byte(`{"decision":"human","reason":"check","actionRequired":"approve","route":["a","b"]}`))
	if err != nil {
		t.Fatalf("human with route rejected: %v", err)
	}
	if len(humanResult.Route) != 2 {
		t.Fatalf("human route not parsed: %+v", humanResult.Route)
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
