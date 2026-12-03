package openaichat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/model"
	"shelton/internal/provider"
)

type seenRequest struct {
	stream bool
	accept string
}

type requestLog struct {
	mu       sync.Mutex
	requests []seenRequest
}

func (l *requestLog) add(r seenRequest) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.requests = append(l.requests, r)
}

func (l *requestLog) snapshot() []seenRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]seenRequest, len(l.requests))
	copy(out, l.requests)
	return out
}

func decodeStreamFlag(t *testing.T, r *http.Request) bool {
	t.Helper()
	var wire struct {
		Stream bool `json:"stream"`
	}
	if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
		t.Fatalf("decode request: %v", err)
	}
	return wire.Stream
}

func writeSSE(t *testing.T, w http.ResponseWriter, events ...string) {
	t.Helper()
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, ok := w.(http.Flusher)
	if !ok {
		t.Fatal("response writer does not support flushing")
	}
	for _, event := range events {
		if _, err := io.WriteString(w, event); err != nil {
			return
		}
		flusher.Flush()
	}
}

func TestStreamSSEStreamsDeltasReasoningAndUsage(t *testing.T) {
	log := &requestLog{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.add(seenRequest{stream: decodeStreamFlag(t, r), accept: r.Header.Get("Accept")})
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		fmt.Fprint(w, ": keepalive\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hel\"}}]}\n\n")
		flusher.Flush()

		utf8Event := []byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hö\"}}]}\n\n")
		split := bytes.Index(utf8Event, []byte("ö"))
		if split < 0 {
			t.Fatal("test fixture lost its UTF-8 character")
		}
		_, _ = w.Write(utf8Event[:split+1])
		flusher.Flush()
		_, _ = w.Write(utf8Event[split+1:])
		flusher.Flush()

		// Multi-line data is joined with a newline before JSON decoding.
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\n")
		fmt.Fprint(w, "data: \"delta\":{\"content\":\"lo\"}}]}\n\n")
		flusher.Flush()

		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"think\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":4,\"prompt_tokens_details\":{\"cached_tokens\":2}}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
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

	var deltas, reasoning []string
	var usage *model.Usage
	var toolCalls int
	response, err := provider.CollectWithHandler(context.Background(), events, func(event provider.Event) {
		switch event.Type {
		case provider.EventTextDelta:
			deltas = append(deltas, event.Text)
		case provider.EventReasoningDelta:
			reasoning = append(reasoning, event.Text)
		case provider.EventUsage:
			usage = event.Usage
		case provider.EventToolCall:
			toolCalls++
		}
	})
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if got := strings.Join(deltas, ""); got != "helhölo" {
		t.Errorf("deltas = %q, want helhölo", got)
	}
	if got := strings.Join(reasoning, ""); got != "think" {
		t.Errorf("reasoning = %q, want think", got)
	}
	if toolCalls != 0 {
		t.Errorf("tool calls = %d, want 0", toolCalls)
	}
	if response.Message.Text() != "helhölo" {
		t.Errorf("message text = %q", response.Message.Text())
	}
	if response.Message.Reasoning == nil || response.Message.Reasoning.Text != "think" {
		t.Errorf("message reasoning = %#v", response.Message.Reasoning)
	}
	if response.Message.FinishReason != "stop" {
		t.Errorf("finish reason = %q", response.Message.FinishReason)
	}
	wantUsage := model.Usage{InputTokens: 10, OutputTokens: 4, CacheReadTokens: 2}
	if response.Usage != wantUsage {
		t.Errorf("usage = %#v, want %#v", response.Usage, wantUsage)
	}
	if usage == nil || *usage != wantUsage {
		t.Errorf("usage event = %#v, want %#v", usage, wantUsage)
	}

	requests := log.snapshot()
	if len(requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(requests))
	}
	if !requests[0].stream {
		t.Error("stream flag = false, want true")
	}
	if requests[0].accept != "text/event-stream" {
		t.Errorf("Accept = %q, want text/event-stream", requests[0].accept)
	}
}

func TestStreamSSEFallsBackBeforeText(t *testing.T) {
	log := &requestLog{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stream := decodeStreamFlag(t, r)
		log.add(seenRequest{stream: stream})
		if stream {
			writeSSE(t, w, "data: {\"choices\":\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"choices": [{"index":0,"message":{"role":"assistant","content":"fallback answer"},"finish_reason":"stop"}],
			"usage": {"prompt_tokens":7,"completion_tokens":2}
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
		t.Errorf("message = %q, want fallback answer", response.Message.Text())
	}
	if response.Usage.InputTokens != 7 || response.Usage.OutputTokens != 2 {
		t.Errorf("usage = %#v", response.Usage)
	}

	requests := log.snapshot()
	if len(requests) != 2 {
		t.Fatalf("requests = %v, want streaming then fallback", requests)
	}
	if !requests[0].stream || requests[1].stream {
		t.Errorf("stream flags = %v, want [true false]", requests)
	}
}

func TestStreamSSEDoesNotFallBackAfterText(t *testing.T) {
	log := &requestLog{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.add(seenRequest{stream: decodeStreamFlag(t, r)})
		writeSSE(t, w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"}}]}\n\n")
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
	var deltas []string
	_, err = provider.CollectWithHandler(context.Background(), events, func(event provider.Event) {
		if event.Type == provider.EventTextDelta {
			deltas = append(deltas, event.Text)
		}
	})
	if !model.IsCode(err, model.CodeProvider) {
		t.Fatalf("Collect() = %v, want provider error", err)
	}
	if got := strings.Join(deltas, ""); got != "partial" {
		t.Errorf("deltas = %q, want partial", got)
	}
	if requests := log.snapshot(); len(requests) != 1 {
		t.Errorf("requests = %v, want no fallback after text", requests)
	}
}

func TestStreamSSEAggregatesToolCalls(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeSSE(t, w,
			"data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"calling\"}}]}\n\n",
			"data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call-1\",\"type\":\"function\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\"}}]}}]}\n\n",
			"data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"\\\"a.txt\\\"}\"}}]}}]}\n\n",
			"data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n",
			"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":3}}\n\n",
			"data: [DONE]\n\n",
		)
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
	var toolCallEvents int
	response, err := provider.CollectWithHandler(context.Background(), events, func(event provider.Event) {
		if event.Type == provider.EventToolCall {
			toolCallEvents++
		}
	})
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if toolCallEvents != 1 {
		t.Errorf("tool call events = %d, want 1", toolCallEvents)
	}
	if len(response.Message.ToolCalls) != 1 {
		t.Fatalf("tool calls = %#v", response.Message.ToolCalls)
	}
	call := response.Message.ToolCalls[0]
	if call.ID != "call-1" || call.Name != "read_file" {
		t.Errorf("call = %#v", call)
	}
	if got := string(call.Arguments); got != `{"path":"a.txt"}` {
		t.Errorf("arguments = %s, want canonical object", got)
	}
	if response.Message.FinishReason != "tool_calls" {
		t.Errorf("finish reason = %q", response.Message.FinishReason)
	}
}

func TestStreamSSECumulativeToolArguments(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeSSE(t, w,
			`data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call-1","type":"function","function":{"name":"write_file","arguments":"{\"path\":\""}}]}}]}`+"\n\n",
			`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"path\":\"a.txt"}}]}}]}`+"\n\n",
			`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"path\":\"a.txt\",\"content\":\"hello\"}"}}]}}]}`+"\n\n",
			`data: {"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`+"\n\n",
			`data: [DONE]`+"\n\n",
		)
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
	if len(response.Message.ToolCalls) != 1 {
		t.Fatalf("tool calls = %#v", response.Message.ToolCalls)
	}
	if got := string(response.Message.ToolCalls[0].Arguments); got != `{"content":"hello","path":"a.txt"}` {
		t.Errorf("arguments = %s, want the final cumulative snapshot", got)
	}
}

func TestStreamSSEIncrementalToolArgumentsAreNotCollapsed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeSSE(t, w,
			`data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call-1","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"a"}}]}}]}`+"\n\n",
			`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"a"}}]}}]}`+"\n\n",
			`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"a.txt\"}"}}]}}]}`+"\n\n",
			`data: {"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`+"\n\n",
			`data: [DONE]`+"\n\n",
		)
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
	if len(response.Message.ToolCalls) != 1 {
		t.Fatalf("tool calls = %#v", response.Message.ToolCalls)
	}
	if got := string(response.Message.ToolCalls[0].Arguments); got != `{"path":"aaa.txt"}` {
		t.Errorf("arguments = %s, want incremental fragments concatenated", got)
	}
}

func TestStreamSSETruncatedToolArgumentsReportFinishReason(t *testing.T) {
	log := &requestLog{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.add(seenRequest{stream: decodeStreamFlag(t, r)})
		writeSSE(t, w,
			`data: {"choices":[{"index":0,"delta":{"reasoning_content":"planning"}}]}`+"\n\n",
			`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call-1","type":"function","function":{"name":"terminal","arguments":"{\"command\":\"cat > x"}}]}}]}`+"\n\n",
			`data: {"choices":[{"index":0,"delta":{},"finish_reason":"length"}]}`+"\n\n",
			`data: [DONE]`+"\n\n",
		)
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
	_, err = provider.Collect(context.Background(), events)
	if !model.IsCode(err, model.CodeProvider) {
		t.Fatalf("Collect() = %v, want provider error", err)
	}
	for _, want := range []string{"finish_reason=length", "truncated"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want substring %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "cat > x") {
		t.Errorf("error echoes tool arguments: %v", err)
	}
	if requests := log.snapshot(); len(requests) != 1 {
		t.Errorf("requests = %d, want no fallback after reasoning", len(requests))
	}
}

func TestStreamSSEStopsAtResponseSizeLimit(t *testing.T) {
	log := &requestLog{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.add(seenRequest{stream: decodeStreamFlag(t, r)})
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n")
		flusher.Flush()
		filler := strings.Repeat("x", 128)
		for i := 0; i < 100; i++ {
			if _, err := fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}]}\n\n", filler); err != nil {
				return
			}
			flusher.Flush()
		}
	}))
	defer server.Close()

	client, err := New(Options{BaseURL: server.URL, APIKey: testAPIKey, MaxResponseBytes: 256})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	events, err := client.Stream(context.Background(), minimalRequest())
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	_, err = provider.Collect(context.Background(), events)
	if !model.IsCode(err, model.CodeProvider) {
		t.Fatalf("Collect() = %v, want provider size error", err)
	}
	if requests := log.snapshot(); len(requests) != 1 {
		t.Errorf("requests = %d, want 1 (no fallback after visible text)", len(requests))
	}
}

func TestStreamCancelClosesEventsWithoutLeakingConsumer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeSSE(t, w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"}}]}\n\n")
		// Keep the stream open until the client cancels. A leaked SSE consumer
		// would keep this handler and its goroutine alive.
		<-r.Context().Done()
	}))
	defer server.Close()

	client, err := New(Options{BaseURL: server.URL, APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	events, err := client.Stream(ctx, minimalRequest())
	if err != nil {
		cancel()
		t.Fatalf("Stream() error = %v", err)
	}

	select {
	case event, ok := <-events:
		if !ok || event.Type != provider.EventTextDelta {
			cancel()
			t.Fatalf("first event = %#v/%v, want text delta", event, ok)
		}
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("timed out waiting for the first delta")
	}

	cancel()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case _, ok := <-events:
			if !ok {
				return
			}
			// Drain remaining buffered events; the channel must then close.
		case <-deadline:
			t.Fatal("event stream did not close after context cancellation")
		}
	}
}

func TestStreamSSEProviderError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeSSE(t, w, "data: {\"error\":{\"message\":\"overloaded\",\"type\":\"server_error\"}}\n\n")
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
	_, err = provider.Collect(context.Background(), events)
	// No text was emitted, so the adapter attempts a non-streaming fallback.
	// The test server answers with SSE again for the fallback request, which
	// cannot be parsed as JSON; either way the caller receives a provider error
	// and never a fabricated completion.
	if !model.IsCode(err, model.CodeProvider) {
		t.Fatalf("Collect() = %v, want provider error", err)
	}
}
