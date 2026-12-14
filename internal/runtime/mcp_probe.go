package runtime

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"agentflow/internal/domain"
)

// DefaultMCPProbeTimeout bounds each HTTP MCP probe before an agent starts.
const DefaultMCPProbeTimeout = 8 * time.Second

var mcpProbeClient = &http.Client{}

type mcpProbeResult struct {
	rejected string   // why the server refused the run's credentials
	note     string   // a refusal the agent's CLI may still get past
	tools    []string // tool names the server listed
}

// CheckHTTPMCP checks every HTTP MCP server of the bundle before an agent
// starts, with the headers the agent's CLI will send:
//   - a server that rejects the run's credentials (HTTP 401 or 403 to an
//     Authorization header the run sends), or a platform-served server that
//     answers 401, is removed and marked unavailable. An agent CLI shows it as
//     "needs authentication"; left in place, the agent stops for a sign-in
//     and the run stalls on every retry. A server the run sends no
//     credentials to is kept with a warning: a CLI logged in on an execution
//     machine may hold its own OAuth sign-in for it;
//   - a server that answers lists its tools into ProbedTools, so the agent is
//     told the exact names to load (CLIs that defer MCP tools only find them
//     through a tool search by name).
//
// Network errors and other statuses keep the server unchanged: the check may
// run from a different network than the sandbox, and only a rejected
// credential is certain. The caller's bundle is not modified.
func CheckHTTPMCP(ctx context.Context, assets domain.AgentAssetBundle, timeout time.Duration) (domain.AgentAssetBundle, []string) {
	if timeout <= 0 {
		timeout = DefaultMCPProbeTimeout
	}
	results := make([]mcpProbeResult, len(assets.MCPServers))
	var wg sync.WaitGroup
	for i, server := range assets.MCPServers {
		if !probeableHTTPMCP(server) {
			continue
		}
		wg.Add(1)
		go func(i int, server domain.MCPServerDefinition) {
			defer wg.Done()
			results[i] = probeHTTPMCP(ctx, server, timeout)
		}(i, server)
	}
	wg.Wait()

	var warnings []string
	kept := make([]domain.MCPServerDefinition, 0, len(assets.MCPServers))
	for i, server := range assets.MCPServers {
		if results[i].note != "" {
			warnings = append(warnings, "MCP "+server.ID+": "+results[i].note)
		}
		if results[i].rejected == "" {
			if len(results[i].tools) > 0 {
				server.ProbedTools = results[i].tools
			}
			kept = append(kept, server)
			continue
		}
		assets.MarkMCPUnavailable(server.ID, results[i].rejected)
		warnings = append(warnings, "MCP "+server.ID+" unavailable: "+results[i].rejected+"; removed from this invocation")
	}
	assets.MCPServers = kept
	return assets, warnings
}

func probeableHTTPMCP(server domain.MCPServerDefinition) bool {
	if server.Transport != "http" || strings.TrimSpace(server.ID) == "" {
		return false
	}
	u := strings.ToLower(strings.TrimSpace(server.URL))
	return strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://")
}

type mcpProbeSession struct {
	url     string
	headers map[string]string
	id      string
}

func probeHTTPMCP(ctx context.Context, server domain.MCPServerDefinition, timeout time.Duration) mcpProbeResult {
	headers, err := httpMCPHeaders(server)
	if err != nil {
		return mcpProbeResult{}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	s := &mcpProbeSession{url: strings.TrimSpace(server.URL), headers: headers}
	status, _, err := s.post(ctx, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"loopforge-mcp-probe","version":"1"}}}`)
	if err != nil {
		return mcpProbeResult{}
	}
	_, sendsAuth := headerLookup(headers, "Authorization")
	switch status {
	case http.StatusUnauthorized:
		if sendsAuth {
			return mcpProbeResult{rejected: "HTTP 401: the server rejected this run's credentials"}
		}
		if isServedByPlatform(server) {
			return mcpProbeResult{rejected: "HTTP 401: the platform MCP has no token on this deployment (AGENTFLOW_PLATFORM_MCP_TOKEN)"}
		}
		return mcpProbeResult{note: "HTTP 401 with no credentials configured for this run; kept, the agent's CLI must sign in to it itself"}
	case http.StatusForbidden:
		if sendsAuth || isServedByPlatform(server) {
			return mcpProbeResult{rejected: "HTTP 403: the run's credentials are not allowed to use this server"}
		}
		return mcpProbeResult{note: "HTTP 403 with no credentials configured for this run; kept"}
	}
	if status >= 300 {
		return mcpProbeResult{}
	}
	defer s.close(ctx)
	_, _, _ = s.post(ctx, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	status, body, err := s.post(ctx, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if err != nil || status >= 300 {
		return mcpProbeResult{}
	}
	return mcpProbeResult{tools: parseMCPToolNames(body)}
}

func (s *mcpProbeSession) post(ctx context.Context, payload string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url, bytes.NewReader([]byte(payload)))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range s.headers {
		req.Header.Set(k, v)
	}
	if s.id != "" {
		req.Header.Set("Mcp-Session-Id", s.id)
	}
	resp, err := mcpProbeClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if id := resp.Header.Get("Mcp-Session-Id"); id != "" && s.id == "" {
		s.id = id
	}
	return resp.StatusCode, body, nil
}

func (s *mcpProbeSession) close(ctx context.Context) {
	if s.id == "" {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, s.url, nil)
	if err != nil {
		return
	}
	for k, v := range s.headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Mcp-Session-Id", s.id)
	if resp, err := mcpProbeClient.Do(req); err == nil {
		resp.Body.Close()
	}
}

// parseMCPToolNames reads a tools/list answer sent as plain JSON or as an SSE
// stream of "data:" lines.
func parseMCPToolNames(body []byte) []string {
	var payloads [][]byte
	if trimmed := bytes.TrimSpace(body); len(trimmed) > 0 && trimmed[0] == '{' {
		payloads = append(payloads, trimmed)
	} else {
		scanner := bufio.NewScanner(bytes.NewReader(body))
		scanner.Buffer(make([]byte, 0, 64<<10), 4<<20)
		for scanner.Scan() {
			if data, ok := strings.CutPrefix(scanner.Text(), "data:"); ok {
				payloads = append(payloads, []byte(strings.TrimSpace(data)))
			}
		}
	}
	for _, payload := range payloads {
		var msg struct {
			Result struct {
				Tools []struct {
					Name string `json:"name"`
				} `json:"tools"`
			} `json:"result"`
		}
		if json.Unmarshal(payload, &msg) != nil || len(msg.Result.Tools) == 0 {
			continue
		}
		names := make([]string, 0, len(msg.Result.Tools))
		for _, tool := range msg.Result.Tools {
			if name := strings.TrimSpace(tool.Name); name != "" {
				names = append(names, name)
			}
		}
		return names
	}
	return nil
}
