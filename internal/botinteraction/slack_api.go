package botinteraction

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// slackAPI is a minimal Slack Web API client over net/http. The base URL is
// injectable so tests run against httptest. Slack answers most failures
// with HTTP 200 and {"ok":false,"error":"..."}, so callers check the body.
type slackAPI struct {
	base string
	http *http.Client
}

const (
	slackDefaultAPI  = "https://slack.com/api"
	slackMaxResponse = 256 << 10
	slackUserAgent   = "LoopForgeBot (https://github.com/loopforge, 1)"
)

func newSlackAPI(base string) *slackAPI {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		base = slackDefaultAPI
	}
	return &slackAPI{
		base: base,
		http: &http.Client{Timeout: sendTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
}

// slackAPIError is a Web API failure. Code is Slack's error string
// ("invalid_auth", "ratelimited", …) or an HTTP status; it never carries a
// token.
type slackAPIError struct {
	Method     string
	Status     int
	Code       string
	RetryAfter time.Duration
}

func (e *slackAPIError) Error() string {
	if e.Code != "" {
		return "Slack " + e.Method + " failed (" + e.Code + ")"
	}
	return "Slack " + e.Method + " failed (HTTP " + strconv.Itoa(e.Status) + ")"
}

// slackTransportError is a request that produced no Slack answer. Dial
// reports whether it failed before anything was written.
type slackTransportError struct {
	Method string
	Dial   bool
}

func (e *slackTransportError) Error() string {
	return "Slack " + e.Method + " temporarily unavailable; try again later"
}

// call POSTs a JSON body to a Web API method with token and decodes the
// answer into out. It returns *slackAPIError for ok:false or non-2xx and
// *slackTransportError when Slack could not be reached.
func (a *slackAPI) call(ctx context.Context, method, token string, body any, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.base+"/"+method, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", slackUserAgent)
	resp, err := a.http.Do(req)
	if err != nil {
		return &slackTransportError{Method: method, Dial: dialFailure(err)}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, slackMaxResponse))
	if err != nil {
		return &slackTransportError{Method: method}
	}
	var envelope struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	decodeErr := json.Unmarshal(data, &envelope)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || decodeErr != nil || !envelope.OK {
		apiErr := &slackAPIError{Method: method, Status: resp.StatusCode, Code: slackErrorCode(envelope.Error)}
		if resp.StatusCode == http.StatusTooManyRequests && apiErr.Code == "" {
			apiErr.Code = "ratelimited"
		}
		if secs, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && secs > 0 {
			apiErr.RetryAfter = time.Duration(secs) * time.Second
		}
		return apiErr
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return &slackAPIError{Method: method, Status: resp.StatusCode, Code: "invalid_response"}
		}
	}
	return nil
}

// slackErrorCode keeps Slack error strings short and token free: they are
// fixed snake_case identifiers, so anything else is dropped.
func slackErrorCode(code string) string {
	code = strings.TrimSpace(code)
	if len(code) > 64 {
		return ""
	}
	for _, r := range code {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return ""
		}
	}
	return code
}

func dialFailure(err error) bool {
	var op *net.OpError
	var dns *net.DNSError
	return (errors.As(err, &op) && op.Op == "dial") || errors.As(err, &dns)
}

// slackAuth is the auth.test answer for a bot token.
type slackAuth struct {
	TeamID string `json:"team_id"`
	Team   string `json:"team"`
	UserID string `json:"user_id"`
	BotID  string `json:"bot_id"`
}

func (a *slackAPI) authTest(ctx context.Context, botToken string) (slackAuth, error) {
	var out slackAuth
	err := a.call(ctx, "auth.test", botToken, map[string]any{}, &out)
	return out, err
}

// botAppID returns the App ID of a bot user (bots.info, scope users:read).
func (a *slackAPI) botAppID(ctx context.Context, botToken, botID string) (string, error) {
	var out struct {
		Bot struct {
			AppID string `json:"app_id"`
		} `json:"bot"`
	}
	if err := a.call(ctx, "bots.info", botToken, map[string]any{"bot": botID}, &out); err != nil {
		return "", err
	}
	return out.Bot.AppID, nil
}

// connectionsOpen returns a fresh Socket Mode WebSocket URL for the app token.
func (a *slackAPI) connectionsOpen(ctx context.Context, appToken string) (string, error) {
	var out struct {
		URL string `json:"url"`
	}
	if err := a.call(ctx, "apps.connections.open", appToken, map[string]any{}, &out); err != nil {
		return "", err
	}
	if strings.TrimSpace(out.URL) == "" {
		return "", &slackAPIError{Method: "apps.connections.open", Code: "invalid_response"}
	}
	return out.URL, nil
}

// postMessage posts text to a channel, threaded under threadTS when set,
// and returns the ts of the new message.
func (a *slackAPI) postMessage(ctx context.Context, botToken, channel, threadTS, text string) (string, error) {
	body := map[string]any{"channel": channel, "text": text, "unfurl_links": false, "unfurl_media": false}
	if threadTS != "" {
		body["thread_ts"] = threadTS
	}
	var out struct {
		TS string `json:"ts"`
	}
	err := a.call(ctx, "chat.postMessage", botToken, body, &out)
	return out.TS, err
}

// postResponseURL answers a slash command through its response_url
// (ephemeral: only the invoking user sees it). The URL authorizes itself;
// no token is sent.
func (a *slackAPI) postResponseURL(ctx context.Context, target, text string) error {
	raw, _ := json.Marshal(map[string]any{"response_type": "ephemeral", "replace_original": false, "text": text})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(raw))
	if err != nil {
		return &slackTransportError{Method: "response_url", Dial: true}
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", slackUserAgent)
	resp, err := a.http.Do(req)
	if err != nil {
		return &slackTransportError{Method: "response_url", Dial: dialFailure(err)}
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, slackMaxResponse))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var envelope struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &envelope)
		code := slackErrorCode(envelope.Error)
		if code == "" {
			code = slackErrorCode(strings.TrimSpace(string(data)))
		}
		return &slackAPIError{Method: "response_url", Status: resp.StatusCode, Code: code}
	}
	return nil
}

// slackResponseURLAllowed accepts only Slack-issued https response URLs; the
// injected test base host is allowed when insecure is set.
func slackResponseURLAllowed(raw string, insecure bool) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	if insecure {
		return u.Scheme == "http" || u.Scheme == "https"
	}
	host := strings.ToLower(u.Hostname())
	return u.Scheme == "https" && (host == "slack.com" || strings.HasSuffix(host, ".slack.com"))
}

// slackSendResult classifies a send error by delivery evidence.
func slackSendResult(err error) SendResult {
	if err == nil {
		return SendResult{Outcome: Delivered}
	}
	var transport *slackTransportError
	if errors.As(err, &transport) {
		if transport.Dial {
			return SendResult{Outcome: NotDelivered, Code: "dial_failed", Retryable: true, SafeDetail: "cannot connect to Slack"}
		}
		return SendResult{Outcome: Unknown, Code: "transport", SafeDetail: "Slack reply request returned no result"}
	}
	var apiErr *slackAPIError
	if errors.As(err, &apiErr) {
		switch {
		case apiErr.Code == "ratelimited" || apiErr.Status == http.StatusTooManyRequests:
			return SendResult{Outcome: NotDelivered, Code: "429", Retryable: true, SafeDetail: "Slack rate limited; retry later"}
		case apiErr.Status >= 500:
			return SendResult{Outcome: Unknown, Code: strconv.Itoa(apiErr.Status), SafeDetail: "Slack returned a server error; delivery unknown"}
		case apiErr.Code == "expired_url" || apiErr.Code == "used_url":
			return SendResult{Outcome: Rejected, Code: "route_expired", SafeDetail: "session reply authorization expired"}
		}
		code := apiErr.Code
		if code == "" {
			code = strconv.Itoa(apiErr.Status)
		}
		return SendResult{Outcome: Rejected, Code: truncate(code, 64), SafeDetail: fmt.Sprintf("Slack rejected this reply (%s)", code)}
	}
	return SendResult{Outcome: Unknown, Code: "transport", SafeDetail: "Slack reply request returned no result"}
}
