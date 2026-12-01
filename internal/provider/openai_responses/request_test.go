package openairesponses

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"shelton/internal/model"
	"shelton/internal/provider"
)

func newTestClient(t *testing.T) *Client {
	t.Helper()
	client, err := New(Options{Name: "openai", APIKey: "test-key"})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return client
}

func TestBuildRequestMapsItemsAndPreservesIDs(t *testing.T) {
	client := newTestClient(t)
	temperature := 0.2
	extras, err := json.Marshal(persistedItems{
		MessageIDs:      []string{"msg_abc"},
		FunctionCallIDs: map[string]string{"call_1": "fc_abc"},
	})
	if err != nil {
		t.Fatal(err)
	}
	request := provider.Request{
		Model: "gpt-test",
		System: []provider.Block{
			{Text: "first"},
			{Text: ""},
			{Text: "second", Cacheable: true},
		},
		Messages: []model.Message{
			model.UserMessage("hello"),
			{
				Role:    model.RoleAssistant,
				Content: []model.ContentPart{model.TextPart("hi")},
				ToolCalls: []model.ToolCall{{
					ID:        "call_1",
					Name:      "lookup",
					Arguments: json.RawMessage(`{"q":"x"}`),
				}},
				Extras: map[string]json.RawMessage{itemsExtrasKey: extras},
			},
			{
				Role:       model.RoleTool,
				Content:    []model.ContentPart{model.TextPart("result")},
				ToolCallID: "call_1",
				ToolName:   "lookup",
			},
			model.AssistantMessage("done"),
		},
		Tools: []provider.ToolDefinition{{
			Name:        "lookup",
			Description: "look up a thing",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`),
		}},
		Temperature: &temperature,
		MaxTokens:   512,
		CacheKey:    "prompt-cache-key",
	}

	built, err := client.buildRequestWithStream(request, true)
	if err != nil {
		t.Fatalf("buildRequestWithStream() error = %v", err)
	}
	if built.Model != "gpt-test" || built.Instructions != "first\n\nsecond" {
		t.Errorf("model/instructions = %q/%q", built.Model, built.Instructions)
	}
	if !built.Stream || built.Store {
		t.Errorf("stream/store = %v/%v, want true/false", built.Stream, built.Store)
	}
	if built.MaxOutputTokens != 512 || built.PromptCacheKey != "prompt-cache-key" {
		t.Errorf("max_output_tokens/cache key = %d/%q", built.MaxOutputTokens, built.PromptCacheKey)
	}
	if built.Temperature == nil || *built.Temperature != temperature {
		t.Errorf("temperature = %v", built.Temperature)
	}
	if len(built.Tools) != 1 {
		t.Fatalf("tools = %#v", built.Tools)
	}
	tool := built.Tools[0]
	if tool.Type != "function" || tool.Name != "lookup" || tool.Description != "look up a thing" {
		t.Errorf("tool = %#v", tool)
	}

	if len(built.Input) != 5 {
		t.Fatalf("input items = %d, want 5", len(built.Input))
	}
	user, ok := built.Input[0].(requestMessageItem)
	if !ok || user.Role != "user" || user.Type != "message" {
		t.Fatalf("input[0] = %#v", built.Input[0])
	}
	if !reflect.DeepEqual(user.Content, []requestContentPart{{Type: "input_text", Text: "hello"}}) {
		t.Errorf("user content = %#v", user.Content)
	}

	assistant, ok := built.Input[1].(requestMessageItem)
	if !ok || assistant.Role != "assistant" || assistant.ID != "msg_abc" {
		t.Fatalf("input[1] = %#v", built.Input[1])
	}
	if !reflect.DeepEqual(assistant.Content, []requestContentPart{{Type: "output_text", Text: "hi"}}) {
		t.Errorf("assistant content = %#v", assistant.Content)
	}

	call, ok := built.Input[2].(requestFunctionCallItem)
	if !ok || call.ID != "fc_abc" || call.CallID != "call_1" || call.Name != "lookup" {
		t.Fatalf("input[2] = %#v", built.Input[2])
	}
	if call.Arguments != `{"q":"x"}` {
		t.Errorf("arguments = %q", call.Arguments)
	}

	output, ok := built.Input[3].(requestFunctionCallOutputItem)
	if !ok || output.CallID != "call_1" || output.Output != "result" {
		t.Fatalf("input[3] = %#v", built.Input[3])
	}

	final, ok := built.Input[4].(requestMessageItem)
	if !ok || final.Role != "assistant" || final.ID != "" {
		t.Fatalf("input[4] = %#v", built.Input[4])
	}

	// Marshal to ensure the wire shape is valid and deterministic enough to
	// inspect. Streaming and non-streaming share this builder.
	payload, err := json.Marshal(built)
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	for _, want := range []string{
		`"type":"function_call"`,
		`"call_id":"call_1"`,
		`"type":"function_call_output"`,
		`"type":"output_text"`,
		`"store":false`,
		`"stream":true`,
		`"prompt_cache_key":"prompt-cache-key"`,
	} {
		if !strings.Contains(string(payload), want) {
			t.Errorf("payload missing %s:\n%s", want, payload)
		}
	}
}

func TestBuildRequestImages(t *testing.T) {
	client := newTestClient(t)
	request := provider.Request{
		Model: "gpt-test",
		Messages: []model.Message{{
			Role: model.RoleUser,
			Content: []model.ContentPart{
				model.TextPart("describe"),
				model.ImagePart("https://example.com/a.png", "image/png"),
				{Type: model.ContentImage, Data: "aGVsbG8=", MIMEType: "image/png"},
			},
		}},
	}
	built, err := client.buildRequestWithStream(request, false)
	if err != nil {
		t.Fatalf("buildRequestWithStream() error = %v", err)
	}
	if built.Stream {
		t.Error("stream = true, want false")
	}
	item := built.Input[0].(requestMessageItem)
	want := []requestContentPart{
		{Type: "input_text", Text: "describe"},
		{Type: "input_image", ImageURL: "https://example.com/a.png"},
		{Type: "input_image", ImageURL: "data:image/png;base64,aGVsbG8="},
	}
	if !reflect.DeepEqual(item.Content, want) {
		t.Errorf("content = %#v", item.Content)
	}
}

func TestBuildRequestRejectsUnsupportedContent(t *testing.T) {
	client := newTestClient(t)
	cases := []struct {
		name    string
		message model.Message
	}{
		{
			name: "local image path",
			message: model.Message{Role: model.RoleUser, Content: []model.ContentPart{
				{Type: model.ContentImage, Path: "/tmp/a.png"},
			}},
		},
		{
			name: "file content",
			message: model.Message{Role: model.RoleUser, Content: []model.ContentPart{
				model.FilePart("/tmp/a.txt", "a.txt", "text/plain"),
			}},
		},
		{
			name: "image in assistant output",
			message: model.Message{Role: model.RoleAssistant, Content: []model.ContentPart{
				model.ImagePart("https://example.com/a.png", "image/png"),
			}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := client.buildRequestWithStream(provider.Request{
				Model:    "gpt-test",
				Messages: []model.Message{tc.message},
			}, true)
			if err == nil {
				t.Fatal("buildRequestWithStream() succeeded, want error")
			}
			if code := model.CodeOf(err); code != model.CodeInvalidInput {
				t.Errorf("code = %q, want invalid input", code)
			}
		})
	}
}

func TestBuildRequestWithoutCredentialsOrTools(t *testing.T) {
	client, err := New(Options{Name: "local"})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	built, err := client.buildRequestWithStream(provider.Request{
		Model:    "gpt-test",
		System:   []provider.Block{{Text: "system"}},
		Messages: []model.Message{model.UserMessage("hi")},
	}, false)
	if err != nil {
		t.Fatalf("buildRequestWithStream() error = %v", err)
	}
	if len(built.Tools) != 0 {
		t.Errorf("tools = %#v, want none", built.Tools)
	}
	if built.Instructions != "system" {
		t.Errorf("instructions = %q", built.Instructions)
	}
}
