package openairesponses

import (
	"encoding/json"
	"testing"

	"shelton/internal/model"
)

func TestParseResponseMessageReasoningAndIDs(t *testing.T) {
	client := newTestClient(t)
	body := []byte(`{
		"id":"resp_1","object":"response","status":"completed","model":"gpt-test",
		"output":[
			{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"considered"}]},
			{"type":"message","id":"msg_1","role":"assistant",
			 "content":[{"type":"output_text","text":"Hello"},{"type":"refusal","refusal":" no"}]},
			{"type":"message","id":"msg_2","role":"assistant",
			 "content":[{"type":"output_text","text":"!"}]}
		],
		"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15,
			"input_tokens_details":{"cached_tokens":4},
			"output_tokens_details":{"reasoning_tokens":2}}
	}`)
	parsed, err := client.parseResponse(body)
	if err != nil {
		t.Fatalf("parseResponse() error = %v", err)
	}
	if parsed.Message.Text() != "Hello no!" {
		t.Errorf("text = %q", parsed.Message.Text())
	}
	if parsed.Message.Reasoning == nil || parsed.Message.Reasoning.Text != "considered" {
		t.Errorf("reasoning = %#v", parsed.Message.Reasoning)
	}
	if parsed.Message.FinishReason != "stop" {
		t.Errorf("finish reason = %q", parsed.Message.FinishReason)
	}
	if parsed.Message.TokenCount != 5 {
		t.Errorf("token count = %d", parsed.Message.TokenCount)
	}
	wantUsage := model.Usage{InputTokens: 10, OutputTokens: 5, CacheReadTokens: 4, ReasoningTokens: 2}
	if parsed.Usage != wantUsage {
		t.Errorf("usage = %#v, want %#v", parsed.Usage, wantUsage)
	}

	raw, ok := parsed.Message.Extras[itemsExtrasKey]
	if !ok {
		t.Fatalf("extras missing %q: %#v", itemsExtrasKey, parsed.Message.Extras)
	}
	var items persistedItems
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatal(err)
	}
	if len(items.MessageIDs) != 2 || items.MessageIDs[0] != "msg_1" || items.MessageIDs[1] != "msg_2" {
		t.Errorf("message ids = %v", items.MessageIDs)
	}
	if len(items.FunctionCallIDs) != 0 {
		t.Errorf("function call ids = %v", items.FunctionCallIDs)
	}
}

func TestParseResponseFunctionCalls(t *testing.T) {
	client := newTestClient(t)
	body := []byte(`{
		"status":"completed",
		"output":[
			{"type":"message","id":"msg_1","role":"assistant",
			 "content":[{"type":"output_text","text":"checking"}]},
			{"type":"function_call","id":"fc_1","call_id":"call_1","name":"lookup",
			 "arguments":"{\"q\":\"x\"}"},
			{"type":"function_call","id":"fc_2","call_id":"call_2","name":"noargs",
			 "arguments":""}
		]
	}`)
	parsed, err := client.parseResponse(body)
	if err != nil {
		t.Fatalf("parseResponse() error = %v", err)
	}
	if parsed.Message.FinishReason != "tool_calls" {
		t.Errorf("finish reason = %q", parsed.Message.FinishReason)
	}
	if len(parsed.Message.ToolCalls) != 2 {
		t.Fatalf("tool calls = %#v", parsed.Message.ToolCalls)
	}
	first := parsed.Message.ToolCalls[0]
	if first.ID != "call_1" || first.Name != "lookup" || string(first.Arguments) != `{"q":"x"}` {
		t.Errorf("first call = %#v", first)
	}
	if string(parsed.Message.ToolCalls[1].Arguments) != `{}` {
		t.Errorf("empty arguments = %q", parsed.Message.ToolCalls[1].Arguments)
	}
	var items persistedItems
	if err := json.Unmarshal(parsed.Message.Extras[itemsExtrasKey], &items); err != nil {
		t.Fatal(err)
	}
	if items.FunctionCallIDs["call_1"] != "fc_1" || items.FunctionCallIDs["call_2"] != "fc_2" {
		t.Errorf("function call ids = %v", items.FunctionCallIDs)
	}
}

func TestParseResponseIncomplete(t *testing.T) {
	client := newTestClient(t)
	body := []byte(`{
		"status":"incomplete",
		"incomplete_details":{"reason":"max_output_tokens"},
		"output":[{"type":"message","role":"assistant",
			"content":[{"type":"output_text","text":"partial"}]}]
	}`)
	parsed, err := client.parseResponse(body)
	if err != nil {
		t.Fatalf("parseResponse() error = %v", err)
	}
	if parsed.Message.Text() != "partial" || parsed.Message.FinishReason != "incomplete" {
		t.Errorf("message = %#v", parsed.Message)
	}
}

func TestParseResponseErrors(t *testing.T) {
	cases := []struct {
		name string
		body string
		code model.ErrorCode
	}{
		{
			name: "error envelope",
			body: `{"status":"failed","error":{"code":"server_error","message":"boom"}}`,
			code: model.CodeProvider,
		},
		{
			name: "failed without details",
			body: `{"status":"failed"}`,
			code: model.CodeProvider,
		},
		{
			name: "malformed json",
			body: `{`,
			code: model.CodeProvider,
		},
		{
			name: "empty assistant",
			body: `{"status":"completed","output":[]}`,
			code: model.CodeProvider,
		},
		{
			name: "missing call id",
			body: `{"status":"completed","output":[
				{"type":"function_call","name":"lookup","arguments":"{}"}]}`,
			code: model.CodeProvider,
		},
		{
			name: "malformed arguments",
			body: `{"status":"completed","output":[
				{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"not json"}]}`,
			code: model.CodeProvider,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := newTestClient(t)
			_, err := client.parseResponse([]byte(tc.body))
			if err == nil {
				t.Fatal("parseResponse() succeeded, want error")
			}
			if got := model.CodeOf(err); got != tc.code {
				t.Errorf("code = %q, want %q (err = %v)", got, tc.code, err)
			}
		})
	}
}

func TestParseResponseIgnoresUnknownItems(t *testing.T) {
	client := newTestClient(t)
	body := []byte(`{
		"status":"completed",
		"output":[
			{"type":"web_search_call","id":"ws_1"},
			{"type":"message","role":"assistant",
			 "content":[{"type":"output_text","text":"ok"},{"type":"annotation","text":"ignored"}]}
		]
	}`)
	parsed, err := client.parseResponse(body)
	if err != nil {
		t.Fatalf("parseResponse() error = %v", err)
	}
	if parsed.Message.Text() != "ok" {
		t.Errorf("text = %q", parsed.Message.Text())
	}
}
