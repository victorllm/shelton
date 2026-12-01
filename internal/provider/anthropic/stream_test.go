package anthropic

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"shelton/internal/model"
	"shelton/internal/provider"
)

func runConsume(t *testing.T, client *Client, body string) (bool, error, []provider.Event) {
	t.Helper()
	events := make(chan provider.Event, 128)
	visible, err := client.consumeSSE(context.Background(), strings.NewReader(body), events)
	close(events)
	var collected []provider.Event
	for event := range events {
		collected = append(collected, event)
	}
	return visible, err, collected
}

func TestConsumeSSEFixture(t *testing.T) {
	client, err := New(Options{APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	visible, err, events := runConsume(t, client, string(readFixture(t, "stream_tool_thinking.sse")))
	if err != nil {
		t.Fatalf("consumeSSE() error = %v", err)
	}
	if !visible {
		t.Error("visible = false, want true")
	}

	var (
		text, reasoning strings.Builder
		toolCalls       []model.ToolCall
		usage           *model.Usage
		completed       *model.Message
	)
	for _, event := range events {
		switch event.Type {
		case provider.EventTextDelta:
			text.WriteString(event.Text)
		case provider.EventReasoningDelta:
			reasoning.WriteString(event.Text)
		case provider.EventToolCall:
			if event.ToolCall == nil {
				t.Fatal("tool call event has no call")
			}
			toolCalls = append(toolCalls, *event.ToolCall)
		case provider.EventUsage:
			usage = event.Usage
		case provider.EventCompleted:
			completed = event.Message
		case provider.EventError:
			t.Fatalf("unexpected error event: %v", event.Err)
		}
	}
	if got := text.String(); got != "I will read it." {
		t.Errorf("text deltas = %q", got)
	}
	if got := reasoning.String(); got != "Let me check." {
		t.Errorf("reasoning deltas = %q", got)
	}
	if len(toolCalls) != 1 {
		t.Fatalf("tool calls = %d, want 1", len(toolCalls))
	}
	if toolCalls[0].ID != "toolu_stream_1" || toolCalls[0].Name != "read_file" {
		t.Errorf("tool call = %#v", toolCalls[0])
	}
	if string(toolCalls[0].Arguments) != `{"path":"a.txt"}` {
		t.Errorf("tool arguments = %s", toolCalls[0].Arguments)
	}

	wantUsage := model.Usage{InputTokens: 325, OutputTokens: 42, CacheReadTokens: 200, CacheWriteTokens: 100}
	if usage == nil || *usage != wantUsage {
		t.Errorf("usage event = %#v, want %#v", usage, wantUsage)
	}
	if completed == nil {
		t.Fatal("completed event missing")
	}
	if completed.Text() != "I will read it." {
		t.Errorf("completed text = %q", completed.Text())
	}
	if completed.FinishReason != "tool_use" {
		t.Errorf("finish reason = %q", completed.FinishReason)
	}
	if completed.Reasoning == nil || completed.Reasoning.Signature != "sig-stream-1" {
		t.Errorf("completed reasoning = %#v", completed.Reasoning)
	}
	if completed.TokenCount != 42 {
		t.Errorf("token count = %d, want 42", completed.TokenCount)
	}
	var persisted []persistedThinkingBlock
	if err := json.Unmarshal(completed.Extras[thinkingExtrasKey], &persisted); err != nil {
		t.Fatalf("decode persisted thinking: %v", err)
	}
	if len(persisted) != 1 || persisted[0].Signature != "sig-stream-1" {
		t.Errorf("persisted blocks = %#v", persisted)
	}
}

func TestConsumeSSEMultipleToolCalls(t *testing.T) {
	client, err := New(Options{APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	body := strings.Join([]string{
		`data: {"type":"message_start","message":{"role":"assistant","usage":{"input_tokens":1,"output_tokens":1}}}`,
		``,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"a","name":"alpha","input":{}}}`,
		``,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"x\":1}"}}`,
		``,
		`data: {"type":"content_block_stop","index":0}`,
		``,
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"b","name":"beta","input":{}}}`,
		``,
		`data: {"type":"content_block_stop","index":1}`,
		``,
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":3}}`,
		``,
		`data: {"type":"message_stop"}`,
		``,
	}, "\n")
	_, err, events := runConsume(t, client, body)
	if err != nil {
		t.Fatalf("consumeSSE() error = %v", err)
	}
	var calls []string
	for _, event := range events {
		if event.Type == provider.EventToolCall {
			calls = append(calls, event.ToolCall.ID)
		}
	}
	if strings.Join(calls, ",") != "a,b" {
		t.Errorf("tool calls = %v, want [a b]", calls)
	}
	last := events[len(events)-1]
	if last.Type != provider.EventCompleted {
		t.Fatalf("last event = %q, want completed", last.Type)
	}
	if len(last.Message.ToolCalls) != 2 {
		t.Fatalf("completed tool calls = %d, want 2", len(last.Message.ToolCalls))
	}
	second := last.Message.ToolCalls[1]
	if string(second.Arguments) != `{}` {
		t.Errorf("second tool arguments = %s, want {}", second.Arguments)
	}
}

func TestConsumeSSEEventNameFallback(t *testing.T) {
	client, err := New(Options{APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	body := strings.Join([]string{
		"event: message_start",
		`data: {"type":"message_start","message":{"role":"assistant","usage":{"input_tokens":1,"output_tokens":1}}}`,
		``,
		"event: content_block_start",
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		``,
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`,
		``,
		"event: content_block_stop",
		`data: {"type":"content_block_stop","index":0}`,
		``,
		"event: message_stop",
		`data: {}`,
		``,
	}, "\n")
	_, err, events := runConsume(t, client, body)
	if err != nil {
		t.Fatalf("consumeSSE() error = %v", err)
	}
	last := events[len(events)-1]
	if last.Type != provider.EventCompleted || last.Message.Text() != "hi" {
		t.Errorf("last event = %#v", last)
	}
}

func TestConsumeSSEContractErrors(t *testing.T) {
	client, err := New(Options{APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	start := `data: {"type":"message_start","message":{"role":"assistant","usage":{"input_tokens":1,"output_tokens":1}}}`
	textStart := `data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`
	textDelta := `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`
	textStop := `data: {"type":"content_block_stop","index":0}`
	stop := `data: {"type":"message_stop"}`
	join := func(lines ...string) string { return strings.Join(lines, "\n\n") + "\n\n" }

	tests := []struct {
		name string
		body string
	}{
		{
			name: "missing message_start",
			body: join(textStart, textStop, stop),
		},
		{
			name: "missing message_stop",
			body: join(start, textStart, textDelta, textStop),
		},
		{
			name: "unfinished block",
			body: join(start, textStart, textDelta, stop),
		},
		{
			name: "malformed JSON",
			body: join(start, `data: {"type":`),
		},
		{
			name: "unknown delta type",
			body: join(start, textStart, `data: {"type":"content_block_delta","index":0,"delta":{"type":"audio_delta","text":"x"}}`, stop),
		},
		{
			name: "delta for unknown index",
			body: join(start, textDelta, stop),
		},
		{
			name: "text delta on thinking block",
			body: join(start,
				`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking"}}`,
				`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"x"}}`,
				stop),
		},
		{
			name: "unsupported block type",
			body: join(start,
				`data: {"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use"}}`,
				stop),
		},
		{
			name: "duplicate message_start",
			body: join(start, start, textStart, textStop, stop),
		},
		{
			name: "error event",
			body: join(start, `data: {"type":"error","error":{"type":"overloaded_error","message":"busy"}}`),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err, _ := runConsume(t, client, test.body)
			if err == nil {
				t.Fatal("consumeSSE() error = nil")
			}
			if code := model.CodeOf(err); code != model.CodeProvider {
				t.Errorf("error code = %q, want provider (err = %v)", code, err)
			}
		})
	}
}

func TestConsumeSSEErrorEventRetryable(t *testing.T) {
	client, err := New(Options{APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	body := strings.Join([]string{
		`data: {"type":"message_start","message":{"role":"assistant","usage":{"input_tokens":1,"output_tokens":1}}}`,
		``,
		`data: {"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`,
		``,
	}, "\n")
	_, err, _ = runConsume(t, client, body)
	if err == nil {
		t.Fatal("consumeSSE() error = nil")
	}
	typed, ok := err.(*model.Error)
	if !ok {
		t.Fatalf("error type = %T, want *model.Error", err)
	}
	if typed.Code != model.CodeRateLimited || !typed.Retryable {
		t.Errorf("error = %#v, want rate limited retryable", typed)
	}
}
