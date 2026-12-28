package httpapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func setBundleImportTimings(t *testing.T, slotWait, bodyRead time.Duration) {
	t.Helper()
	oldWait, oldRead := bundleImportSlotWait, bundleImportBodyReadTimeout
	bundleImportSlotWait, bundleImportBodyReadTimeout = slotWait, bodyRead
	t.Cleanup(func() { bundleImportSlotWait, bundleImportBodyReadTimeout = oldWait, oldRead })
}

// holdAllBundleImportSlots takes every import slot until the returned func
// runs (or the test ends).
func holdAllBundleImportSlots(t *testing.T) func() {
	t.Helper()
	for range bundleImportConcurrency {
		bundleImportSlots <- struct{}{}
	}
	released := false
	release := func() {
		if released {
			return
		}
		released = true
		for range bundleImportConcurrency {
			<-bundleImportSlots
		}
	}
	t.Cleanup(release)
	return release
}

// Waiting for an import slot is bounded: with every slot held, a writer gets
// 503 bundle_import_busy with Retry-After instead of waiting forever, a
// non-writer still gets 403 (access is checked before a slot is taken), and
// once the slots are free the same import succeeds.
func TestBundleImportSlotWaitIsBounded(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	setBundleImportTimings(t, 50*time.Millisecond, time.Minute)
	body := importBody(t, env.exportBundle(`{"items":[{"type":"rule","id":"rule-style"}]}`), domain.BundleImportTarget{ProjectID: "proj-b"}, nil, nil)

	release := holdAllBundleImportSlots(t)
	if w := env.post("viewer", "/api/bundles/import/preview", body); w.Code != http.StatusForbidden {
		t.Fatalf("viewer with slots held: %d %s", w.Code, w.Body.String())
	}
	for _, path := range []string{"/api/bundles/import/preview", "/api/bundles/import"} {
		start := time.Now()
		w := env.post("owner", path, body)
		if w.Code != http.StatusServiceUnavailable || decodeBundleError(t, w).Code != domain.BundleErrImportBusy || w.Header().Get("Retry-After") == "" {
			t.Fatalf("%s with slots held: %d %s %v", path, w.Code, w.Body.String(), w.Header())
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Fatalf("%s waited %v for a slot", path, elapsed)
		}
	}
	release()
	if w := env.post("owner", "/api/bundles/import/preview", body); w.Code != http.StatusOK {
		t.Fatalf("preview after release: %d %s", w.Code, w.Body.String())
	}
	// The rule exists globally, so the commit reaches planning and is blocked.
	if w := env.post("owner", "/api/bundles/import", body); w.Code != http.StatusConflict {
		t.Fatalf("import after release: %d %s", w.Code, w.Body.String())
	}
	if len(bundleImportSlots) != 0 {
		t.Fatalf("slots still held after the imports: %d", len(bundleImportSlots))
	}
}

// A client that never finishes its body holds no import slot: more stalled
// imports (of other callers) than there are import slots do not block
// another import. Each stalled body holds one read slot of its caller.
func TestBundleImportStalledBodiesHoldNoSlot(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	setBundleImportTimings(t, 50*time.Millisecond, time.Minute)
	body := importBody(t, env.exportBundle(`{"items":[{"type":"rule","id":"rule-style"}]}`), domain.BundleImportTarget{ProjectID: "proj-b"}, nil, nil)

	done := make(chan int, bundleImportConcurrency+1)
	var writers []*io.PipeWriter
	stallers := []string{"admin", "viewer", "outsider"}
	if len(stallers) != bundleImportConcurrency+1 || len(stallers) >= bundleImportReadConcurrency {
		t.Fatalf("adjust the stalled callers to the slot counts")
	}
	for _, login := range stallers {
		pr, pw := io.Pipe()
		writers = append(writers, pw)
		r := httptest.NewRequest("POST", "http://localhost/api/bundles/import", pr)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://localhost")
		r.AddCookie(env.cookies[login])
		go func() {
			w := httptest.NewRecorder()
			env.h.ServeHTTP(w, r)
			done <- w.Code
		}()
		go func() { _, _ = pw.Write(body[:len(body)/2]) }() // half a body, then nothing
	}
	t.Cleanup(func() {
		for _, pw := range writers {
			_ = pw.CloseWithError(io.ErrUnexpectedEOF)
		}
		for range writers {
			<-done
		}
	})
	time.Sleep(50 * time.Millisecond) // let the stalled requests reach the body read
	if w := env.post("owner", "/api/bundles/import/preview", body); w.Code != http.StatusOK {
		t.Fatalf("preview beside stalled imports: %d %s", w.Code, w.Body.String())
	}
}

// The body is read under a deadline: on a real server a client that stops
// sending gets its request ended instead of holding the handler forever. The
// deadline reaches the connection through every response wrapper, including
// the English error writer (review 52a0adaa F9).
func TestBundleImportBodyReadHasDeadline(t *testing.T) {
	for _, lang := range []string{"zh-CN", "en-US"} {
		t.Run(lang, func(t *testing.T) { testBundleImportBodyReadDeadline(t, lang) })
	}
}

func testBundleImportBodyReadDeadline(t *testing.T, lang string) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-b")
	setBundleImportTimings(t, time.Second, 200*time.Millisecond)
	srv := httptest.NewServer(env.h)
	defer srv.Close()

	pr, pw := io.Pipe()
	defer pw.Close()
	go func() { _, _ = pw.Write([]byte(`{"target":{"projectId":"proj-b"},"bundle":{"formatVersion":1,`)) }()
	req, err := http.NewRequest("POST", srv.URL+"/api/bundles/import", pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", srv.URL)
	req.Header.Set("Accept-Language", lang)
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
		if strings.HasPrefix(got, "200") {
			t.Fatalf("stalled body imported: %s", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the stalled body was read without a deadline")
	}
	// The read slot of the stalled request is free again.
	deadline := time.Now().Add(5 * time.Second)
	for len(bundleImportReadSlots) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("read slot still held: %d", len(bundleImportReadSlots))
		}
		time.Sleep(10 * time.Millisecond)
	}
}
