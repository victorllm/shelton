package anthropic

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"shelton/internal/model"
	"shelton/internal/provider"
)

var updateGolden = flag.Bool("update", false, "rewrite golden request fixtures")

func multiturnRequest() provider.Request {
	return provider.Request{
		Model: "claude-sonnet-5-5",
		System: []provider.Block{
			{Text: "You are Shelton.", Cacheable: true},
			{Text: "Stable tool instructions.", Cacheable: true},
			{Text: "Session-specific memory."},
		},
		Messages: []model.Message{
			model.UserMessage("read a.txt and stat it"),
			{
				Role:    model.RoleAssistant,
				Content: []model.ContentPart{model.TextPart("Reading the file now.")},
				ToolCalls: []model.ToolCall{
					{ID: "toolu_1", Name: "read_file", Arguments: json.RawMessage(`{"path":"a.txt"}`)},
					{ID: "toolu_2", Name: "stat", Arguments: json.RawMessage(`{"path":"a.txt"}`)},
				},
				Extras: map[string]json.RawMessage{
					thinkingExtrasKey: json.RawMessage(`[
						{"type":"thinking","thinking":"need the file","signature":"sig-1"},
						{"type":"redacted_thinking","data":"opaque-1"}
					]`),
				},
			},
			model.ToolMessage(model.ToolResult{CallID: "toolu_1", Name: "read_file", Content: "hello"}),
			model.ToolMessage(model.ToolResult{CallID: "toolu_2", Name: "stat", Content: "denied", IsError: true}),
		},
		Tools: []provider.ToolDefinition{
			{
				Name:        "read_file",
				Description: "Read a file",
				Parameters:  json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`),
			},
			{
				Name:        "stat",
				Description: "Stat a file",
				Parameters:  json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`),
			},
		},
		Temperature: float64Ptr(0.2),
		MaxTokens:   1024,
	}
}

func TestBuildRequestGolden(t *testing.T) {
	client, err := New(Options{APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	built, err := client.buildRequestWithStream(multiturnRequest(), true)
	if err != nil {
		t.Fatalf("buildRequestWithStream() error = %v", err)
	}
	encoded, err := json.MarshalIndent(built, "", "  ")
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	encoded = append(encoded, '\n')

	path := filepath.Join("testdata", "request_multiturn.golden.json")
	if *updateGolden {
		if err := os.WriteFile(path, encoded, 0o600); err != nil {
			t.Fatalf("write golden: %v", err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden: %v (run go test -run TestBuildRequestGolden -update)", err)
	}
	if string(encoded) != string(want) {
		t.Errorf("request wire format changed\n--- got ---\n%s\n--- want ---\n%s", encoded, want)
	}
}

func TestBuildRequestCacheBreakpoints(t *testing.T) {
	client, err := New(Options{APIKey: testAPIKey, CacheTTL: "1h"})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	built, err := client.buildRequestWithStream(multiturnRequest(), true)
	if err != nil {
		t.Fatalf("buildRequestWithStream() error = %v", err)
	}
	if count := countCacheBreakpoints(built); count != 3 {
		t.Fatalf("cache breakpoints = %d, want 3", count)
	}
	if built.System[1].CacheControl == nil || built.System[1].CacheControl.TTL != "1h" {
		t.Errorf("system cache breakpoint = %#v, want ttl 1h", built.System[1].CacheControl)
	}
	if built.System[2].CacheControl != nil {
		t.Error("non-cacheable system block received a breakpoint")
	}
	if built.Tools[1].CacheControl == nil {
		t.Error("last tool definition has no cache breakpoint")
	}
	if built.Tools[0].CacheControl != nil {
		t.Error("first tool definition must not carry a breakpoint")
	}

	last := built.Messages[len(built.Messages)-1]
	if last.Role != "user" || len(last.Content) != 2 {
		t.Fatalf("grouped tool results = %#v, want one user message with two blocks", last)
	}
	second, ok := last.Content[1].(toolResultRequestBlock)
	if !ok {
		t.Fatalf("last content block = %T, want tool_result", last.Content[1])
	}
	if second.ToolUseID != "toolu_2" || !second.IsError {
		t.Errorf("second tool result = %#v, want toolu_2 is_error", second)
	}
	if second.CacheControl == nil || second.CacheControl.TTL != "1h" {
		t.Errorf("tail breakpoint = %#v, want ttl 1h", second.CacheControl)
	}

	assistant, ok := built.Messages[1].Content[0].(thinkingRequestBlock)
	if !ok {
		t.Fatalf("first assistant block = %T, want thinking", built.Messages[1].Content[0])
	}
	if assistant.Signature != "sig-1" || assistant.Thinking != "need the file" {
		t.Errorf("thinking replay = %#v", assistant)
	}
	if _, ok := built.Messages[1].Content[1].(redactedThinkingRequestBlock); !ok {
		t.Errorf("second assistant block = %T, want redacted_thinking", built.Messages[1].Content[1])
	}
	for i, raw := range built.Messages[1].Content[3:] {
		if _, ok := raw.(toolUseRequestBlock); !ok {
			t.Errorf("assistant block %d = %T, want tool_use", i+3, raw)
		}
	}
}

func TestBuildRequestRejectsInvalidInput(t *testing.T) {
	client, err := New(Options{APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	tests := []struct {
		name    string
		request provider.Request
		code    model.ErrorCode
	}{
		{
			name: "temperature above one",
			request: provider.Request{
				Model:       "claude-sonnet-5-5",
				Messages:    []model.Message{model.UserMessage("hi")},
				Temperature: float64Ptr(1.2),
			},
			code: model.CodeInvalidInput,
		},
		{
			name: "stored thinking without signature",
			request: provider.Request{
				Model: "claude-sonnet-5-5",
				Messages: []model.Message{
					{Role: model.RoleAssistant,
						Content: []model.ContentPart{model.TextPart("hi")},
						Extras: map[string]json.RawMessage{
							thinkingExtrasKey: json.RawMessage(`[{"type":"thinking","thinking":"x"}]`),
						}},
					model.UserMessage("again"),
				},
			},
			code: model.CodeInvalidInput,
		},
		{
			name: "unsupported user content type",
			request: provider.Request{
				Model: "claude-sonnet-5-5",
				Messages: []model.Message{
					{Role: model.RoleUser, Content: []model.ContentPart{{Type: model.ContentFile, URL: "file:///etc/passwd"}}},
				},
			},
			code: model.CodeInvalidInput,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := client.buildRequestWithStream(test.request, true)
			if err == nil {
				t.Fatal("buildRequestWithStream() error = nil")
			}
			if code := model.CodeOf(err); code != test.code {
				t.Errorf("error code = %q, want %q (err = %v)", code, test.code, err)
			}
		})
	}
}

func TestConvertImageDataURI(t *testing.T) {
	block, err := convertImage(model.ContentPart{
		Type: model.ContentImage,
		URL:  "data:image/png;base64,aGVsbG8=",
	})
	if err != nil {
		t.Fatalf("convertImage() error = %v", err)
	}
	if block.Source.Type != "base64" || block.Source.MediaType != "image/png" || block.Source.Data != "aGVsbG8=" {
		t.Errorf("image block = %#v", block)
	}
	if _, err := convertImage(model.ContentPart{Type: model.ContentImage, URL: "file:///tmp/a.png"}); err == nil {
		t.Error("local path image must be rejected")
	}
}

func TestToolResultIsError(t *testing.T) {
	message := model.ToolMessage(model.ToolResult{CallID: "c", Name: "n", Content: "x", IsError: true})
	if !toolResultIsError(message) {
		t.Error("is_error was not preserved")
	}
	if toolResultIsError(model.ToolMessage(model.ToolResult{CallID: "c", Name: "n", Content: "x"})) {
		t.Error("plain result reported as error")
	}
}

func TestSanitizeRemovesAPIKey(t *testing.T) {
	client, err := New(Options{APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	text := client.sanitize("bad key " + testAPIKey + " rejected")
	if strings.Contains(text, testAPIKey) {
		t.Fatalf("sanitize leaked the API key: %q", text)
	}
}
