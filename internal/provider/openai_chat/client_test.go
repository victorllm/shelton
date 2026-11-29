package openaichat

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"shelton/internal/model"
	"shelton/internal/provider"
)

const testAPIKey = "sk-test-SECRET-1234567890abcdef"

func minimalRequest() provider.Request {
	return provider.Request{
		Model:    "test-model",
		Messages: []model.Message{model.UserMessage("hello")},
	}
}

type recordedRequest struct {
	method string
	path   string
	header http.Header
	body   []byte
}

func TestStreamSuccess(t *testing.T) {
	recorded := make(chan recordedRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		recorded <- recordedRequest{method: r.Method, path: r.URL.Path, header: r.Header.Clone(), body: body}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"id": "chatcmpl-1",
			"model": "gpt-test",
			"choices": [{
				"index": 0,
				"message": {
					"role": "assistant",
					"content": "final answer",
					"reasoning_content": "thinking",
					"tool_calls": [
						{"id": "call-2", "type": "function", "function": {"name": "search", "arguments": "{\"q\": \"x\"}"}},
						{"id": "call-3", "type": "function", "function": {"name": "lookup", "arguments": {"b": 2, "a": 1}}}
					]
				},
				"finish_reason": "tool_calls"
			}],
			"usage": {
				"prompt_tokens": 100,
				"completion_tokens": 20,
				"total_tokens": 120,
				"prompt_tokens_details": {"cached_tokens": 40},
				"completion_tokens_details": {"reasoning_tokens": 5}
			}
		}`)
	}))
	defer server.Close()

	client, err := New(Options{BaseURL: server.URL + "/v1", APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	temperature := 0.3
	request := provider.Request{
		Model:  "gpt-test",
		System: []provider.Block{{Text: "first"}, {Text: ""}, {Text: "second"}},
		Messages: []model.Message{
			model.UserMessage("use a tool"),
			{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{
				{ID: "call-1", Name: "read_file", Arguments: json.RawMessage(`{"path":"a.txt"}`)},
			}},
			model.ToolMessage(model.ToolResult{CallID: "call-1", Name: "read_file", Content: "file body"}),
			model.AssistantMessage("intermediate"),
			model.UserMessage("continue"),
		},
		Tools: []provider.ToolDefinition{{
			Name:        "read_file",
			Description: "Read a file",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`),
		}},
		Temperature: &temperature,
		MaxTokens:   256,
	}

	events, err := client.Stream(context.Background(), request)
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	response, err := provider.Collect(context.Background(), events)
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}

	if response.Message.Text() != "final answer" {
		t.Errorf("message text = %q", response.Message.Text())
	}
	if response.Message.Reasoning == nil || response.Message.Reasoning.Text != "thinking" {
		t.Errorf("reasoning = %#v", response.Message.Reasoning)
	}
	if len(response.Message.ToolCalls) != 2 {
		t.Fatalf("tool calls = %d, want 2", len(response.Message.ToolCalls))
	}
	if got := string(response.Message.ToolCalls[0].Arguments); got != `{"q":"x"}` {
		t.Errorf("first arguments = %s, want canonical object", got)
	}
	if got := string(response.Message.ToolCalls[1].Arguments); got != `{"a":1,"b":2}` {
		t.Errorf("second arguments = %s, want canonical sorted object", got)
	}
	if response.Message.FinishReason != "tool_calls" {
		t.Errorf("finish reason = %q", response.Message.FinishReason)
	}
	if response.Message.TokenCount != 20 {
		t.Errorf("token count = %d, want 20", response.Message.TokenCount)
	}
	wantUsage := model.Usage{InputTokens: 100, OutputTokens: 20, CacheReadTokens: 40, ReasoningTokens: 5}
	if response.Usage != wantUsage {
		t.Errorf("usage = %#v, want %#v", response.Usage, wantUsage)
	}

	got := <-recorded
	if got.method != http.MethodPost {
		t.Errorf("method = %q, want POST", got.method)
	}
	if got.path != "/v1/chat/completions" {
		t.Errorf("path = %q, want /v1/chat/completions", got.path)
	}
	if got.header.Get("Authorization") != "Bearer "+testAPIKey {
		t.Errorf("Authorization header missing or wrong")
	}
	requestID := got.header.Get("X-Client-Request-Id")
	if len(requestID) != 32 {
		t.Errorf("X-Client-Request-Id = %q, want 32 hex chars", requestID)
	} else if _, err := hex.DecodeString(requestID); err != nil {
		t.Errorf("X-Client-Request-Id is not hex: %v", err)
	}
	if got.header.Get("Content-Type") != "application/json" {
		t.Errorf("Content-Type = %q", got.header.Get("Content-Type"))
	}

	var wire struct {
		Model    string  `json:"model"`
		Temp     float64 `json:"temperature"`
		Max      int     `json:"max_tokens"`
		Stream   bool    `json:"stream"`
		Messages []struct {
			Role       string          `json:"role"`
			Content    json.RawMessage `json:"content"`
			ToolCallID string          `json:"tool_call_id"`
			ToolCalls  []struct {
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"messages"`
		Tools []struct {
			Type     string `json:"type"`
			Function struct {
				Name        string          `json:"name"`
				Description string          `json:"description"`
				Parameters  json.RawMessage `json:"parameters"`
			} `json:"function"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(got.body, &wire); err != nil {
		t.Fatalf("decode request body: %v\n%s", err, got.body)
	}
	if wire.Model != "gpt-test" || wire.Temp != 0.3 || wire.Max != 256 || !wire.Stream {
		t.Errorf("model/temp/max/stream = %q/%v/%d/%v", wire.Model, wire.Temp, wire.Max, wire.Stream)
	}
	if len(wire.Messages) != 6 {
		t.Fatalf("messages = %d, want 6\n%s", len(wire.Messages), got.body)
	}

	var system string
	mustUnmarshal(t, wire.Messages[0].Content, &system)
	if wire.Messages[0].Role != "system" || system != "first\n\nsecond" {
		t.Errorf("system message = %q %q", wire.Messages[0].Role, system)
	}
	var user string
	mustUnmarshal(t, wire.Messages[1].Content, &user)
	if wire.Messages[1].Role != "user" || user != "use a tool" {
		t.Errorf("user message = %q %q", wire.Messages[1].Role, user)
	}
	if wire.Messages[2].Role != "assistant" || len(wire.Messages[2].ToolCalls) != 1 {
		t.Fatalf("assistant tool call message = %#v", wire.Messages[2])
	}
	if wire.Messages[2].ToolCalls[0].Type != "function" ||
		wire.Messages[2].ToolCalls[0].Function.Arguments != `{"path":"a.txt"}` {
		t.Errorf("assistant tool call = %#v", wire.Messages[2].ToolCalls[0])
	}
	var toolContent string
	mustUnmarshal(t, wire.Messages[3].Content, &toolContent)
	if wire.Messages[3].Role != "tool" || wire.Messages[3].ToolCallID != "call-1" || toolContent != "file body" {
		t.Errorf("tool message = %#v content=%q", wire.Messages[3], toolContent)
	}
	if wire.Messages[4].Role != "assistant" {
		t.Errorf("intermediate message role = %q", wire.Messages[4].Role)
	}
	if wire.Messages[5].Role != "user" {
		t.Errorf("final message role = %q", wire.Messages[5].Role)
	}

	if len(wire.Tools) != 1 || wire.Tools[0].Type != "function" ||
		wire.Tools[0].Function.Name != "read_file" {
		t.Fatalf("tools = %#v", wire.Tools)
	}
	var parameters map[string]any
	mustUnmarshal(t, wire.Tools[0].Function.Parameters, &parameters)
	if parameters["type"] != "object" {
		t.Errorf("tool parameters = %#v", parameters)
	}
}

func TestStreamOmitsAuthorizationWithoutKey(t *testing.T) {
	recorded := make(chan http.Header, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorded <- r.Header.Clone()
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	defer server.Close()

	client, err := New(Options{BaseURL: server.URL})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	events, err := client.Stream(context.Background(), minimalRequest())
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	if _, err := provider.Collect(context.Background(), events); err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	header := <-recorded
	if _, exists := header["Authorization"]; exists {
		t.Errorf("Authorization header should be absent for keyless endpoints")
	}
}

func TestStreamHTTPErrors(t *testing.T) {
	tests := []struct {
		name          string
		status        int
		body          string
		wantCode      model.ErrorCode
		wantRetryable bool
	}{
		{
			name:     "unauthorized",
			status:   http.StatusUnauthorized,
			body:     `{"error":{"message":"invalid key ` + testAPIKey + `","type":"invalid_request_error"}}`,
			wantCode: model.CodeUnauthorized,
		},
		{
			name:     "forbidden",
			status:   http.StatusForbidden,
			body:     `{"error":{"message":"forbidden","type":"permission_error"}}`,
			wantCode: model.CodeForbidden,
		},
		{
			name:     "not found",
			status:   http.StatusNotFound,
			body:     `{"error":{"message":"model not found"}}`,
			wantCode: model.CodeNotFound,
		},
		{
			name:          "request timeout",
			status:        http.StatusRequestTimeout,
			body:          `{"error":{"message":"timeout"}}`,
			wantCode:      model.CodeTimeout,
			wantRetryable: true,
		},
		{
			name:          "rate limited",
			status:        http.StatusTooManyRequests,
			body:          `{"error":{"message":"slow down"}}`,
			wantCode:      model.CodeRateLimited,
			wantRetryable: true,
		},
		{
			name:          "server error",
			status:        http.StatusBadGateway,
			body:          `upstream exploded`,
			wantCode:      model.CodeProvider,
			wantRetryable: true,
		},
		{
			name:   "context length code",
			status: http.StatusBadRequest,
			body: `{"error":{"message":"request rejected","type":"invalid_request_error",` +
				`"code":"context_length_exceeded"}}`,
			wantCode: model.CodeContextOverflow,
		},
		{
			name:     "context length message",
			status:   http.StatusBadRequest,
			body:     `{"error":{"message":"This model's maximum context length is 128000 tokens"}}`,
			wantCode: model.CodeContextOverflow,
		},
		{
			name:     "bad request",
			status:   http.StatusBadRequest,
			body:     `{"error":{"message":"bad parameters"}}`,
			wantCode: model.CodeProvider,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
			}))
			defer server.Close()

			client, err := New(Options{BaseURL: server.URL, APIKey: testAPIKey})
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			_, err = client.Stream(context.Background(), minimalRequest())
			if !model.IsCode(err, test.wantCode) {
				t.Fatalf("Stream() = %v, want code %s", err, test.wantCode)
			}
			if model.IsRetryable(err) != test.wantRetryable {
				t.Errorf("retryable = %v, want %v", model.IsRetryable(err), test.wantRetryable)
			}
			if strings.Contains(err.Error(), testAPIKey) {
				t.Error("error message contains the API key")
			}
		})
	}
}

func TestStreamTimeout(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer func() {
		close(release)
		server.Close()
	}()

	client, err := New(Options{
		BaseURL: server.URL,
		APIKey:  testAPIKey,
		Timeout: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	_, err = client.Stream(context.Background(), minimalRequest())
	if !model.IsCode(err, model.CodeTimeout) {
		t.Fatalf("Stream() = %v, want timeout", err)
	}
	if !model.IsRetryable(err) {
		t.Error("timeout should be retryable")
	}
}

func TestStreamTransportDropIsUnavailableNotCanceled(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			t.Error("test server cannot hijack connections")
			return
		}
		conn, _, err := hijacker.Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		_ = conn.Close()
	}))
	defer server.Close()

	client, err := New(Options{BaseURL: server.URL, APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	_, err = client.Stream(context.Background(), minimalRequest())
	if model.IsCode(err, model.CodeCanceled) {
		t.Fatalf("network drop was reported as caller cancellation: %v", err)
	}
	if !model.IsCode(err, model.CodeUnavailable) {
		t.Fatalf("Stream() = %v, want unavailable", err)
	}
	if !model.IsRetryable(err) {
		t.Error("transport failure should be retryable")
	}
}

func TestStreamCanceledBeforeRequest(t *testing.T) {
	client, err := New(Options{BaseURL: "http://127.0.0.1:1", APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = client.Stream(ctx, minimalRequest())
	if !model.IsCode(err, model.CodeCanceled) {
		t.Fatalf("Stream() = %v, want canceled", err)
	}
}

func TestStreamMalformedJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"choices":`)
	}))
	defer server.Close()

	client, err := New(Options{BaseURL: server.URL, APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	_, err = client.Stream(context.Background(), minimalRequest())
	if !model.IsCode(err, model.CodeProvider) {
		t.Fatalf("Stream() = %v, want provider error", err)
	}
	if model.IsRetryable(err) {
		t.Error("malformed response must not be retryable")
	}
	if !strings.Contains(err.Error(), "malformed response JSON") {
		t.Errorf("error = %v, want malformed response hint", err)
	}
}

func TestStreamResponseTooLarge(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", 200))
	}))
	defer server.Close()

	client, err := New(Options{BaseURL: server.URL, APIKey: testAPIKey, MaxResponseBytes: 32})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	_, err = client.Stream(context.Background(), minimalRequest())
	if !model.IsCode(err, model.CodeProvider) {
		t.Fatalf("Stream() = %v, want provider error", err)
	}
	if !strings.Contains(err.Error(), "size limit") {
		t.Errorf("error = %v, want size limit hint", err)
	}
}

func TestStreamRequestValidationError(t *testing.T) {
	client, err := New(Options{BaseURL: "http://127.0.0.1:1", APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	_, err = client.Stream(context.Background(), provider.Request{Model: "m"})
	if !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("Stream() = %v, want invalid input", err)
	}
}

func mustUnmarshal(t *testing.T, raw json.RawMessage, target any) {
	t.Helper()
	if err := json.Unmarshal(raw, target); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
}
