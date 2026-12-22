package repo

import (
	"agentflow/internal/domain"
	"fmt"
	"testing"
	"time"
)

// Migration 061 opens only the recent Discord cards whose gate is still
// open. A card whose gate closed before the upgrade (possibly already edited
// by the old handler sync with the real decider) stays empty, so the
// reconcile sweep never rewrites it as decided by LoopForge. Repeatable.
func TestMySQLMigration061OpensOnlyStillOpenGates(t *testing.T) {
	s := openBotMySQL(t)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	botID := "bot-061-" + suffix
	if _, err := s.SaveNotificationBotChecked(domain.NotificationBot{ID: botID, ProjectID: "p-" + suffix, Name: "D", Channel: domain.BotChannelDiscord, BotID: "app-" + suffix, Enabled: true, InteractionEnabled: true, TenantExpected: "g"}, "secret", nil); err != nil {
		t.Fatal(err)
	}
	openRun := domain.Run{ID: "run-061-open-" + suffix, Status: "waiting", Nodes: map[string]*domain.NodeRun{"gate": {NodeID: "gate", Status: "waiting_approval", Attempt: 1}}}
	closedRun := domain.Run{ID: "run-061-closed-" + suffix, Status: "running", Nodes: map[string]*domain.NodeRun{"gate": {NodeID: "gate", Status: "succeeded", Attempt: 1}}}
	for _, run := range []domain.Run{openRun, closedRun} {
		if err := s.PutRun(run); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	ids := map[string]string{"open-" + suffix: openRun.ID, "closed-" + suffix: closedRun.ID}
	for id, runID := range ids {
		if err := s.CreateNotificationDelivery(domain.NotificationDelivery{ID: id, ProjectID: "p-" + suffix, BotID: botID, RunID: runID, NodeID: "gate", EventType: "waiting", Attempt: 1, Status: "sent", PlatformMessageID: "m-" + id, TargetID: "chan", CreatedAt: now, NextAttemptAt: now}); err != nil {
			t.Fatal(err)
		}
		if err := s.DB.Exec("UPDATE notification_deliveries SET card_state = '' WHERE id = ?", id).Error; err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for id := range ids {
			s.DB.Exec("DELETE FROM notification_deliveries WHERE id = ?", id)
		}
		s.DB.Where("id = ?", botID).Delete(&notificationBotRow{})
	})
	for i := 0; i < 2; i++ {
		execSQLScript(t, s, "../../migrations/061_gate_card_state.sql")
	}
	if got, _ := s.NotificationDelivery("open-" + suffix); got.CardState != domain.CardStateOpen {
		t.Fatalf("still-open gate card state = %q", got.CardState)
	}
	if got, _ := s.NotificationDelivery("closed-" + suffix); got.CardState != "" {
		t.Fatalf("already-closed gate card state = %q", got.CardState)
	}
}
