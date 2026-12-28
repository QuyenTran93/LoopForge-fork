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

// blockingResponseWriter blocks the first body write until unblock closes,
// like a client that does not read its response.
type blockingResponseWriter struct {
	header  http.Header
	status  int
	body    bytes.Buffer
	writing chan struct{}
	unblock chan struct{}
}

func newBlockingResponseWriter() *blockingResponseWriter {
	return &blockingResponseWriter{header: http.Header{}, writing: make(chan struct{}), unblock: make(chan struct{})}
}

func (w *blockingResponseWriter) Header() http.Header { return w.header }
func (w *blockingResponseWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
}

func (w *blockingResponseWriter) Write(p []byte) (int, error) {
	select {
	case <-w.writing:
	default:
		close(w.writing)
	}
	<-w.unblock
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(p)
}

// Review 52a0adaa F3: an error found while planning (here after the import
// slot is taken) is sent after every slot and the caller key are released,
// so a client that does not read it holds nothing.
func TestBundleImportErrorResponseHoldsNoSlot(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	b := env.exportBundle(`{"items":[{"type":"rule","id":"rule-style"}]}`)
	b.FormatVersion = 2 // rejected by VerifyBundle, after the import slot is taken
	body := importBody(t, b, domain.BundleImportTarget{ProjectID: "proj-b"}, nil, nil)
	for _, lang := range []string{"zh-CN", "en-US"} {
		r := httptest.NewRequest("POST", "http://localhost/api/bundles/import", bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://localhost")
		r.Header.Set("Accept-Language", lang)
		r.AddCookie(env.cookies["owner"])
		w := newBlockingResponseWriter()
		done := make(chan struct{})
		go func() {
			defer close(done)
			env.h.ServeHTTP(w, r)
		}()
		select {
		case <-w.writing:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: no response written", lang)
		}
		if n, m := len(bundleImportSlots), len(bundleImportReadSlots); n != 0 || m != 0 {
			t.Fatalf("%s: slots held while the error is written: import %d, read %d", lang, n, m)
		}
		// The same caller is not busy any more.
		if got := env.post("owner", "/api/bundles/import/preview", body); got.Code != http.StatusBadRequest {
			t.Fatalf("%s: second request while the first is written: %d %s", lang, got.Code, got.Body.String())
		}
		close(w.unblock)
		<-done
		if w.status != http.StatusBadRequest || !strings.Contains(w.body.String(), domain.BundleErrFormatUnsupported) {
			t.Fatalf("%s: %d %s", lang, w.status, w.body.String())
		}
	}
}

// panicReader panics on the first read of the body.
type panicReader struct{}

func (panicReader) Read([]byte) (int, error) { panic("body read failed") }

// Review 52a0adaa F11: a panic while an import is read or planned releases
// its slots and the caller key; the caller's next import is not busy.
func TestBundleImportPanicReleasesSlots(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	body := importBody(t, env.exportBundle(`{"items":[{"type":"rule","id":"rule-style"}]}`), domain.BundleImportTarget{ProjectID: "proj-b"}, nil, nil)
	r := httptest.NewRequest("POST", "http://localhost/api/bundles/import/preview", io.NopCloser(panicReader{}))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://localhost")
	r.AddCookie(env.cookies["owner"])
	w := httptest.NewRecorder()
	func() {
		defer func() { _ = recover() }() // in case no recovery middleware answers
		env.h.ServeHTTP(w, r)
	}()
	if n, m := len(bundleImportSlots), len(bundleImportReadSlots); n != 0 || m != 0 {
		t.Fatalf("slots held after a panic: import %d, read %d", n, m)
	}
	if got := env.post("owner", "/api/bundles/import/preview", body); got.Code != http.StatusOK {
		t.Fatalf("preview after a panic: %d %s", got.Code, got.Body.String())
	}
}

// Review 52a0adaa F13: a LOOP imported as shared records the importer as
// its sharer, as a LOOP save does.
func TestBundleImportSharedLOOPRecordsSharer(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	b := env.exportBundle(`{"items":[{"type":"workflow","id":"wf-child"}]}`)
	target := domain.BundleImportTarget{ProjectID: "proj-b", AutoSelectSandbox: true, Shared: true}
	all := map[string]domain.BundleImportDecision{
		"workflow/wf-child": {Action: domain.BundleActionRename, NewID: "wf-child-b"},
		"agent/agent-dev":   {Action: domain.BundleActionRename, NewID: "agent-dev-b"},
		"rule/rule-style":   {Action: domain.BundleActionRename, NewID: "rule-style-b"},
		"skill/skill-tool":  {Action: domain.BundleActionRename, NewID: "skill-tool-b"},
	}
	if w := env.post("owner", "/api/bundles/import", importBody(t, b, target, all, nil)); w.Code != http.StatusOK {
		t.Fatalf("import: %d %s", w.Code, w.Body.String())
	}
	wf, ok := env.s.Workflow("wf-child-b")
	if !ok || !wf.Shared || wf.Sharing == nil || wf.Sharing.By != "owner" || wf.Sharing.At.IsZero() {
		t.Fatalf("stored LOOP: ok=%v shared=%v sharing=%+v", ok, wf.Shared, wf.Sharing)
	}
}
