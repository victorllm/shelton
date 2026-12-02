package anthropic

import (
	"encoding/json"
	"strings"
	"testing"

	"shelton/internal/model"
)

func TestParseResponseThinkingAndToolUse(t *testing.T) {
	client, err := New(Options{APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	parsed, err := client.parseResponse(readFixture(t, "response_tool_thinking.json"))
	if err != nil {
		t.Fatalf("parseResponse() error = %v", err)
	}
	message := parsed.Message
	if message.Role != model.RoleAssistant {
		t.Errorf("role = %q, want assistant", message.Role)
	}
	if got := message.Text(); got != "Reading the file now." {
		t.Errorf("text = %q", got)
	}
	if message.Reasoning == nil {
		t.Fatal("reasoning is nil")
	}
	if message.Reasoning.Text != "I should read the file first." {
		t.Errorf("reasoning text = %q", message.Reasoning.Text)
	}
	if message.Reasoning.Signature != "sig-thinking-1" {
		t.Errorf("reasoning signature = %q", message.Reasoning.Signature)
	}
	if len(message.ToolCalls) != 1 {
		t.Fatalf("tool calls = %d, want 1", len(message.ToolCalls))
	}
	call := message.ToolCalls[0]
	if call.ID != "toolu_01" || call.Name != "read_file" {
		t.Errorf("tool call = %#v", call)
	}
	if string(call.Arguments) != `{"path":"a.txt"}` {
		t.Errorf("tool arguments = %s", call.Arguments)
	}
	if message.FinishReason != "tool_use" {
		t.Errorf("finish reason = %q", message.FinishReason)
	}

	var blocks []persistedThinkingBlock
	if err := json.Unmarshal(message.Extras[thinkingExtrasKey], &blocks); err != nil {
		t.Fatalf("decode persisted thinking: %v", err)
	}
	if len(blocks) != 2 {
		t.Fatalf("persisted thinking blocks = %d, want 2", len(blocks))
	}
	if blocks[0].Type != "thinking" || blocks[0].Signature != "sig-thinking-1" {
		t.Errorf("first persisted block = %#v", blocks[0])
	}
	if blocks[1].Type != "redacted_thinking" || blocks[1].Data != "redacted-payload-1" {
		t.Errorf("second persisted block = %#v", blocks[1])
	}

	wantUsage := model.Usage{
		InputTokens:      80,
		OutputTokens:     20,
		CacheReadTokens:  40,
		CacheWriteTokens: 30,
	}
	if parsed.Usage != wantUsage {
		t.Errorf("usage = %#v, want %#v", parsed.Usage, wantUsage)
	}
	if message.TokenCount != 20 {
		t.Errorf("token count = %d, want 20", message.TokenCount)
	}
}

func TestParseResponseUsageCacheBreakdown(t *testing.T) {
	client, err := New(Options{APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	parsed, err := client.parseResponse([]byte(`{
		"type":"message","role":"assistant",
		"content":[{"type":"text","text":"hi"}],
		"stop_reason":"end_turn",
		"usage":{
			"input_tokens":5,"output_tokens":2,
			"cache_creation":{"ephemeral_5m_input_tokens":7,"ephemeral_1h_input_tokens":3},
			"cache_read":{"ephemeral_5m_input_tokens":11,"ephemeral_1h_input_tokens":2}
		}
	}`))
	if err != nil {
		t.Fatalf("parseResponse() error = %v", err)
	}
	want := model.Usage{InputTokens: 28, OutputTokens: 2, CacheReadTokens: 13, CacheWriteTokens: 10}
	if parsed.Usage != want {
		t.Errorf("usage = %#v, want %#v", parsed.Usage, want)
	}
}

func TestParseResponseErrors(t *testing.T) {
	client, err := New(Options{APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	tests := []struct {
		name string
		body string
		code model.ErrorCode
	}{
		{
			name: "error envelope with HTTP 200",
			body: `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`,
			code: model.CodeProvider,
		},
		{
			name: "unsupported content block",
			body: `{"type":"message","role":"assistant","content":[{"type":"server_tool_use","id":"x"}],"stop_reason":"end_turn"}`,
			code: model.CodeProvider,
		},
		{
			name: "malformed tool input",
			body: `{"type":"message","role":"assistant","content":[{"type":"tool_use","id":"t","name":"x","input":[1]}],"stop_reason":"tool_use"}`,
			code: model.CodeProvider,
		},
		{
			name: "empty assistant content",
			body: `{"type":"message","role":"assistant","content":[],"stop_reason":"end_turn"}`,
			code: model.CodeProvider,
		},
		{
			name: "wrong role",
			body: `{"type":"message","role":"user","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn"}`,
			code: model.CodeProvider,
		},
		{
			name: "malformed JSON",
			body: `{"type":`,
			code: model.CodeProvider,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := client.parseResponse([]byte(test.body))
			if err == nil {
				t.Fatal("parseResponse() error = nil")
			}
			if got := model.CodeOf(err); got != test.code {
				t.Errorf("error code = %q, want %q (err = %v)", got, test.code, err)
			}
		})
	}
}

func TestParseResponseSanitizesProviderEcho(t *testing.T) {
	client, err := New(Options{APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	_, err = client.parseResponse([]byte(`{
		"type":"error",
		"error":{"type":"authentication_error","message":"invalid key ` + testAPIKey + `"}
	}`))
	if err == nil {
		t.Fatal("parseResponse() error = nil")
	}
	if strings.Contains(err.Error(), testAPIKey) {
		t.Fatalf("error leaked the API key: %v", err)
	}
}
