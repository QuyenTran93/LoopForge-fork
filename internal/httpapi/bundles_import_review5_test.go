package httpapi

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

// Review 52a0adaa F20: the read deadline stays set until the body is read to
// its end, so a client that declared one byte more than it sends gets its
// answer instead of net/http waiting, without a deadline, for that byte.
func TestBundleImportShortBodyGetsResponse(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	setBundleImportTimings(t, time.Second, 300*time.Millisecond)
	srv := httptest.NewServer(env.h)
	defer srv.Close()

	b := env.exportBundle(`{"items":[{"type":"rule","id":"rule-style"}]}`)
	body := importBody(t, b, domain.BundleImportTarget{ProjectID: "proj-b"}, nil, nil)
	pr, pw := io.Pipe()
	defer pw.Close()
	go func() { _, _ = pw.Write(body) }() // then stalls, one byte short
	req, err := http.NewRequest("POST", srv.URL+"/api/bundles/import/preview", pr)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = int64(len(body) + 1)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", srv.URL)
	req.AddCookie(env.cookies["owner"])
	result := make(chan string, 1)
	go func() {
		resp, err := srv.Client().Do(req)
		if err != nil {
			result <- "error: " + err.Error()
			return
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		result <- resp.Status + " " + string(raw)
	}()
	select {
	case got := <-result:
		if !strings.HasPrefix(got, "400") || !strings.Contains(got, domain.BundleErrInvalidRequest) {
			t.Fatalf("short body: %.300s", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no response for a body one byte short of its Content-Length")
	}
}

// Review 52a0adaa F20: data after the JSON object is rejected; trailing
// white space is accepted.
func TestBundleImportRejectsTrailingData(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	b := env.exportBundle(`{"items":[{"type":"rule","id":"rule-style"}]}`)
	body := importBody(t, b, domain.BundleImportTarget{ProjectID: "proj-b"}, nil, nil)
	if w := env.post("owner", "/api/bundles/import/preview", append(bytes.Clone(body), []byte(" {}")...)); w.Code != http.StatusBadRequest ||
		decodeBundleError(t, w).Code != domain.BundleErrInvalidRequest {
		t.Fatalf("trailing data: %d %.300s", w.Code, w.Body.String())
	}
	if w := env.post("owner", "/api/bundles/import/preview", append(bytes.Clone(body), []byte("\n \n")...)); w.Code != http.StatusOK {
		t.Fatalf("trailing space: %d %.300s", w.Code, w.Body.String())
	}
}

// Review 52a0adaa F14: a plan whose encoded size is over the response bound
// is refused with 413 bundle_limit_exceeded, and a commit writes nothing.
func TestBundleImportCapsPlanResponse(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	old := bundleImportMaxPlanResponse
	bundleImportMaxPlanResponse = 200
	t.Cleanup(func() { bundleImportMaxPlanResponse = old })
	b := env.exportBundle(`{"items":[{"type":"rule","id":"rule-style"}]}`)
	body := importBody(t, b, domain.BundleImportTarget{ProjectID: "proj-b"}, nil, nil)
	countRows := func() (n int64) {
		if err := env.s.DB.Table("rules").Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := countRows()
	for _, path := range []string{"/api/bundles/import/preview", "/api/bundles/import"} {
		w := env.post("owner", path, body)
		if w.Code != http.StatusRequestEntityTooLarge || decodeBundleError(t, w).Code != domain.BundleErrLimitExceeded {
			t.Fatalf("%s: %d %.300s", path, w.Code, w.Body.String())
		}
	}
	if after := countRows(); after != before {
		t.Fatalf("rules %d -> %d", before, after)
	}
}
