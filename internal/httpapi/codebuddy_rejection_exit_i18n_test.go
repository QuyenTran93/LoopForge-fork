package httpapi

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/locale"
	"agentflow/internal/repo"
)

// F7: a CodeBuddy key rejected during AI branch naming leaves the server as a
// run error (never through the HTTP error writer), so the helper translates
// the zh-keyed rejection copy into the run's language.
func TestSOPHelperCodeBuddyRejectionFollowsRunLanguage(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if _, err := store.UpdateUserCredentials(1, repo.UserCredentialUpdate{CodeBuddyAPIKey: "sop-rejected-fixture-key"}); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "codebuddy")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'HTTP 401 Unauthorized' >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTFLOW_CODEBUDDY_BIN", bin)
	h := &assistantHandlers{deps: &deps{repo: store}}
	for _, tc := range []struct {
		lang locale.Language
		want string
	}{
		{locale.Chinese, "鉴权失败"},
		{locale.English, "(HTTP 401)"},
		{locale.Vietnamese, "(HTTP 401)"},
	} {
		t.Run(string(tc.lang), func(t *testing.T) {
			_, err := h.generateSOPWorkBranch(context.Background(), engine.SOPWorkBranchRequest{
				Execution: domain.TelemetryContext{ResponsibleUserID: 1, ProjectID: "platform", Language: string(tc.lang)},
				Executor:  domain.AssistantDefaults{Executor: "codebuddy", Model: "hy4std"},
			})
			if err == nil || !strings.Contains(err.Error(), "CodeBuddy") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("branch naming error = %v, want CodeBuddy rejection containing %q", err, tc.want)
			}
			if tc.lang != locale.Chinese && locale.ContainsHan(err.Error()) {
				t.Fatalf("%s branch naming error still contains Chinese: %v", tc.lang, err)
			}
			if strings.Contains(err.Error(), "sop-rejected-fixture-key") {
				t.Fatalf("branch naming error leaked the key: %v", err)
			}
		})
	}
}

// F8: a failed run evaluation stores and streams the CodeBuddy rejection; it
// bypasses the HTTP error writer, so it is translated into the request language.
func TestRunEvalCodeBuddyRejectionFollowsRequestLanguage(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	h := &runsHandlers{deps: &deps{repo: f.s}, evalJobs: newRunEvalHub()}
	run := domain.Run{ID: "eval-codebuddy-rejection", Status: "succeeded", Nodes: map[string]*domain.NodeRun{}}
	if err := f.s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { setRunEvalExecForTest(nil) })
	setRunEvalExecForTest(func(_ context.Context, _ domain.RunEvalRecord, _ domain.Run, user domain.User, _ func(string, any)) (domain.RunEvalResult, error) {
		return domain.RunEvalResult{}, codeBuddyAuthFailure(user, "HTTP 401 Unauthorized")
	})
	for _, lang := range []locale.Language{locale.Chinese, locale.English, locale.Vietnamese} {
		t.Run(string(lang), func(t *testing.T) {
			rec := domain.RunEvalRecord{ID: "eval-codebuddy-rejection-" + string(lang), RunID: run.ID, Status: domain.RunEvalRunning}
			if err := f.s.PutRunEval(rec); err != nil {
				t.Fatal(err)
			}
			job := &runEvalJob{runID: run.ID, evalID: rec.ID, subs: map[chan runEvalJobEvent]struct{}{}, done: make(chan struct{})}
			h.evalJobs.jobs[run.ID] = job
			h.runEvalJob(locale.WithContext(context.Background(), lang), job, rec, run, f.user)
			saved, ok := f.s.RunEval(rec.ID)
			if !ok || saved.Status != domain.RunEvalFailed || !strings.Contains(saved.Error, "CodeBuddy") {
				t.Fatalf("saved eval = %+v", saved)
			}
			var streamed string
			for _, event := range job.events {
				if event.Type == "error" {
					streamed = event.Payload.(map[string]string)["error"]
				}
			}
			if streamed != saved.Error {
				t.Fatalf("streamed error %q differs from stored %q", streamed, saved.Error)
			}
			if hasHan := locale.ContainsHan(saved.Error); hasHan != (lang == locale.Chinese) {
				t.Fatalf("%s stored error language mismatch: %q", lang, saved.Error)
			}
		})
	}
}
