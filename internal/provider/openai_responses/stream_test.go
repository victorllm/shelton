package openairesponses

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

func TestStreamSSE(t *testing.T) {
	var (
		mu          sync.Mutex
		authHeader  string
		accept      string
		requestBody map[string]any
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		authHeader = r.Header.Get("Authorization")
		accept = r.Header.Get("Accept")
		_ = json.NewDecoder(r.Body).Decode(&requestBody)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `event: response.created
data: {"type":"response.created","response":{"id":"resp_1"}}

event: response.reasoning_summary_text.delta
data: {"type":"response.reasoning_summary_text.delta","delta":"think"}

event: response.output_text.delta
data: {"type":"response.output_text.delta","delta":"Hel"}

event: response.output_text.delta
data: {"type":"response.output_text.delta","delta":"lo"}

event: response.output_item.done
data: {"type":"response.output_item.done","item":{"type":"message","id":"msg_1"}}

event: response.completed
data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","model":"gpt-test","output":[{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"think"}]},{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"Hello"}]}],"usage":{"input_tokens":10,"output_tokens":5,"input_tokens_details":{"cached_tokens":4}}}}

`)
	}))
	defer server.Close()

	client, err := New(Options{Name: "openai", BaseURL: server.URL, APIKey: "secret-key"})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	events, err := client.Stream(context.Background(), provider.Request{
		Model:    "gpt-test",
		Messages: []model.Message{model.UserMessage("hi")},
	})
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	var deltas []string
	var reasoning []string
	response, err := provider.CollectWithHandler(context.Background(), events, func(event provider.Event) {
		switch event.Type {
		case provider.EventTextDelta:
			deltas = append(deltas, event.Text)
		case provider.EventReasoningDelta:
			reasoning = append(reasoning, event.Text)
		}
	})
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if strings.Join(deltas, "") != "Hello" {
		t.Errorf("text deltas = %v", deltas)
	}
	if strings.Join(reasoning, "") != "think" {
		t.Errorf("reasoning deltas = %v", reasoning)
	}
	if response.Message.Text() != "Hello" || response.Message.FinishReason != "stop" {
		t.Errorf("message = %#v", response.Message)
	}
	if response.Message.Reasoning == nil || response.Message.Reasoning.Text != "think" {
		t.Errorf("reasoning = %#v", response.Message.Reasoning)
	}
	if response.Usage.InputTokens != 10 || response.Usage.OutputTokens != 5 || response.Usage.CacheReadTokens != 4 {
		t.Errorf("usage = %#v", response.Usage)
	}
	if _, ok := response.Message.Extras[itemsExtrasKey]; !ok {
		t.Errorf("extras missing item ids: %#v", response.Message.Extras)
	}

	mu.Lock()
	defer mu.Unlock()
	if authHeader != "Bearer secret-key" {
		t.Errorf("Authorization = %q", authHeader)
	}
	if accept != "text/event-stream" {
		t.Errorf("Accept = %q", accept)
	}
	if requestBody["model"] != "gpt-test" {
		t.Errorf("request model = %v", requestBody["model"])
	}
	if requestBody["stream"] != true {
		t.Errorf("request stream = %v", requestBody["stream"])
	}
}

func TestStreamNonStreamingJSONResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"completed","model":"gpt-test","output":[
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`)
	}))
	defer server.Close()
	client, err := New(Options{BaseURL: server.URL})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	events, err := client.Stream(context.Background(), provider.Request{
		Model:    "gpt-test",
		Messages: []model.Message{model.UserMessage("hi")},
	})
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	response, err := provider.Collect(context.Background(), events)
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if response.Message.Text() != "ok" {
		t.Errorf("text = %q", response.Message.Text())
	}
}

func TestStreamFallsBackToNonStreamingBeforeVisibleOutput(t *testing.T) {
	var (
		mu     sync.Mutex
		stream []bool
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		streaming, _ := body["stream"].(bool)
		mu.Lock()
		stream = append(stream, streaming)
		mu.Unlock()
		if streaming {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, `event: response.created
data: {"type":"response.created","response":{"id":"resp_1"}}

event: response.failed
data: {"type":"response.failed","response":{"status":"failed","error":{"code":"server_error","message":"boom"}}}

`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"completed","model":"gpt-test","output":[
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`)
	}))
	defer server.Close()

	client, err := New(Options{BaseURL: server.URL})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	events, err := client.Stream(context.Background(), provider.Request{
		Model:    "gpt-test",
		Messages: []model.Message{model.UserMessage("hi")},
	})
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	response, err := provider.Collect(context.Background(), events)
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if response.Message.Text() != "ok" {
		t.Errorf("text = %q", response.Message.Text())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(stream) != 2 || !stream[0] || stream[1] {
		t.Errorf("stream flags = %v, want [true false]", stream)
	}
}

func TestStreamDoesNotFallBackAfterVisibleOutput(t *testing.T) {
	var (
		mu    sync.Mutex
		calls int
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `event: response.output_text.delta
data: {"type":"response.output_text.delta","delta":"partial"}

event: response.failed
data: {"type":"response.failed","response":{"status":"failed","error":{"code":"server_error","message":"boom"}}}

`)
	}))
	defer server.Close()

	client, err := New(Options{BaseURL: server.URL})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	events, err := client.Stream(context.Background(), provider.Request{
		Model:    "gpt-test",
		Messages: []model.Message{model.UserMessage("hi")},
	})
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	if _, err := provider.Collect(context.Background(), events); err == nil {
		t.Fatal("Collect() succeeded after a failed stream, want error")
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Errorf("calls = %d, want 1 (no fallback after visible output)", calls)
	}
}

func TestStreamTopLevelErrorEvent(t *testing.T) {
	client := newTestClient(t)
	events := make(chan provider.Event, 16)
	_, err := client.consumeSSE(context.Background(), strings.NewReader(`event: error
data: {"type":"error","code":"rate_limit_exceeded","message":"slow down"}

`), events)
	close(events)
	if !model.IsCode(err, model.CodeRateLimited) || !model.IsRetryable(err) {
		t.Fatalf("consumeSSE() error = %v, want retryable rate limit", err)
	}
}

func TestStreamHTTPErrorClassification(t *testing.T) {
	cases := []struct {
		status int
		body   string
		code   model.ErrorCode
	}{
		{http.StatusUnauthorized, `{"error":{"code":"invalid_api_key","message":"bad"}}`, model.CodeUnauthorized},
		{http.StatusTooManyRequests, `{"error":{"code":"rate_limit_exceeded","message":"slow"}}`, model.CodeRateLimited},
		{http.StatusBadRequest, `{"error":{"code":"context_length_exceeded","message":"too long"}}`, model.CodeContextOverflow},
		{http.StatusInternalServerError, `unavailable`, model.CodeProvider},
	}
	for _, tc := range cases {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			client, err := New(Options{BaseURL: server.URL, APIKey: "secret-key"})
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			_, err = client.Stream(context.Background(), provider.Request{
				Model:    "gpt-test",
				Messages: []model.Message{model.UserMessage("hi")},
			})
			if err == nil {
				t.Fatal("Stream() succeeded, want error")
			}
			if got := model.CodeOf(err); got != tc.code {
				t.Errorf("code = %q, want %q (err = %v)", got, tc.code, err)
			}
		})
	}
}

func TestStreamSSEEndingWithoutTerminalEvent(t *testing.T) {
	client := newTestClient(t)
	events := make(chan provider.Event, 16)
	visible, err := client.consumeSSE(context.Background(), strings.NewReader(`event: response.output_text.delta
data: {"type":"response.output_text.delta","delta":"hi"}

`), events)
	close(events)
	if err == nil {
		t.Fatal("consumeSSE() succeeded, want contract error")
	}
	if !visible {
		t.Error("visible = false, want true")
	}
}

func TestStreamSSEToleratesDoneMarker(t *testing.T) {
	client := newTestClient(t)
	body := `event: response.completed
data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}}

data: [DONE]

`
	events := make(chan provider.Event, 16)
	visible, err := client.consumeSSE(context.Background(), strings.NewReader(body), events)
	close(events)
	if err != nil {
		t.Fatalf("consumeSSE() error = %v", err)
	}
	if visible {
		t.Error("visible = true, want false for a completion without text deltas")
	}
}

func TestStreamRejectsMalformedEventJSON(t *testing.T) {
	client := newTestClient(t)
	events := make(chan provider.Event, 16)
	_, err := client.consumeSSE(context.Background(), strings.NewReader(`event: response.output_text.delta
data: {not json}

`), events)
	close(events)
	if !model.IsCode(err, model.CodeProvider) {
		t.Fatalf("consumeSSE() error = %v, want provider contract error", err)
	}
}
