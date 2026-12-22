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

type dingtalkUpdateFake struct {
	mu      sync.Mutex
	tokens  int
	puts    int
	tokenOK bool
	body    map[string]any
	headers []string
	answer  func(w http.ResponseWriter, token string)
}

func newDingTalkUpdateServer(t *testing.T, f *dingtalkUpdateFake) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.0/oauth2/accessToken", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.tokens++
		n := f.tokens
		ok := f.tokenOK
		f.mu.Unlock()
		if !ok {
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]any{"code": "invalidClientSecret"})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"accessToken": "at-" + string(rune('0'+n)), "expireIn": 7200})
	})
	mux.HandleFunc("/v1.0/card/instances", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("method = %s", r.Method)
		}
		token := r.Header.Get("x-acs-dingtalk-access-token")
		f.mu.Lock()
		f.puts++
		f.body = map[string]any{}
		json.NewDecoder(r.Body).Decode(&f.body)
		f.headers = append(f.headers, token)
		a := f.answer
		f.mu.Unlock()
		a(w, token)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func dingtalkUpdateFixture(t *testing.T, f *dingtalkUpdateFake, id string) (*dingtalkChannel, domain.NotificationBot) {
	srv := newDingTalkUpdateServer(t, f)
	ch := newDingTalkChannel()
	ch.api = srv.URL
	bot := domain.NotificationBot{ID: id, Channel: domain.BotChannelDingTalk, BotID: "ding-app", CardTemplateID: "tpl.schema", CredentialVersion: 1}
	forgetDingTalkToken(bot)
	t.Cleanup(func() { forgetDingTalkToken(bot) })
	return ch, bot
}

var dingtalkSyncDelivery = domain.NotificationDelivery{ID: "d-1", SendKey: "generation-one-key", PlatformMessageID: "car-1"}

func TestDingTalkUpdateCardPutsResolvedParams(t *testing.T) {
	f := &dingtalkUpdateFake{tokenOK: true, answer: func(w http.ResponseWriter, _ string) {
		json.NewEncoder(w).Encode(map[string]any{"success": true, "result": true})
	}}
	ch, bot := dingtalkUpdateFixture(t, f, "cfg-ding-upd")
	card := testCard()
	card.Resolve(feishuResolution())
	res := ch.UpdateCard(context.Background(), bot, Credential{Secret: "s"}, dingtalkSyncDelivery, card, feishuResolution())
	if res.Outcome != CardUpdated {
		t.Fatalf("update = %+v", res)
	}
	// The instance edited is the one created at send time.
	sent := dingtalkCardTrack(OutboundMessage{SendKey: dingtalkSyncDelivery.SendKey, Card: &PushCard{DeliveryID: dingtalkSyncDelivery.ID}})
	if f.body["outTrackId"] != sent || sent != "d-1.generation-o" {
		t.Fatalf("outTrackId = %v want %s", f.body["outTrackId"], sent)
	}
	if opts, _ := f.body["cardUpdateOptions"].(map[string]any); opts["updateCardDataByKey"] != true {
		t.Fatalf("options = %v", f.body["cardUpdateOptions"])
	}
	params := f.body["cardData"].(map[string]any)["cardParamMap"].(map[string]any)
	for _, key := range PushCardKeys {
		if params["show_"+key] != "false" {
			t.Fatalf("show_%s = %v", key, params["show_"+key])
		}
	}
	if params["status"] != "Handled: approved; the flow continues by Alice (Web)" || !strings.HasPrefix(params["title"].(string), "Awaiting human confirmation") {
		t.Fatalf("params = %v", params)
	}
}

func TestDingTalkUpdateCardRefreshesTokenOnce(t *testing.T) {
	f := &dingtalkUpdateFake{tokenOK: true}
	f.answer = func(w http.ResponseWriter, token string) {
		if token == "at-1" {
			w.WriteHeader(401)
			json.NewEncoder(w).Encode(map[string]any{"code": "InvalidAuthentication"})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"success": true})
	}
	ch, bot := dingtalkUpdateFixture(t, f, "cfg-ding-refresh")
	res := ch.UpdateCard(context.Background(), bot, Credential{Secret: "s"}, dingtalkSyncDelivery, nil, feishuResolution())
	if res.Outcome != CardUpdated || f.tokens != 2 || f.puts != 2 || f.headers[1] != "at-2" {
		t.Fatalf("refresh = %+v tokens=%d puts=%d headers=%v", res, f.tokens, f.puts, f.headers)
	}
	// A token still refused after the refresh: retry later, no third call.
	f.answer = func(w http.ResponseWriter, _ string) { w.WriteHeader(401) }
	f.tokens, f.puts = 0, 0
	forgetDingTalkToken(bot)
	res = ch.UpdateCard(context.Background(), bot, Credential{Secret: "s"}, dingtalkSyncDelivery, nil, feishuResolution())
	if res.Outcome != CardUpdateRetryable || f.puts != 2 || f.tokens != 2 {
		t.Fatalf("refresh failed = %+v tokens=%d puts=%d", res, f.tokens, f.puts)
	}
}

func TestDingTalkUpdateCardClassification(t *testing.T) {
	f := &dingtalkUpdateFake{tokenOK: true}
	ch, bot := dingtalkUpdateFixture(t, f, "cfg-ding-cls")
	cases := []struct {
		name   string
		answer func(http.ResponseWriter, string)
		want   CardUpdateOutcome
	}{
		{"unknown instance", func(w http.ResponseWriter, _ string) {
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]any{"code": "param.cardInstanceNotExist"})
		}, CardUpdatePermanent},
		{"refused in body", func(w http.ResponseWriter, _ string) {
			json.NewEncoder(w).Encode(map[string]any{"success": false})
		}, CardUpdatePermanent},
		{"server error", func(w http.ResponseWriter, _ string) { w.WriteHeader(502) }, CardUpdateRetryable},
		{"rate limited", func(w http.ResponseWriter, _ string) { w.WriteHeader(429) }, CardUpdateRetryable},
		{"permission denied", func(w http.ResponseWriter, _ string) {
			w.WriteHeader(403)
			json.NewEncoder(w).Encode(map[string]any{"code": "Forbidden.AccessDenied.AccessTokenPermissionDenied"})
		}, CardUpdatePermanent},
	}
	for _, tc := range cases {
		f.answer = tc.answer
		f.mu.Lock()
		f.tokens, f.puts = 0, 0
		f.mu.Unlock()
		res := ch.UpdateCard(context.Background(), bot, Credential{Secret: "s"}, dingtalkSyncDelivery, nil, feishuResolution())
		if res.Outcome != tc.want || res.SafeDetail == "" {
			t.Errorf("%s = %+v", tc.name, res)
		}
		// Only an expired token is refreshed; every other answer is one call.
		if f.puts != 1 {
			t.Errorf("%s: puts = %d, want 1", tc.name, f.puts)
		}
	}
	if res := ch.UpdateCard(context.Background(), bot, Credential{Secret: "s"}, dingtalkSyncDelivery, nil, feishuResolution()); !strings.Contains(res.SafeDetail, "AccessTokenPermissionDenied") {
		t.Fatalf("permission detail = %+v", res)
	}
	if !ch.CanUpdateCard(bot) || ch.CanUpdateCard(domain.NotificationBot{Channel: domain.BotChannelDingTalk}) {
		t.Fatal("CanUpdateCard must follow the card template")
	}
	if res := ch.UpdateCard(context.Background(), bot, Credential{Secret: "s"}, domain.NotificationDelivery{ID: "d-2"}, nil, feishuResolution()); res.Outcome != CardUpdatePermanent {
		t.Fatalf("no send key = %+v", res)
	}
	noTemplate := bot
	noTemplate.CardTemplateID = ""
	if res := ch.UpdateCard(context.Background(), noTemplate, Credential{Secret: "s"}, dingtalkSyncDelivery, nil, feishuResolution()); res.Outcome != CardUpdateUnsupported {
		t.Fatalf("text notification = %+v", res)
	}
	// Rejected credentials cannot be fixed by retrying.
	f.tokenOK = false
	forgetDingTalkToken(bot)
	if res := ch.UpdateCard(context.Background(), bot, Credential{Secret: "bad"}, dingtalkSyncDelivery, nil, feishuResolution()); res.Outcome != CardUpdatePermanent {
		t.Fatalf("bad credential = %+v", res)
	}
}
