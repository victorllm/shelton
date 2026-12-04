package openaichat

import (
	"strings"
	"testing"

	"shelton/internal/model"
	"shelton/internal/provider"
)

func newParseClient(t *testing.T) *Client {
	t.Helper()
	client, err := New(Options{BaseURL: "http://127.0.0.1:1/v1", APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return client
}

func TestParseResponseSuccess(t *testing.T) {
	client := newParseClient(t)
	tests := []struct {
		name       string
		payload    string
		wantText   string
		wantReason string
		wantCalls  int
		wantArg    string
		wantUsage  model.Usage
		wantFinish string
	}{
		{
			name:       "text",
			payload:    `{"choices":[{"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}]}`,
			wantText:   "hello",
			wantFinish: "stop",
		},
		{
			name:     "content array",
			payload:  `{"choices":[{"message":{"role":"assistant","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]}}]}`,
			wantText: "ab",
		},
		{
			name:     "missing role tolerated",
			payload:  `{"choices":[{"message":{"content":"no role"}}]}`,
			wantText: "no role",
		},
		{
			name:      "null content with tool call",
			payload:   `{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"search","arguments":"{\"q\":\"x\"}"}}]}}]}`,
			wantCalls: 1,
			wantArg:   `{"q":"x"}`,
		},
		{
			name:      "object arguments canonicalized",
			payload:   `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c1","function":{"name":"lookup","arguments":{"b":2,"a":1}}}]}}]}`,
			wantCalls: 1,
			wantArg:   `{"a":1,"b":2}`,
		},
		{
			name:      "empty arguments become object",
			payload:   `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c1","function":{"name":"noop","arguments":""}}]}}]}`,
			wantCalls: 1,
			wantArg:   `{}`,
		},
		{
			name:      "missing arguments become object",
			payload:   `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c1","function":{"name":"noop"}}]}}]}`,
			wantCalls: 1,
			wantArg:   `{}`,
		},
		{
			name:       "reasoning_content",
			payload:    `{"choices":[{"message":{"role":"assistant","content":"x","reasoning_content":"deep"}}]}`,
			wantText:   "x",
			wantReason: "deep",
		},
		{
			name:       "reasoning fallback",
			payload:    `{"choices":[{"message":{"role":"assistant","content":"x","reasoning":"shallow"}}]}`,
			wantText:   "x",
			wantReason: "shallow",
		},
		{
			name:      "usage with details",
			payload:   `{"choices":[{"message":{"role":"assistant","content":"x"}}],"usage":{"prompt_tokens":10,"completion_tokens":4,"prompt_tokens_details":{"cached_tokens":3},"completion_tokens_details":{"reasoning_tokens":2}}}`,
			wantText:  "x",
			wantUsage: model.Usage{InputTokens: 10, OutputTokens: 4, CacheReadTokens: 3, ReasoningTokens: 2},
		},
		{
			name:      "usage with deepseek cache fields",
			payload:   `{"choices":[{"message":{"role":"assistant","content":"x"}}],"usage":{"prompt_tokens":10,"completion_tokens":4,"prompt_cache_hit_tokens":6}}`,
			wantText:  "x",
			wantUsage: model.Usage{InputTokens: 10, OutputTokens: 4, CacheReadTokens: 6},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response, err := client.parseResponse([]byte(test.payload))
			if err != nil {
				t.Fatalf("parseResponse() error = %v", err)
			}
			if response.Message.Text() != test.wantText {
				t.Errorf("text = %q, want %q", response.Message.Text(), test.wantText)
			}
			if test.wantReason == "" {
				if response.Message.Reasoning != nil {
					t.Errorf("reasoning = %#v, want nil", response.Message.Reasoning)
				}
			} else if response.Message.Reasoning == nil || response.Message.Reasoning.Text != test.wantReason {
				t.Errorf("reasoning = %#v, want %q", response.Message.Reasoning, test.wantReason)
			}
			if len(response.Message.ToolCalls) != test.wantCalls {
				t.Fatalf("tool calls = %d, want %d", len(response.Message.ToolCalls), test.wantCalls)
			}
			if test.wantArg != "" && string(response.Message.ToolCalls[0].Arguments) != test.wantArg {
				t.Errorf("arguments = %s, want %s", response.Message.ToolCalls[0].Arguments, test.wantArg)
			}
			if response.Usage != test.wantUsage {
				t.Errorf("usage = %#v, want %#v", response.Usage, test.wantUsage)
			}
			if response.Message.FinishReason != test.wantFinish {
				t.Errorf("finish reason = %q, want %q", response.Message.FinishReason, test.wantFinish)
			}
		})
	}
}

func TestParseResponseErrors(t *testing.T) {
	client := newParseClient(t)
	tests := []struct {
		name         string
		payload      string
		wantContains string
	}{
		{
			name:         "no choices",
			payload:      `{"choices":[]}`,
			wantContains: "no choices",
		},
		{
			name:         "missing choices",
			payload:      `{"id":"x"}`,
			wantContains: "no choices",
		},
		{
			name:         "null message",
			payload:      `{"choices":[{"message":null}]}`,
			wantContains: "no message",
		},
		{
			name:         "wrong role",
			payload:      `{"choices":[{"message":{"role":"tool","content":"x"}}]}`,
			wantContains: "want assistant",
		},
		{
			name:         "invalid content shape",
			payload:      `{"choices":[{"message":{"role":"assistant","content":42}}]}`,
			wantContains: "invalid assistant content",
		},
		{
			name:         "unsupported content part",
			payload:      `{"choices":[{"message":{"role":"assistant","content":[{"type":"image_url","image_url":{"url":"x"}}]}}]}`,
			wantContains: "unsupported content part",
		},
		{
			name:         "empty assistant message",
			payload:      `{"choices":[{"message":{"role":"assistant","content":""}}]}`,
			wantContains: "invalid assistant message",
		},
		{
			name:         "tool call without id",
			payload:      `{"choices":[{"message":{"role":"assistant","tool_calls":[{"function":{"name":"f","arguments":"{}"}}]}}]}`,
			wantContains: "no id",
		},
		{
			name:         "tool call wrong type",
			payload:      `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c1","type":"custom","function":{"name":"f","arguments":"{}"}}]}}]}`,
			wantContains: "unsupported type",
		},
		{
			name:         "tool call without name",
			payload:      `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c1","function":{"arguments":"{}"}}]}}]}`,
			wantContains: "no function name",
		},
		{
			name:         "malformed tool arguments",
			payload:      `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c1","function":{"name":"f","arguments":"not json sk-test-SECRET-1234567890abcdef"}}]}}]}`,
			wantContains: "malformed JSON arguments",
		},
		{
			name:         "non-object tool arguments",
			payload:      `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c1","function":{"name":"f","arguments":"[1,2]"}}]}}]}`,
			wantContains: "malformed JSON arguments",
		},
		{
			name:         "duplicate tool call ids",
			payload:      `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c1","function":{"name":"a","arguments":"{}"}},{"id":"c1","function":{"name":"b","arguments":"{}"}}]}}]}`,
			wantContains: "duplicate tool call id",
		},
		{
			name:         "negative usage",
			payload:      `{"choices":[{"message":{"role":"assistant","content":"x"}}],"usage":{"prompt_tokens":-1}}`,
			wantContains: "invalid usage",
		},
		{
			name:         "error envelope",
			payload:      `{"error":{"message":"overloaded","type":"server_error"}}`,
			wantContains: "overloaded",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := client.parseResponse([]byte(test.payload))
			if !model.IsCode(err, model.CodeProvider) {
				t.Fatalf("parseResponse() = %v, want provider error", err)
			}
			if model.IsRetryable(err) {
				t.Error("contract error must not be retryable")
			}
			if !strings.Contains(err.Error(), test.wantContains) {
				t.Errorf("error = %v, want substring %q", err, test.wantContains)
			}
			if strings.Contains(err.Error(), testAPIKey) {
				t.Error("error message contains the API key")
			}
		})
	}
}

func TestParseResponseRedactsProviderError(t *testing.T) {
	client := newParseClient(t)
	_, err := client.parseResponse([]byte(
		`{"error":{"message":"invalid credential ` + testAPIKey + `","type":"auth"}}`,
	))
	if err == nil {
		t.Fatal("parseResponse() = nil, want error")
	}
	if strings.Contains(err.Error(), testAPIKey) {
		t.Errorf("error leaks API key: %v", err)
	}
}

func TestParseResponseDoesNotEchoToolArguments(t *testing.T) {
	client := newParseClient(t)
	payload := `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c1","function":{"name":"f","arguments":"user secret sk-test-SECRET-1234567890abcdef"}}]}}]}`
	_, err := client.parseResponse([]byte(payload))
	if err == nil {
		t.Fatal("parseResponse() = nil, want error")
	}
	if strings.Contains(err.Error(), "user secret") {
		t.Errorf("error echoes tool arguments: %v", err)
	}
}

func TestParseResponseReportsTruncatedToolArguments(t *testing.T) {
	client := newParseClient(t)
	payload := `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c1","function":{"name":"terminal","arguments":"{\"command\":\"cat > x"}}]},"finish_reason":"length"}]}`
	_, err := client.parseResponse([]byte(payload))
	if err == nil {
		t.Fatal("parseResponse() = nil, want error")
	}
	for _, want := range []string{"finish_reason=length", "truncated"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want substring %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "cat > x") {
		t.Errorf("error echoes tool arguments: %v", err)
	}
}

func TestParseResponseUsageTokenCount(t *testing.T) {
	client := newParseClient(t)
	response, err := client.parseResponse([]byte(
		`{"choices":[{"message":{"role":"assistant","content":"x"}}],"usage":{"prompt_tokens":7,"completion_tokens":3}}`,
	))
	if err != nil {
		t.Fatalf("parseResponse() error = %v", err)
	}
	if response.Message.TokenCount != 3 {
		t.Errorf("message token count = %d, want 3", response.Message.TokenCount)
	}
	if response.Usage.InputTokens != 7 || response.Usage.OutputTokens != 3 {
		t.Errorf("usage = %#v", response.Usage)
	}
}

var _ provider.Provider = (*Client)(nil)
