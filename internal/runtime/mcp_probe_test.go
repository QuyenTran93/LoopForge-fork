package runtime

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/locale"
)

func TestCheckHTTPMCP(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer good" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="AgentFlow"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodPost {
			return
		}
		body, _ := io.ReadAll(r.Body)
		switch {
		case strings.Contains(string(body), `"initialize"`):
			w.Header().Set("Mcp-Session-Id", "s1")
			w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
		case strings.Contains(string(body), `"tools/list"`):
			if r.Header.Get("Mcp-Session-Id") != "s1" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.Write([]byte("event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{\"tools\":[{\"name\":\"issues_list\"},{\"name\":\"issues_save\"}]}}\n\n"))
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	defer ok.Close()
	forbidden := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer forbidden.Close()
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer broken.Close()

	in := domain.AgentAssetBundle{MCPServers: []domain.MCPServerDefinition{
		{ID: "keyed-copy", Transport: "http", URL: ok.URL, Headers: map[string]string{"Authorization": "Bearer good"}},
		{ID: domain.PlatformMCPServerID, Transport: "http", URL: ok.URL},
		{ID: "wrong-token", Transport: "http", URL: ok.URL, Headers: map[string]string{"Authorization": "Bearer bad"}},
		{ID: "forbidden", Transport: "http", URL: forbidden.URL, Headers: map[string]string{"Authorization": "Bearer x"}},
		{ID: "cli-oauth", Transport: "http", URL: ok.URL},
		{ID: "flaky", Transport: "http", URL: broken.URL},
		{ID: "unreachable", Transport: "http", URL: "http://127.0.0.1:1/mcp"},
		{ID: "stdio", Command: "true"},
	}}
	got, warnings := CheckHTTPMCP(context.Background(), in, 0)

	var ids []string
	for _, server := range got.MCPServers {
		ids = append(ids, server.ID)
	}
	if strings.Join(ids, ",") != "keyed-copy,cli-oauth,flaky,unreachable,stdio" {
		t.Fatalf("kept = %v", ids)
	}
	if strings.Join(got.MissingMCPServers, ",") != domain.PlatformMCPServerID+",wrong-token,forbidden" || len(warnings) != 4 {
		t.Fatalf("missing = %v, warnings = %v", got.MissingMCPServers, warnings)
	}
	if !strings.Contains(got.UnavailableMCPReasons[domain.PlatformMCPServerID], "AGENTFLOW_PLATFORM_MCP_TOKEN") ||
		!strings.Contains(got.UnavailableMCPReasons["wrong-token"], "rejected") {
		t.Fatalf("reasons = %v", got.UnavailableMCPReasons)
	}
	// A server the run sends no credentials to may be signed in by the CLI
	// itself (runner login): kept, with a warning.
	var noted bool
	for _, w := range warnings {
		noted = noted || strings.Contains(w, "cli-oauth") && strings.Contains(w, "kept")
	}
	if !noted {
		t.Fatalf("no warning for the kept server: %v", warnings)
	}
	if len(got.Rules) != 1 || got.Rules[0].ID != domain.MissingMCPRuleID {
		t.Fatalf("rules = %#v", got.Rules)
	}
	if tools := got.MCPServers[0].ProbedTools; strings.Join(tools, ",") != "issues_list,issues_save" {
		t.Fatalf("probed tools = %v", tools)
	}
	hint := mcpUsageHint("claude-code", got.MCPServers, locale.English)
	if !strings.Contains(hint, "mcp__keyed-copy__issues_list") || !strings.Contains(hint, "select:") {
		t.Fatalf("hint does not name the tools: %s", hint)
	}
	if len(in.MCPServers) != 8 || len(in.Rules) != 0 || in.MCPServers[0].ProbedTools != nil {
		t.Fatal("caller's bundle modified")
	}
}
