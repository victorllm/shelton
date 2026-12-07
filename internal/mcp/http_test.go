package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func writeRPC(w http.ResponseWriter, id json.RawMessage, result string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, string(id), result)
}

func TestHTTPClientListsAndCallsTools(t *testing.T) {
	var initialized atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "application/json, text/event-stream" {
			t.Errorf("Accept = %q", r.Header.Get("Accept"))
		}
		var request wireMessage
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &request); err != nil {
			t.Errorf("decode request: %v", err)
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		switch request.Method {
		case "initialize":
			initialized.Add(1)
			w.Header().Set("Mcp-Session-Id", "session-1")
			writeRPC(w, request.ID, `{"protocolVersion":"2025-06-18","capabilities":{},"serverInfo":{"name":"test","version":"1"}}`)
		case "notifications/initialized":
			if r.Header.Get("Mcp-Session-Id") != "session-1" {
				t.Errorf("initialized notification missing session id")
			}
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			if r.Header.Get("Mcp-Session-Id") != "session-1" {
				t.Errorf("tools/list missing session id")
			}
			writeRPC(w, request.ID, `{"tools":[{"name":"echo","description":"Echo","inputSchema":{"type":"object","properties":{"text":{"type":"string"}},"additionalProperties":false}}]}`)
		case "tools/call":
			writeRPC(w, request.ID, `{"content":[{"type":"text","text":"hello"}],"isError":false}`)
		default:
			http.Error(w, "unknown", http.StatusBadRequest)
		}
	}))
	defer server.Close()

	client, err := NewClient(ClientOptions{
		Name: "remote", Transport: "http", URL: server.URL,
		Timeout: time.Second, Logger: discardLogger(),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer client.Close()
	tools, err := client.ListTools(context.Background())
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(tools) != 1 || tools[0].Name != "echo" {
		t.Fatalf("tools = %#v", tools)
	}
	result, err := client.CallTool(context.Background(), "echo", json.RawMessage(`{"text":"hi"}`))
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if len(result.Content) != 1 || result.Content[0].Text != "hello" {
		t.Fatalf("result = %#v", result)
	}
	if initialized.Load() != 1 {
		t.Fatalf("initialize count = %d, want 1", initialized.Load())
	}
}

func TestHTTPClientAcceptSSE(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request wireMessage
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &request)
		switch request.Method {
		case "initialize":
			writeRPC(w, request.ID, `{"protocolVersion":"2025-06-18"}`)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"tools\":[]}}\n\n", string(request.ID))
		default:
			http.Error(w, "unknown", http.StatusBadRequest)
		}
	}))
	defer server.Close()
	client, err := NewClient(ClientOptions{
		Name: "sse", Transport: "http", URL: server.URL,
		Timeout: time.Second, Logger: discardLogger(),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer client.Close()
	tools, err := client.ListTools(context.Background())
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(tools) != 0 {
		t.Fatalf("tools = %#v, want empty", tools)
	}
}

func TestHTTPClientReinitializesExpiredSession(t *testing.T) {
	var initializes atomic.Int32
	var lists atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request wireMessage
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &request)
		switch request.Method {
		case "initialize":
			count := initializes.Add(1)
			w.Header().Set("Mcp-Session-Id", fmt.Sprintf("session-%d", count))
			writeRPC(w, request.ID, `{"protocolVersion":"2025-06-18"}`)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			if lists.Add(1) == 1 {
				http.Error(w, "expired", http.StatusNotFound)
				return
			}
			if r.Header.Get("Mcp-Session-Id") != "session-2" {
				t.Errorf("session = %q, want session-2", r.Header.Get("Mcp-Session-Id"))
			}
			writeRPC(w, request.ID, `{"tools":[]}`)
		default:
			http.Error(w, "unknown", http.StatusBadRequest)
		}
	}))
	defer server.Close()
	client, err := NewClient(ClientOptions{
		Name: "expiry", Transport: "http", URL: server.URL,
		Timeout: time.Second, Logger: discardLogger(),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer client.Close()
	if _, err := client.ListTools(context.Background()); err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if initializes.Load() != 2 || lists.Load() != 2 {
		t.Fatalf("initialize/list counts = %d/%d, want 2/2", initializes.Load(), lists.Load())
	}
}

func TestHTTPClientDoesNotRetryToolCallsOnExpiredSession(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request wireMessage
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &request)
		switch request.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "session")
			writeRPC(w, request.ID, `{"protocolVersion":"2025-06-18"}`)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/call":
			calls.Add(1)
			http.Error(w, "expired", http.StatusNotFound)
		default:
			http.Error(w, "unknown", http.StatusBadRequest)
		}
	}))
	defer server.Close()
	client, err := NewClient(ClientOptions{
		Name: "expiry-call", Transport: "http", URL: server.URL,
		Timeout: time.Second, Logger: discardLogger(),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer client.Close()
	_, err = client.CallTool(context.Background(), "echo", nil)
	if err == nil {
		t.Fatal("CallTool should fail on expired session")
	}
	if calls.Load() != 1 {
		t.Fatalf("tools/call count = %d, want 1", calls.Load())
	}
}

func TestHTTPClientErrors(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{"unauthorized", http.StatusUnauthorized, ""},
		{"forbidden", http.StatusForbidden, ""},
		{"rate limited", http.StatusTooManyRequests, ""},
		{"server error", http.StatusInternalServerError, ""},
		{"redirect", http.StatusFound, ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request wireMessage
				body, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(body, &request)
				if request.Method == "initialize" {
					w.Header().Set("Location", "http://127.0.0.1/elsewhere")
					w.WriteHeader(test.status)
					_, _ = w.Write([]byte(test.body))
					return
				}
				w.WriteHeader(http.StatusAccepted)
			}))
			defer server.Close()
			client, err := NewClient(ClientOptions{
				Name: "errors", Transport: "http", URL: server.URL,
				Timeout: time.Second, Logger: discardLogger(),
			})
			if err != nil {
				t.Fatalf("NewClient: %v", err)
			}
			defer client.Close()
			if _, err := client.ListTools(context.Background()); err == nil {
				t.Fatalf("ListTools should fail for HTTP %d", test.status)
			}
		})
	}
}

func TestHTTPClientConfigValidation(t *testing.T) {
	tests := []struct {
		name    string
		options ClientOptions
	}{
		{"missing url", ClientOptions{Name: "missing", Transport: "http"}},
		{"non loopback http", ClientOptions{Name: "remote-http", Transport: "http", URL: "http://example.com/mcp"}},
		{"userinfo", ClientOptions{Name: "userinfo", Transport: "http", URL: "https://user:pass@example.com/mcp"}},
		{"fragment", ClientOptions{Name: "fragment", Transport: "http", URL: "https://example.com/mcp#x"}},
		{"command", ClientOptions{Name: "command", Transport: "http", URL: "http://127.0.0.1:1/mcp", Command: "npx"}},
		{"bad header", ClientOptions{Name: "header", Transport: "http", URL: "http://127.0.0.1:1/mcp", Headers: http.Header{"Bad Header": []string{"x"}}}},
		{"forbidden header", ClientOptions{Name: "forbidden", Transport: "http", URL: "http://127.0.0.1:1/mcp", Headers: http.Header{"Mcp-Session-Id": []string{"x"}}}},
		{"header newline", ClientOptions{Name: "newline", Transport: "http", URL: "http://127.0.0.1:1/mcp", Headers: http.Header{"Authorization": []string{"x\r\ny"}}}},
		{"transport", ClientOptions{Name: "transport", Transport: "tcp"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			test.options.Logger = discardLogger()
			if _, err := NewClient(test.options); err == nil {
				t.Fatalf("NewClient(%+v) = nil, want error", test.options)
			}
		})
	}
}

func TestHTTPClientSendsConfiguredHeaders(t *testing.T) {
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
		var request wireMessage
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &request)
		if request.Method == "initialize" {
			writeRPC(w, request.ID, `{"protocolVersion":"2025-06-18"}`)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()
	client, err := NewClient(ClientOptions{
		Name: "headers", Transport: "http", URL: server.URL,
		Headers: http.Header{"Authorization": []string{"Bearer secret-token"}},
		Timeout: time.Second, Logger: discardLogger(),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer client.Close()
	if err := client.http.ensureInitialized(context.Background()); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	if got != "Bearer secret-token" {
		t.Fatalf("Authorization = %q", got)
	}
}

func TestHTTPClientErrorDoesNotLeakHeader(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	client, err := NewClient(ClientOptions{
		Name: "leak", Transport: "http", URL: server.URL,
		Headers: http.Header{"Authorization": []string{"Bearer super-secret"}},
		Timeout: time.Second, Logger: discardLogger(),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer client.Close()
	_, err = client.ListTools(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "super-secret") {
		t.Fatalf("error leaked header value: %v", err)
	}
}

func TestManagerHTTPWithoutEnvLookup(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request wireMessage
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &request)
		switch request.Method {
		case "initialize":
			writeRPC(w, request.ID, `{"protocolVersion":"2025-06-18"}`)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			writeRPC(w, request.ID, `{"tools":[{"name":"ping","description":"Ping","inputSchema":{"type":"object","additionalProperties":false}}]}`)
		default:
			http.Error(w, "unknown", http.StatusBadRequest)
		}
	}))
	defer server.Close()
	manager, err := NewManager(ManagerOptions{
		Workspace: t.TempDir(),
		Servers: []ServerConfig{{
			Name: "remote", Transport: "http", URL: server.URL,
		}},
		Logger: discardLogger(),
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer manager.Close()
	if err := manager.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	names := manager.ToolNames()
	if len(names) != 1 || names[0] != "mcp__remote__ping" {
		t.Fatalf("ToolNames = %v", names)
	}
}

func TestHTTPClientTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
	}))
	defer server.Close()
	client, err := NewClient(ClientOptions{
		Name: "timeout", Transport: "http", URL: server.URL,
		Timeout: 20 * time.Millisecond, Logger: discardLogger(),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer client.Close()
	if _, err := client.ListTools(context.Background()); !IsCode(err, CodeTimeout) {
		t.Fatalf("error = %v, want MCP_TIMEOUT", err)
	}
}
