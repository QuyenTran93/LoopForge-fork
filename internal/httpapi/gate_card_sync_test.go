package httpapi

import (
	"agentflow/internal/application"
	"agentflow/internal/auth"
	"agentflow/internal/botinteraction"
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/mcpserver"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// gateCardFixture wires the run API, the engine and the notification card
// sync worker against a fake Discord REST API (no real network).
type gateCardFixture struct {
	store   *repo.Store
	router  *gin.Engine
	worker  *notification.Service
	mu      sync.Mutex
	patches []map[string]any
	status  int
}

func newGateCardFixture(t *testing.T) *gateCardFixture {
	t.Helper()
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	f := &gateCardFixture{store: store, status: http.StatusOK}
	discord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.patches = append(f.patches, body)
		status := f.status
		f.mu.Unlock()
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"id":"m"}`))
	}))
	t.Cleanup(discord.Close)
	f.worker = notification.New(store)
	f.worker.Interactions.RegisterChannel(botinteraction.NewDiscordChannelAt(discord.URL))
	bot := domain.NotificationBot{ID: "bot-gate", ProjectID: "platform", Name: "D", Channel: domain.BotChannelDiscord, BotID: "app-g", Enabled: true, InteractionEnabled: true, TenantExpected: "g1"}
	if _, err := store.SaveNotificationBotChecked(bot, "discord-secret", nil); err != nil {
		t.Fatal(err)
	}
	h := &runsHandlers{deps: &deps{repo: store, engine: engine.New(store, runtime.NewManager(t.TempDir()))}}
	g := gin.New()
	g.Use(func(c *gin.Context) {
		if c.GetHeader("X-Test-User") != "" {
			user := &auth.User{ID: 1, LoginName: "alice", ChineseName: c.GetHeader("X-Test-User")}
			c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), requestUserContextKey{}, user))
		}
	})
	for _, route := range []string{"approve", "cancel", "pass", "retry", "resume", "pause"} {
		g.POST("/api/runs/:id/"+route, h.run)
	}
	f.router = g
	return f
}

// waitingRun stores a run parked at a gate with an open Discord card.
func (f *gateCardFixture) waitingRun(t *testing.T, runID, lang string) {
	t.Helper()
	run := domain.Run{ID: runID, Status: "waiting", ExecutionContext: domain.TelemetryContext{Language: lang},
		WorkflowSnapshot: domain.WorkflowDefinition{ID: "wf", Name: "Flow"},
		Nodes:            map[string]*domain.NodeRun{"gate": {NodeID: "gate", Status: "waiting_approval", Attempt: 1}}}
	if err := f.store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := f.store.CreateNotificationDelivery(domain.NotificationDelivery{
		ID: "card-" + runID, ProjectID: "platform", BotID: "bot-gate", RunID: runID, NodeID: "gate", EventType: "waiting", Attempt: 1,
		SourceName: "Review", Status: "sent", TargetID: "chan", TargetType: "group", PlatformMessageID: "msg-" + runID,
		Content: "Issue: Ship it", CardState: domain.CardStateOpen, CreatedAt: now, NextAttemptAt: now,
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *gateCardFixture) post(t *testing.T, path, user, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if user != "" {
		req.Header.Set("X-Test-User", user)
	}
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

func (f *gateCardFixture) card(t *testing.T, runID string) domain.NotificationDelivery {
	t.Helper()
	d, err := f.store.NotificationDelivery("card-" + runID)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// syncAll drains the card queue like the worker loop does.
func (f *gateCardFixture) syncAll(t *testing.T) {
	t.Helper()
	for i := 0; i < 10; i++ {
		ok, err := f.worker.SyncOneCard(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			return
		}
	}
}

func (f *gateCardFixture) onlyPatch(t *testing.T) string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.patches) != 1 {
		t.Fatalf("PATCH calls = %d, want 1", len(f.patches))
	}
	if comps, ok := f.patches[0]["components"].([]any); !ok || len(comps) != 0 {
		t.Fatalf("components not cleared: %#v", f.patches[0]["components"])
	}
	content, _ := f.patches[0]["content"].(string)
	return content
}

func TestGateCardSyncAfterWebDecisions(t *testing.T) {
	cases := []struct {
		name, route, body string
		want              []string
	}{
		{"approve", "approve", `{"nodeId":"gate"}`, []string{"approved", "by Alice (Web)"}},
		{"cancel", "cancel", `{}`, []string{"the run was cancelled", "by Alice (Web)"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newGateCardFixture(t)
			f.waitingRun(t, "run-"+tc.name, "en")
			if rec := f.post(t, "/api/runs/run-"+tc.name+"/"+tc.route, "Alice", tc.body); rec.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", tc.route, rec.Code, rec.Body.String())
			}
			if got := f.card(t, "run-"+tc.name); got.CardState != domain.CardStateSyncPending {
				t.Fatalf("after decision: card %q", got.CardState)
			}
			f.syncAll(t)
			if got := f.card(t, "run-"+tc.name); got.CardState != domain.CardStateSynced {
				t.Fatalf("after sync: card %q (%s)", got.CardState, got.CardError)
			}
			content := f.onlyPatch(t)
			for _, want := range tc.want {
				if !strings.Contains(content, want) {
					t.Fatalf("content %q lacks %q", content, want)
				}
			}
		})
	}
}

func TestGateCardSyncChineseRun(t *testing.T) {
	f := newGateCardFixture(t)
	f.waitingRun(t, "run-zh", "zh")
	if rec := f.post(t, "/api/runs/run-zh/approve", "张三", `{"nodeId":"gate"}`); rec.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body.String())
	}
	f.syncAll(t)
	if content := f.onlyPatch(t); !strings.Contains(content, "已处理") || !strings.Contains(content, "张三（Web）") {
		t.Fatalf("content = %q", content)
	}
}

func TestGateCardSyncMCPApproveViaLocalInvoker(t *testing.T) {
	cases := []struct {
		name string
		ctx  func(context.Context) context.Context
		want string
	}{
		{"user via mcp", func(ctx context.Context) context.Context { return withRunActorChannel(ctx, "mcp") }, "by Alice (MCP)"},
		{"schedule job", func(ctx context.Context) context.Context {
			return withRunActorChannel(withRunAutomation(ctx, runAutomation{SourceType: "schedule_job", SourceID: "job-1", Name: "Nightly"}), "mcp")
		}, "by automation (Nightly)"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newGateCardFixture(t)
			runID := "run-mcp-" + string(rune('a'+i))
			f.waitingRun(t, runID, "en")
			ctx := context.WithValue(context.Background(), requestUserContextKey{}, &auth.User{ID: 1, LoginName: "alice", ChineseName: "Alice"})
			result, err := mcpserver.LocalInvoker{Handler: f.router}.Invoke(tc.ctx(ctx), application.Operation{Method: http.MethodPost, Path: "/api/runs/{id}/approve"},
				mcpserver.ToolInput{Path: map[string]string{"id": runID}, Body: map[string]any{"nodeId": "gate"}})
			if err != nil || result.Status != http.StatusOK {
				t.Fatalf("runs_approve = %d %s %v", result.Status, result.Body, err)
			}
			f.syncAll(t)
			if content := f.onlyPatch(t); !strings.Contains(content, tc.want) {
				t.Fatalf("content %q lacks %q", content, tc.want)
			}
		})
	}
}

func TestGateCardSyncFailureDoesNotAffectDecision(t *testing.T) {
	f := newGateCardFixture(t)
	f.status = http.StatusNotFound
	f.waitingRun(t, "run-gone", "en")
	if rec := f.post(t, "/api/runs/run-gone/approve", "Alice", `{"nodeId":"gate"}`); rec.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body.String())
	}
	f.syncAll(t)
	if got := f.card(t, "run-gone"); got.CardState != domain.CardStateSyncFailed {
		t.Fatalf("card = %q", got.CardState)
	}
	run, _ := f.store.RunState("run-gone")
	if run.Nodes["gate"].Status != "succeeded" {
		t.Fatalf("decision lost: node %q", run.Nodes["gate"].Status)
	}
}

func TestGateCardSyncEngineDirectUpdateReconciled(t *testing.T) {
	f := newGateCardFixture(t)
	f.waitingRun(t, "run-recover", "en")
	// Recovery and slot releases update the run row directly.
	if err := f.store.DB.Exec("UPDATE runs SET status = 'failed' WHERE id = ?", "run-recover").Error; err != nil {
		t.Fatal(err)
	}
	if n, err := f.worker.ReconcileOpenCards(context.Background()); err != nil || n != 1 {
		t.Fatalf("reconcile = %d %v", n, err)
	}
	f.syncAll(t)
	if content := f.onlyPatch(t); !strings.Contains(content, "by LoopForge") {
		t.Fatalf("content = %q", content)
	}
}

func TestRequestRunActorChannels(t *testing.T) {
	d := deps{}
	user := &auth.User{ID: 3, LoginName: "bob", ChineseName: "Bob"}
	base := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/api/runs/x/approve", nil)
		return r.WithContext(context.WithValue(r.Context(), requestUserContextKey{}, user))
	}
	if a := d.requestRunActor(base()); a.Kind != domain.RunActorUser || a.Channel != "web" || a.Name != "Bob" || a.UserID != 3 {
		t.Fatalf("web = %+v", a)
	}
	r := base()
	r.Header.Set("Authorization", "Bearer token")
	if a := d.requestRunActor(r); a.Channel != "api" {
		t.Fatalf("api = %+v", a)
	}
	r = base()
	r = r.WithContext(withRunActorChannel(r.Context(), "mcp"))
	if a := d.requestRunActor(r); a.Channel != "mcp" {
		t.Fatalf("mcp = %+v", a)
	}
	r = base()
	r = r.WithContext(withBotChatActor(r.Context(), domain.BotChannelDiscord, "u1", "bobby"))
	if a := d.requestRunActor(r); a.Channel != domain.BotChannelDiscord || a.Name != "bobby" {
		t.Fatalf("im = %+v", a)
	}
	r = base()
	r = r.WithContext(withRunAutomation(withRunAutomation(r.Context(), runAutomation{SourceType: "schedule_job", SourceID: "j", Name: "Job"}), runAutomation{SourceType: "assistant_task", SourceID: "t"}))
	if a := d.requestRunActor(r); a.Kind != domain.RunActorAutomation || a.SourceType != "schedule_job" || a.Name != "Job" {
		t.Fatalf("automation = %+v", a)
	}
	ctx := botRunActorContext(context.Background(), domain.NotificationBot{Channel: domain.BotChannelDiscord}, domain.User{ID: 9, LoginName: "carol"})
	approve := engine.WithActor(ctx, domain.RunActor{}) // an empty actor never overrides
	if approve != ctx {
		t.Fatal("empty actor replaced the context")
	}
}
