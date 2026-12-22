package domain

import (
	"encoding/json"
	"strings"
	"testing"
)

// The bot page shows the card sync failure reason, so cardError is part of
// the delivery JSON while the sync lease columns stay internal.
func TestNotificationDeliveryCardJSON(t *testing.T) {
	raw, err := json.Marshal(NotificationDelivery{CardState: CardStateSyncFailed, CardError: "feishu: card cannot be updated (code 230031)", CardLeaseToken: "lease-secret", CardAttempts: 3})
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	if !strings.Contains(got, `"cardState":"sync_failed"`) || !strings.Contains(got, `"cardError":"feishu: card cannot be updated (code 230031)"`) {
		t.Fatalf("card fields missing: %s", got)
	}
	if strings.Contains(got, "lease-secret") || strings.Contains(got, "cardAttempts") {
		t.Fatalf("internal card sync fields leaked: %s", got)
	}
	raw, _ = json.Marshal(NotificationDelivery{})
	if strings.Contains(string(raw), "cardError") {
		t.Fatalf("empty cardError must be omitted: %s", raw)
	}
}
