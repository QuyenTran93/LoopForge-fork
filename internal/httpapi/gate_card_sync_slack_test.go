package httpapi

import (
	"agentflow/internal/auth"
	"agentflow/internal/botinteraction"
	"agentflow/internal/domain"
	"agentflow/internal/engine"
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

// E2E (simulated, no real Slack): a gate waits with an open Slack card,
// Alice approves it through the web run API, and the card sync worker calls
// chat.update exactly once with the buttons removed and "by Alice (Web)".
func TestSlackGateCardSyncAfterWebApprove(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	var mu sync.Mutex
	var updates []map[string]any
	slack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.URL.Path == "/api/chat.update" {
			mu.Lock()
			updates = append(updates, body)
			mu.Unlock()
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	t.Cleanup(slack.Close)
	worker := notification.New(store)
	worker.Interactions.RegisterChannel(botinteraction.NewSlackChannelAt(slack.URL + "/api"))
	bot := domain.NotificationBot{ID: "bot-slack", ProjectID: "platform", Name: "S", Channel: domain.BotChannelSlack, BotID: "A0S", Enabled: true, InteractionEnabled: true, TenantExpected: "T0"}
	secret := botinteraction.SlackCredential{AppToken: "xapp-fake-app-token-abcd", BotToken: "xoxb-fake-bot-token-wxyz"}.Encode()
	if _, err := store.SaveNotificationBotChecked(bot, secret, nil); err != nil {
		t.Fatal(err)
	}
	run := domain.Run{ID: "run-slack", Status: "waiting", ExecutionContext: domain.TelemetryContext{Language: "en"},
		WorkflowSnapshot: domain.WorkflowDefinition{ID: "wf", Name: "Flow"},
		Nodes:            map[string]*domain.NodeRun{"gate": {NodeID: "gate", Status: "waiting_approval", Attempt: 1}}}
	if err := store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := store.CreateNotificationDelivery(domain.NotificationDelivery{
		ID: "card-slack", ProjectID: "platform", BotID: bot.ID, RunID: run.ID, NodeID: "gate", EventType: "waiting", Attempt: 1,
		SourceName: "Review", Status: "sent", TargetID: "C0CHAN", TargetType: "group", PlatformMessageID: "C0CHAN:1700000000.0001",
		Content: "Issue: Ship it", CardState: domain.CardStateOpen, CreatedAt: now, NextAttemptAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	h := &runsHandlers{deps: &deps{repo: store, engine: engine.New(store, runtime.NewManager(t.TempDir()))}}
	g := gin.New()
	g.Use(func(c *gin.Context) {
		user := &auth.User{ID: 1, LoginName: "alice", ChineseName: "Alice"}
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), requestUserContextKey{}, user))
	})
	g.POST("/api/runs/:id/approve", h.run)
	req := httptest.NewRequest(http.MethodPost, "/api/runs/run-slack/approve", strings.NewReader(`{"nodeId":"gate"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body.String())
	}
	for i := 0; i < 5; i++ {
		if ok, err := worker.SyncOneCard(context.Background()); err != nil {
			t.Fatal(err)
		} else if !ok {
			break
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(updates) != 1 {
		t.Fatalf("chat.update calls = %d, want 1", len(updates))
	}
	raw, _ := json.Marshal(updates[0]["blocks"])
	if updates[0]["channel"] != "C0CHAN" || updates[0]["ts"] != "1700000000.0001" || strings.Contains(string(raw), `"actions"`) ||
		!strings.Contains(string(raw), "approved") || !strings.Contains(string(raw), "by Alice (Web)") {
		t.Fatalf("chat.update = %v", updates[0])
	}
	if d, _ := store.NotificationDelivery("card-slack"); d.CardState != domain.CardStateSynced {
		t.Fatalf("card state = %q (%s)", d.CardState, d.CardError)
	}
}
