package httpapi

import (
	"agentflow/internal/botinteraction"
	"agentflow/internal/notification"
	"encoding/json"
	"net/http"

	"github.com/gin-gonic/gin"
	"testing"
)

// The WeCom gate follow-up flag (plan D5) is per bot, off by default, and
// refused on other channels.
func TestWeComBotSaveGateFollowUp(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	nh := &notificationHandlers{deps: &deps{repo: f.s, engine: f.e}, service: notification.New(f.s)}
	nh.service.Interactions.RegisterChannel(stubChannel{botinteraction.ChannelDingTalk})
	call := func(method, path string, body map[string]any, h gin.HandlerFunc, params map[string]string) (int, map[string]any) {
		rec := cvBDirectHandlerRequest(t, f, method, path, body, h, params, true)
		var out map[string]any
		json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	code, out := call(http.MethodPost, "/api/notification-bots", map[string]any{"projectId": "platform", "name": "WeCom", "channel": "wecom", "botId": "wecom-app", "secret": "s", "enabled": true}, nh.bots, nil)
	if code != 200 || out["gateFollowUp"] != nil {
		t.Fatalf("default = %d %v", code, out)
	}
	id := out["id"].(string)
	stored, _ := f.s.NotificationBot(id)
	update := map[string]any{"projectId": "platform", "name": "WeCom", "channel": "wecom", "botId": "wecom-app", "enabled": true, "gateFollowUp": true, "configVersion": stored.ConfigVersion}
	if code, out = call(http.MethodPut, "/api/notification-bots/"+id, update, nh.bot, map[string]string{"id": id}); code != 200 || out["gateFollowUp"] != true {
		t.Fatalf("enable = %d %v", code, out)
	}
	// Omitting the field keeps it; false turns it off.
	stored, _ = f.s.NotificationBot(id)
	delete(update, "gateFollowUp")
	update["configVersion"] = stored.ConfigVersion
	if code, _ = call(http.MethodPut, "/api/notification-bots/"+id, update, nh.bot, map[string]string{"id": id}); code != 200 {
		t.Fatalf("rename = %d", code)
	}
	if stored, _ = f.s.NotificationBot(id); !stored.GateFollowUp {
		t.Fatal("follow-up flag lost on a save without the field")
	}
	update["gateFollowUp"], update["configVersion"] = false, stored.ConfigVersion
	if code, _ = call(http.MethodPut, "/api/notification-bots/"+id, update, nh.bot, map[string]string{"id": id}); code != 200 {
		t.Fatalf("disable = %d", code)
	}
	if stored, _ = f.s.NotificationBot(id); stored.GateFollowUp {
		t.Fatal("follow-up flag still on")
	}
	ding := map[string]any{"projectId": "platform", "name": "钉钉", "channel": "dingtalk", "botId": "ding-app", "secret": "good", "enabled": true, "tenantKey": "ding-corp", "gateFollowUp": true}
	if code, _ = call(http.MethodPost, "/api/notification-bots", ding, nh.bots, nil); code != 400 {
		t.Fatalf("DingTalk follow-up = %d", code)
	}
}
