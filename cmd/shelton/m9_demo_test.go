package main

// M9 gate demo: the real binary drives one standalone chat turn through a
// scripted provider, a loopback SearXNG-compatible search endpoint and a
// Streamable HTTP MCP server:
//
//	Web search      web_search calls the configured provider and returns
//	                normalized results to the model.
//	MCP HTTP        mcp__remote__ping is discovered and called over Streamable
//	                HTTP with a configured bearer header.
//	SSRF            web_extract rejects a metadata/loopback URL before dialing.
//	Audit           web query strings and fetched content do not enter JSONL.
//	Zero migration  schema still v5; a v1.4.0 binary opens the same profile
//	                after the new configuration keys are removed.
//
// Everything runs on temporary home/workspace directories and loopback
// listeners.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"shelton/internal/app"
	"shelton/internal/model"
)

const (
	m9APIKey    = "sk-m9-do-not-leak-3e1d7c"
	m9Query     = "m9 query"
	m9MCPSecret = "m9-mcp-secret"
	m9Marker    = "m9 final"
)

type m9WireToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type m9WireMessage struct {
	Role       string           `json:"role"`
	Content    string           `json:"content"`
	Name       string           `json:"name,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
	ToolCalls  []m9WireToolCall `json:"tool_calls,omitempty"`
}

type m9ProviderRequest struct {
	messages []m9WireMessage
	tools    []string
}

// m9Provider scripts four model calls: web_search, MCP HTTP, a blocked
// web_extract, then the final answer.
type m9Provider struct {
	*httptest.Server

	mu       sync.Mutex
	requests []m9ProviderRequest
}

func newM9Provider(t *testing.T) *m9Provider {
	t.Helper()
	provider := &m9Provider{}
	provider.Server = httptest.NewServer(http.HandlerFunc(provider.handle))
	t.Cleanup(provider.Server.Close)
	return provider
}

func (p *m9Provider) handle(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+m9APIKey {
		http.Error(w, "missing test API key", http.StatusUnauthorized)
		return
	}
	var wire struct {
		Model    string `json:"model"`
		Messages []m9WireMessage
		Tools    []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
		http.Error(w, "bad request body", http.StatusBadRequest)
		return
	}
	names := make([]string, 0, len(wire.Tools))
	for _, item := range wire.Tools {
		names = append(names, item.Function.Name)
	}
	p.mu.Lock()
	p.requests = append(p.requests, m9ProviderRequest{messages: wire.Messages, tools: names})
	step := len(p.requests)
	p.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	switch step {
	case 1:
		writeM9ToolCall(w, "call-m9-search", "web_search", `{"query":"`+m9Query+`"}`)
	case 2:
		writeM9ToolCall(w, "call-m9-mcp", "mcp__remote__ping", `{}`)
	case 3:
		writeM9ToolCall(w, "call-m9-extract", "web_extract", `{"url":"http://169.254.169.254/latest/meta-data?token=m9-secret"}`)
	default:
		fmt.Fprintf(w, `{
			"id": "chatcmpl-m9-%d",
			"model": "test-model",
			"choices": [{"index": 0, "message": {"role": "assistant", "content": %q}, "finish_reason": "stop"}],
			"usage": {"prompt_tokens": 10, "completion_tokens": 3, "total_tokens": 13}
		}`, step, m9Marker)
	}
}

func writeM9ToolCall(w http.ResponseWriter, id, name, arguments string) {
	payload := map[string]any{
		"id":    "chatcmpl-m9-tool",
		"model": "test-model",
		"choices": []map[string]any{{
			"index": 0,
			"message": map[string]any{
				"role":    "assistant",
				"content": nil,
				"tool_calls": []map[string]any{{
					"id":   id,
					"type": "function",
					"function": map[string]string{
						"name":      name,
						"arguments": arguments,
					},
				}},
			},
			"finish_reason": "tool_calls",
		}},
		"usage": map[string]int{"prompt_tokens": 10, "completion_tokens": 2, "total_tokens": 12},
	}
	_ = json.NewEncoder(w).Encode(payload)
}

func (p *m9Provider) snapshot() []m9ProviderRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]m9ProviderRequest, len(p.requests))
	copy(out, p.requests)
	return out
}

func newM9SearchServer(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("q") != m9Query {
			t.Errorf("search query = %q, want %q", r.URL.Query().Get("q"), m9Query)
		}
		if r.URL.Query().Get("format") != "json" {
			t.Errorf("search format = %q, want json", r.URL.Query().Get("format"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{{
				"title":   "M9 Search Result",
				"url":     "https://example.com/m9",
				"content": "m9 snippet",
				"engine":  "test",
			}},
		})
	}))
	t.Cleanup(server.Close)
	return server
}

func newM9MCPServer(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+m9MCPSecret {
			http.Error(w, "missing MCP auth", http.StatusUnauthorized)
			return
		}
		var request struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
		}
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &request); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		switch request.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "m9-session")
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-06-18","capabilities":{},"serverInfo":{"name":"m9","version":"1"}}}`, string(request.ID))
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"ping","description":"Ping the MCP server","inputSchema":{"type":"object","additionalProperties":false}}]}}`, string(request.ID))
		case "tools/call":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"m9 remote pong"}],"isError":false}}`, string(request.ID))
		default:
			http.Error(w, "unknown method", http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func m9WriteConfig(t *testing.T, home, providerURL, searchURL, mcpURL string) {
	t.Helper()
	config := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: %q
    api_key_env: E2E_API_KEY
web:
  enabled: true
  search:
    provider: searxng
    base_url: %q
mcp:
  servers:
    remote:
      enabled: true
      transport: http
      url: %q
      headers:
        Authorization: 'Bearer m9-mcp-secret'
approvals:
  mode: off
logging:
  level: warn
  format: text
  file: '${SHELTON_HOME}/logs/shelton.log'
  audit_file: '${SHELTON_HOME}/logs/audit.jsonl'
`, providerURL, searchURL, mcpURL)
	writeE2EFile(t, filepath.Join(home, "config.yaml"), config, 0o600)
	writeE2EFile(t, filepath.Join(home, ".env"), "E2E_API_KEY="+m9APIKey+"\n", 0o600)
}

func m9WriteV14Config(t *testing.T, home, providerURL string) string {
	t.Helper()
	path := filepath.Join(home, "config-v14.yaml")
	config := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: %q
    api_key_env: E2E_API_KEY
logging:
  level: warn
  format: text
  file: '${SHELTON_HOME}/logs/shelton.log'
`, providerURL)
	writeE2EFile(t, path, config, 0o600)
	return path
}

func readM9Audit(t *testing.T, home string) string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(home, "logs", "audit-*.jsonl"))
	if err != nil {
		t.Fatalf("glob audit: %v", err)
	}
	var builder strings.Builder
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read audit %s: %v", file, err)
		}
		builder.Write(data)
	}
	return builder.String()
}

func TestM9GateDemo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("M9 gate demo uses loopback listeners and Unix process assumptions")
	}
	if testing.Short() {
		t.Skip("M9 gate demo builds and runs the real binary")
	}
	home := t.TempDir()
	provider := newM9Provider(t)
	search := newM9SearchServer(t)
	mcpServer := newM9MCPServer(t)
	m9WriteConfig(t, home, provider.URL, search.URL, mcpServer.URL)

	binary := buildE2EBinary(t)
	run := runE2EBinary(t, binary, home, "please search\n", "chat", "-q", "--home", home)
	if run.code != 0 {
		t.Fatalf("chat exit = %d\nstdout:\n%s\nstderr:\n%s", run.code, run.stdout, run.stderr)
	}
	if !strings.Contains(run.stdout, m9Marker) {
		t.Fatalf("stdout does not contain final marker:\n%s", run.stdout)
	}

	requests := provider.snapshot()
	if len(requests) < 4 {
		t.Fatalf("provider requests = %d, want at least 4", len(requests))
	}
	firstTools := make(map[string]bool, len(requests[0].tools))
	for _, name := range requests[0].tools {
		firstTools[name] = true
	}
	for _, name := range []string{"web_extract", "web_search", "mcp__remote__ping"} {
		if !firstTools[name] {
			t.Fatalf("tool %q was not advertised: %v", name, requests[0].tools)
		}
	}
	finalMessages := requests[len(requests)-1].messages
	callNames := make(map[string]string)
	for _, message := range finalMessages {
		for _, call := range message.ToolCalls {
			callNames[call.ID] = call.Function.Name
		}
	}
	seen := map[string]string{}
	for _, message := range finalMessages {
		if message.Role == "tool" {
			seen[callNames[message.ToolCallID]] = message.Content
		}
	}
	if !strings.Contains(seen["web_search"], "M9 Search Result") {
		t.Fatalf("search tool result = %q", seen["web_search"])
	}
	if !strings.Contains(seen["mcp__remote__ping"], "m9 remote pong") {
		t.Fatalf("MCP tool result = %q", seen["mcp__remote__ping"])
	}
	if !strings.Contains(seen["web_extract"], "URL_REJECTED") && !strings.Contains(seen["web_extract"], "blocked by network policy") {
		t.Fatalf("web_extract SSRF result = %q", seen["web_extract"])
	}

	audit := readM9Audit(t, home)
	if audit == "" {
		t.Fatal("audit file is empty")
	}
	for _, forbidden := range []string{m9Query, "m9-secret", "M9 Search Result", m9MCPSecret} {
		if strings.Contains(audit, forbidden) {
			t.Fatalf("audit leaked %q:\n%s", forbidden, audit)
		}
	}
	for _, name := range []string{`"tool.call"`, "web_search", "web_extract", "mcp__remote__ping"} {
		if !strings.Contains(audit, name) {
			t.Fatalf("audit is missing %q:\n%s", name, audit)
		}
	}

	doctor := runE2EBinary(t, binary, home, "", "doctor", "--home", home, "--json")
	if doctor.code != 0 {
		t.Fatalf("doctor exit = %d\nstdout:\n%s\nstderr:\n%s", doctor.code, doctor.stdout, doctor.stderr)
	}
	var report app.DoctorReport
	if err := json.Unmarshal([]byte(doctor.stdout), &report); err != nil {
		t.Fatalf("decode doctor: %v\n%s", err, doctor.stdout)
	}
	if report.HasErrors() {
		t.Fatalf("doctor errors: %+v", report.Checks)
	}
	schemaCurrent := false
	for _, check := range report.Checks {
		if check.Name == "migrations" && strings.Contains(check.Detail, currentSchemaDetail(t)) {
			schemaCurrent = true
		}
	}
	if !schemaCurrent {
		t.Fatalf("doctor does not see current schema: %+v", report.Checks)
	}
}

func TestM9VersionInterop(t *testing.T) {
	skipInteropForSchema(t)
	v14 := strings.TrimSpace(os.Getenv("SHELTON_M9_V14_BIN"))
	if v14 == "" {
		t.Skip("SHELTON_M9_V14_BIN not set")
	}
	home := t.TempDir()
	provider := newM9Provider(t)
	search := newM9SearchServer(t)
	mcpServer := newM9MCPServer(t)
	m9WriteConfig(t, home, provider.URL, search.URL, mcpServer.URL)
	v14Config := m9WriteV14Config(t, home, provider.URL)

	current := buildE2EBinary(t)
	run := runE2EBinary(t, current, home, "please search\n", "chat", "-q", "--home", home)
	if run.code != 0 {
		t.Fatalf("current chat exit = %d\nstdout:\n%s\nstderr:\n%s", run.code, run.stdout, run.stderr)
	}

	doctor := runE2EBinary(t, v14, home, "", "doctor", "--home", home, "--config", v14Config, "--json")
	if doctor.code != 0 {
		t.Fatalf("v1.4 doctor exit = %d\nstdout:\n%s\nstderr:\n%s", doctor.code, doctor.stdout, doctor.stderr)
	}
	var report app.DoctorReport
	if err := json.Unmarshal([]byte(doctor.stdout), &report); err != nil {
		t.Fatalf("decode v1.4 doctor: %v\n%s", err, doctor.stdout)
	}
	if report.HasErrors() {
		t.Fatalf("v1.4 doctor errors: %+v", report.Checks)
	}

	searchResult := runE2EBinary(t, v14, home, "", "session", "search", m9Marker,
		"--home", home, "--config", v14Config, "--json")
	if searchResult.code != 0 {
		t.Fatalf("v1.4 search exit = %d\nstdout:\n%s\nstderr:\n%s",
			searchResult.code, searchResult.stdout, searchResult.stderr)
	}
	var result model.SessionSearchResult
	if err := json.Unmarshal([]byte(searchResult.stdout), &result); err != nil {
		t.Fatalf("decode v1.4 search: %v\n%s", err, searchResult.stdout)
	}
	if len(result.Hits) == 0 {
		t.Fatalf("v1.4 could not read the v1.5 message: %+v", result.Hits)
	}

	archive := filepath.Join(t.TempDir(), "v14-backup.tar.gz")
	backup := runE2EBinary(t, v14, home, "", "backup", "--home", home, "--config", v14Config,
		"--out", archive, "--json")
	if backup.code != 0 {
		t.Fatalf("v1.4 backup exit = %d\nstdout:\n%s\nstderr:\n%s",
			backup.code, backup.stdout, backup.stderr)
	}
	restore := runE2EBinary(t, current, home, "", "restore", "--from", archive, "--yes",
		"--home", home, "--json")
	if restore.code != 0 {
		t.Fatalf("v1.5 restore exit = %d\nstdout:\n%s\nstderr:\n%s",
			restore.code, restore.stdout, restore.stderr)
	}
}
