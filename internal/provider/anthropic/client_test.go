package anthropic

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"shelton/internal/model"
	"shelton/internal/provider"
)

type requestLog struct {
	mu       sync.Mutex
	requests []bool // stream flag per request
}

func (l *requestLog) add(stream bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.requests = append(l.requests, stream)
}

func (l *requestLog) snapshot() []bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]bool, len(l.requests))
	copy(out, l.requests)
	return out
}

func decodeStreamFlag(t *testing.T, r *http.Request) bool {
	t.Helper()
	var body struct {
		Stream    bool `json:"stream"`
		MaxTokens int  `json:"max_tokens"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Fatalf("decode request body: %v", err)
	}
	return body.Stream
}

func TestNewEndpoints(t *testing.T) {
	tests := []struct {
		base string
		want string
	}{
		{"", "https://api.anthropic.com/v1/messages"},
		{"https://api.anthropic.com", "https://api.anthropic.com/v1/messages"},
		{"https://api.anthropic.com/", "https://api.anthropic.com/v1/messages"},
		{"https://api.anthropic.com/v1", "https://api.anthropic.com/v1/messages"},
		{"https://proxy.example/v1/messages", "https://proxy.example/v1/messages"},
		{"https://proxy.example/", "https://proxy.example/v1/messages"},
		{"http://127.0.0.1:8080/anthropic", "http://127.0.0.1:8080/anthropic/v1/messages"},
	}
	for _, test := range tests {
		t.Run(test.base, func(t *testing.T) {
			client, err := New(Options{BaseURL: test.base, APIKey: testAPIKey})
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			if client.Endpoint() != test.want {
				t.Errorf("endpoint = %q, want %q", client.Endpoint(), test.want)
			}
			if strings.Contains(client.String(), testAPIKey) {
				t.Errorf("String() leaked the API key: %s", client.String())
			}
		})
	}
}

func TestNewValidation(t *testing.T) {
	tests := []struct {
		name    string
		options Options
	}{
		{name: "name with space", options: Options{Name: "bad name"}},
		{name: "ftp scheme", options: Options{BaseURL: "ftp://example.com"}},
		{name: "userinfo", options: Options{BaseURL: "https://user:pass@example.com"}},
		{name: "query", options: Options{BaseURL: "https://example.com?x=1"}},
		{name: "api key whitespace", options: Options{APIKey: " key"}},
		{name: "api key newline", options: Options{APIKey: "key\nvalue"}},
		{name: "cache ttl", options: Options{CacheTTL: "2h"}},
		{name: "negative timeout", options: Options{Timeout: -1}},
		{name: "negative max bytes", options: Options{MaxResponseBytes: -1}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := New(test.options); err == nil {
				t.Fatal("New() error = nil, want validation error")
			} else if code := model.CodeOf(err); code != model.CodeInvalidInput {
				t.Errorf("error code = %q, want invalid_input (err = %v)", code, err)
			}
		})
	}
}

func TestStreamHeadersAndNonStreamingResponse(t *testing.T) {
	responseBody := readFixture(t, "response_tool_thinking.json")
	var (
		mu      sync.Mutex
		headers http.Header
		body    []byte
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		payload, _ := io.ReadAll(r.Body)
		mu.Lock()
		headers = r.Header.Clone()
		body = payload
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(responseBody)
	}))
	defer server.Close()

	client, err := New(Options{BaseURL: server.URL + "/v1", APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	events, err := client.Stream(context.Background(), minimalRequest())
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	response, err := provider.Collect(context.Background(), events)
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if response.Message.Text() != "Reading the file now." {
		t.Errorf("text = %q", response.Message.Text())
	}

	mu.Lock()
	defer mu.Unlock()
	if got := headers.Get("x-api-key"); got != testAPIKey {
		t.Errorf("x-api-key = %q", got)
	}
	if got := headers.Get("anthropic-version"); got != anthropicVersion {
		t.Errorf("anthropic-version = %q, want %q", got, anthropicVersion)
	}
	if got := headers.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := headers.Get("Accept"); got != "text/event-stream" {
		t.Errorf("Accept = %q", got)
	}
	if headers.Get("X-Client-Request-Id") == "" {
		t.Error("X-Client-Request-Id is empty")
	}
	var wire struct {
		Model     string `json:"model"`
		MaxTokens int    `json:"max_tokens"`
		Stream    bool   `json:"stream"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatalf("decode request body: %v", err)
	}
	if wire.Model != "claude-sonnet-5-5" {
		t.Errorf("model = %q", wire.Model)
	}
	if wire.MaxTokens != defaultMaxTokens {
		t.Errorf("max_tokens = %d, want %d", wire.MaxTokens, defaultMaxTokens)
	}
	if !wire.Stream {
		t.Error("stream = false, want true")
	}
}

func TestStreamSSEFixture(t *testing.T) {
	streamBody := readFixture(t, "stream_tool_thinking.sse")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(streamBody)
	}))
	defer server.Close()

	client, err := New(Options{BaseURL: server.URL, APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	events, err := client.Stream(context.Background(), minimalRequest())
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	var deltas int
	response, err := provider.CollectWithHandler(context.Background(), events, func(event provider.Event) {
		if event.Type == provider.EventTextDelta {
			deltas++
		}
	})
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if deltas != 2 {
		t.Errorf("text delta events = %d, want 2", deltas)
	}
	if len(response.Message.ToolCalls) != 1 {
		t.Errorf("tool calls = %d, want 1", len(response.Message.ToolCalls))
	}
	if response.Usage.InputTokens != 325 || response.Usage.OutputTokens != 42 {
		t.Errorf("usage = %#v", response.Usage)
	}
}

func TestStreamFallsBackBeforeVisibleOutput(t *testing.T) {
	log := &requestLog{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stream := decodeStreamFlag(t, r)
		log.add(stream)
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"type\":\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"type":"message","role":"assistant",
			"content":[{"type":"text","text":"fallback answer"}],
			"stop_reason":"end_turn",
			"usage":{"input_tokens":3,"output_tokens":2}
		}`)
	}))
	defer server.Close()

	client, err := New(Options{BaseURL: server.URL, APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	events, err := client.Stream(context.Background(), minimalRequest())
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	response, err := provider.Collect(context.Background(), events)
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if response.Message.Text() != "fallback answer" {
		t.Errorf("text = %q", response.Message.Text())
	}
	if got := log.snapshot(); len(got) != 2 || !got[0] || got[1] {
		t.Errorf("requests = %v, want [true false]", got)
	}
}

func TestStreamDoesNotFallbackAfterVisibleText(t *testing.T) {
	log := &requestLog{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.add(decodeStreamFlag(t, r))
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, strings.Join([]string{
			`data: {"type":"message_start","message":{"role":"assistant","usage":{"input_tokens":1,"output_tokens":1}}}`,
			``,
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			``,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"partial"}}`,
			``,
		}, "\n"))
	}))
	defer server.Close()

	client, err := New(Options{BaseURL: server.URL, APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	events, err := client.Stream(context.Background(), minimalRequest())
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	if _, err := provider.Collect(context.Background(), events); err == nil {
		t.Fatal("Collect() error = nil, want truncated stream error")
	}
	if got := log.snapshot(); len(got) != 1 || !got[0] {
		t.Errorf("requests = %v, want one streaming request", got)
	}
}

func TestStreamCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, strings.Join([]string{
			`data: {"type":"message_start","message":{"role":"assistant","usage":{"input_tokens":1,"output_tokens":1}}}`,
			``,
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			``,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"partial"}}`,
			``,
		}, "\n"))
	}))
	defer server.Close()

	client, err := New(Options{BaseURL: server.URL, APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	events, err := client.Stream(ctx, minimalRequest())
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	cancel()
	if _, err := provider.Collect(context.Background(), events); err == nil {
		t.Fatal("Collect() error = nil, want cancellation")
	}
}
