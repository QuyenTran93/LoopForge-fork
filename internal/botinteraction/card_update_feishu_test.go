package botinteraction

import (
	"agentflow/internal/domain"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func feishuResolution() domain.GateCardResolution {
	return domain.GateCardResolution{Outcome: domain.CardOutcomeApproved, Actor: domain.RunActor{Kind: domain.RunActorUser, Name: "Alice", Channel: "web"}, Language: "en"}
}

// feishuPatchServer fakes the token and message PATCH endpoints. answer
// writes the PATCH response.
func feishuPatchServer(t *testing.T, answer *func(http.ResponseWriter)) (*httptest.Server, *[]string, *[]string) {
	t.Helper()
	var mu sync.Mutex
	paths, contents := []string{}, []string{}
	mux := http.NewServeMux()
	mux.HandleFunc("/open-apis/auth/v3/tenant_access_token/internal", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "t", "expire": 7200})
	})
	mux.HandleFunc("/open-apis/im/v1/messages/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch {
			t.Errorf("method = %s", r.Method)
		}
		var body struct {
			Content string `json:"content"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		paths, contents = append(paths, r.URL.Path), append(contents, body.Content)
		a := *answer
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		a(w)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &paths, &contents
}

func TestFeishuUpdateCardPatchesResolvedCard(t *testing.T) {
	answer := func(w http.ResponseWriter) { json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "ok"}) }
	srv, paths, contents := feishuPatchServer(t, &answer)
	ch := newFeishuChannel()
	ch.base = srv.URL
	bot := domain.NotificationBot{ID: "cfg-upd", Channel: domain.BotChannelFeishu, BotID: "cli_update_ok"}
	delivery := domain.NotificationDelivery{ID: "d-1", PlatformMessageID: "om_sent"}
	card := testCard()
	card.Resolve(feishuResolution())
	res := ch.UpdateCard(context.Background(), bot, Credential{Secret: "s"}, delivery, card, feishuResolution())
	if res.Outcome != CardUpdated {
		t.Fatalf("update = %+v", res)
	}
	if len(*paths) != 1 || (*paths)[0] != "/open-apis/im/v1/messages/om_sent" {
		t.Fatalf("paths = %v", *paths)
	}
	content := (*contents)[0]
	if strings.Contains(content, `"tag":"action"`) || strings.Contains(content, "af_action") {
		t.Fatalf("resolved card still has actions: %s", content)
	}
	if !strings.Contains(content, `"update_multi":true`) || !strings.Contains(content, "Handled: approved; the flow continues by Alice (Web)") || !strings.Contains(content, `"tag":"note"`) {
		t.Fatalf("resolved card = %s", content)
	}
	// A second sync writes the identical card (idempotent).
	ch.UpdateCard(context.Background(), bot, Credential{Secret: "s"}, delivery, card, feishuResolution())
	if (*contents)[1] != content {
		t.Fatal("repeated sync changed the card")
	}
}

func TestFeishuUpdateCardClassification(t *testing.T) {
	var answer func(http.ResponseWriter)
	srv, _, _ := feishuPatchServer(t, &answer)
	ch := newFeishuChannel()
	ch.base = srv.URL
	bot := domain.NotificationBot{ID: "cfg-upd-c", Channel: domain.BotChannelFeishu, BotID: "cli_update_cls"}
	delivery := domain.NotificationDelivery{ID: "d-1", PlatformMessageID: "om_sent"}
	cases := []struct {
		name   string
		answer func(http.ResponseWriter)
		want   CardUpdateOutcome
	}{
		{"not shared / expired", func(w http.ResponseWriter) {
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]any{"code": 230031, "msg": "message can not be updated"})
		}, CardUpdatePermanent},
		{"server error", func(w http.ResponseWriter) {
			w.WriteHeader(500)
			json.NewEncoder(w).Encode(map[string]any{"code": 1500, "msg": "internal"})
		}, CardUpdateRetryable},
		{"rate limited", func(w http.ResponseWriter) {
			w.WriteHeader(429)
			json.NewEncoder(w).Encode(map[string]any{"code": 99991400, "msg": "too many"})
		}, CardUpdateRetryable},
		{"frequency code", func(w http.ResponseWriter) {
			json.NewEncoder(w).Encode(map[string]any{"code": 230020, "msg": "frequency"})
		}, CardUpdateRetryable},
	}
	for _, tc := range cases {
		answer = tc.answer
		res := ch.UpdateCard(context.Background(), bot, Credential{Secret: "s"}, delivery, nil, feishuResolution())
		if res.Outcome != tc.want || res.SafeDetail == "" || strings.Contains(res.SafeDetail, "s\"") {
			t.Errorf("%s = %+v", tc.name, res)
		}
	}
	answer = func(w http.ResponseWriter) {
		w.WriteHeader(400)
		json.NewEncoder(w).Encode(map[string]any{"code": 230031})
	}
	if res := ch.UpdateCard(context.Background(), bot, Credential{Secret: "s"}, delivery, nil, feishuResolution()); !strings.Contains(res.SafeDetail, "code 230031") {
		t.Fatalf("detail = %q", res.SafeDetail)
	}
	if res := ch.UpdateCard(context.Background(), bot, Credential{Secret: "s"}, domain.NotificationDelivery{ID: "d-2"}, nil, feishuResolution()); res.Outcome != CardUpdatePermanent {
		t.Fatalf("no message id = %+v", res)
	}
	// The SDK cannot reach Feishu: retry later.
	srv.Close()
	if res := ch.UpdateCard(context.Background(), domain.NotificationBot{ID: "cfg-upd-x", BotID: "cli_update_down"}, Credential{Secret: "s"}, delivery, nil, feishuResolution()); res.Outcome != CardUpdateRetryable {
		t.Fatalf("transport = %+v", res)
	}
}
