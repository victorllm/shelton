package openaichat

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"shelton/internal/model"
	"shelton/internal/provider"
)

func TestBuildRequestTextContent(t *testing.T) {
	request := provider.Request{
		Model: "m",
		Messages: []model.Message{{
			Role: model.RoleUser,
			Content: []model.ContentPart{
				model.TextPart("hello "),
				model.TextPart("world"),
			},
		}},
	}
	built, err := buildRequest(request)
	if err != nil {
		t.Fatalf("buildRequest() error = %v", err)
	}
	if len(built.Messages) != 1 {
		t.Fatalf("messages = %d, want 1", len(built.Messages))
	}
	content, ok := built.Messages[0].Content.(string)
	if !ok || content != "hello world" {
		t.Errorf("content = %#v, want joined string", built.Messages[0].Content)
	}
	if built.Tools != nil {
		t.Errorf("tools = %#v, want nil", built.Tools)
	}
}

func TestBuildRequestMultimodalContent(t *testing.T) {
	request := provider.Request{
		Model: "m",
		Messages: []model.Message{{
			Role: model.RoleUser,
			Content: []model.ContentPart{
				model.TextPart("describe"),
				model.ImagePart("https://example.com/a.png", "image/png"),
				{Type: model.ContentImage, Data: "aGVsbG8=", MIMEType: "image/jpeg"},
			},
		}},
	}
	built, err := buildRequest(request)
	if err != nil {
		t.Fatalf("buildRequest() error = %v", err)
	}
	parts, ok := built.Messages[0].Content.([]chatContentPart)
	if !ok {
		t.Fatalf("content type = %T, want []chatContentPart", built.Messages[0].Content)
	}
	if len(parts) != 3 {
		t.Fatalf("parts = %d, want 3", len(parts))
	}
	if parts[0].Type != "text" || parts[0].Text != "describe" {
		t.Errorf("text part = %#v", parts[0])
	}
	if parts[1].Type != "image_url" || parts[1].ImageURL == nil ||
		parts[1].ImageURL.URL != "https://example.com/a.png" {
		t.Errorf("url image part = %#v", parts[1])
	}
	if parts[2].ImageURL == nil ||
		parts[2].ImageURL.URL != "data:image/jpeg;base64,aGVsbG8=" {
		t.Errorf("data image part = %#v", parts[2])
	}
}

func TestBuildRequestRejectsUnsupportedContent(t *testing.T) {
	tests := []struct {
		name string
		part model.ContentPart
	}{
		{
			name: "local image path",
			part: model.ContentPart{Type: model.ContentImage, Path: "/tmp/a.png"},
		},
		{
			name: "file part",
			part: model.FilePart("/tmp/a.pdf", "a.pdf", "application/pdf"),
		},
		{
			name: "inline image without mime",
			part: model.ContentPart{Type: model.ContentImage, Data: "aGVsbG8="},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := provider.Request{
				Model: "m",
				Messages: []model.Message{{
					Role:    model.RoleUser,
					Content: []model.ContentPart{model.TextPart("x"), test.part},
				}},
			}
			if _, err := buildRequest(request); !model.IsCode(err, model.CodeInvalidInput) {
				t.Fatalf("buildRequest() = %v, want invalid input", err)
			}
		})
	}
}

func TestBuildRequestToolMessageAndCalls(t *testing.T) {
	request := provider.Request{
		Model: "m",
		Messages: []model.Message{
			model.UserMessage("read it"),
			{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{
				{ID: "call-1", Name: "read_file", Arguments: json.RawMessage(`{"path":"a"}`)},
			}},
			model.ToolMessage(model.ToolResult{CallID: "call-1", Name: "read_file"}),
		},
	}
	built, err := buildRequest(request)
	if err != nil {
		t.Fatalf("buildRequest() error = %v", err)
	}
	if len(built.Messages) != 3 {
		t.Fatalf("messages = %d, want 3", len(built.Messages))
	}
	assistant := built.Messages[1]
	if assistant.Content != nil {
		t.Errorf("assistant content = %#v, want nil", assistant.Content)
	}
	if len(assistant.ToolCalls) != 1 || assistant.ToolCalls[0].Type != "function" ||
		assistant.ToolCalls[0].Function.Name != "read_file" ||
		assistant.ToolCalls[0].Function.Arguments != `{"path":"a"}` {
		t.Errorf("assistant tool calls = %#v", assistant.ToolCalls)
	}
	toolMessage := built.Messages[2]
	if toolMessage.ToolCallID != "call-1" {
		t.Errorf("tool_call_id = %q", toolMessage.ToolCallID)
	}
	content, ok := toolMessage.Content.(string)
	if !ok || content != "" {
		t.Errorf("empty tool content = %#v, want empty string", toolMessage.Content)
	}
}

func TestBuildRequestSystemBlocks(t *testing.T) {
	request := provider.Request{
		Model:    "m",
		System:   []provider.Block{{Text: "a"}, {Text: ""}, {Text: "b"}},
		Messages: []model.Message{model.UserMessage("hi")},
	}
	built, err := buildRequest(request)
	if err != nil {
		t.Fatalf("buildRequest() error = %v", err)
	}
	if len(built.Messages) != 2 {
		t.Fatalf("messages = %d, want system+user", len(built.Messages))
	}
	if built.Messages[0].Role != "system" || built.Messages[0].Content != "a\n\nb" {
		t.Errorf("system message = %#v", built.Messages[0])
	}
}

func TestBuildRequestDefaultToolParameters(t *testing.T) {
	request := provider.Request{
		Model:    "m",
		Messages: []model.Message{model.UserMessage("hi")},
		Tools:    []provider.ToolDefinition{{Name: "no_args"}},
	}
	built, err := buildRequest(request)
	if err != nil {
		t.Fatalf("buildRequest() error = %v", err)
	}
	if len(built.Tools) != 1 {
		t.Fatalf("tools = %d, want 1", len(built.Tools))
	}
	var parameters map[string]any
	if err := json.Unmarshal(built.Tools[0].Function.Parameters, &parameters); err != nil {
		t.Fatalf("decode parameters: %v", err)
	}
	if parameters["type"] != "object" {
		t.Errorf("default parameters = %s", built.Tools[0].Function.Parameters)
	}
}

func TestBuildRequestRejectsSystemMessages(t *testing.T) {
	request := provider.Request{
		Model:    "m",
		Messages: []model.Message{model.SystemMessage("system"), model.UserMessage("hi")},
	}
	if _, err := buildRequest(request); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("buildRequest() = %v, want invalid input", err)
	}
}

func TestBuildRequestJSONOmitsUnsetOptions(t *testing.T) {
	request := provider.Request{
		Model:    "m",
		Messages: []model.Message{model.UserMessage("hi")},
	}
	built, err := buildRequest(request)
	if err != nil {
		t.Fatalf("buildRequest() error = %v", err)
	}
	encoded, err := json.Marshal(built)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	body := string(encoded)
	for _, forbidden := range []string{`"tools"`, `"temperature"`, `"max_tokens"`} {
		if strings.Contains(body, forbidden) {
			t.Errorf("request body contains %s: %s", forbidden, body)
		}
	}
	if !strings.Contains(body, `"stream":false`) {
		t.Errorf("request body missing stream flag: %s", body)
	}
}

func TestNormalizeBaseURL(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "default", input: "", want: defaultBaseURL},
		{name: "trailing slash", input: "https://example.com/v1/", want: "https://example.com/v1"},
		{name: "multiple trailing slashes", input: "http://127.0.0.1:8080/v1///", want: "http://127.0.0.1:8080/v1"},
		{name: "surrounding whitespace", input: "  https://example.com/v1  ", want: "https://example.com/v1"},
		{name: "bad scheme", input: "ftp://example.com/v1", wantErr: true},
		{name: "missing scheme", input: "example.com/v1", wantErr: true},
		{name: "userinfo", input: "https://user:pass@example.com/v1", wantErr: true},
		{name: "query", input: "https://example.com/v1?key=secret", wantErr: true},
		{name: "fragment", input: "https://example.com/v1#frag", wantErr: true},
		{name: "missing host", input: "http:///v1", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := normalizeBaseURL(test.input)
			if test.wantErr {
				if err == nil {
					t.Fatalf("normalizeBaseURL(%q) = %q, want error", test.input, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("normalizeBaseURL(%q) error = %v", test.input, err)
			}
			if got != test.want {
				t.Errorf("normalizeBaseURL(%q) = %q, want %q", test.input, got, test.want)
			}
		})
	}
}

func TestNewValidation(t *testing.T) {
	client, err := New(Options{})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if client.Name() != "openai" {
		t.Errorf("default name = %q", client.Name())
	}
	if client.Endpoint() != "https://api.openai.com/v1/chat/completions" {
		t.Errorf("default endpoint = %q", client.Endpoint())
	}

	custom, err := New(Options{Name: "local", BaseURL: "http://127.0.0.1:8080/v1/"})
	if err != nil {
		t.Fatalf("New(custom) error = %v", err)
	}
	if custom.Name() != "local" || custom.Endpoint() != "http://127.0.0.1:8080/v1/chat/completions" {
		t.Errorf("custom name/endpoint = %q/%q", custom.Name(), custom.Endpoint())
	}

	badCases := []Options{
		{Name: "bad/name"},
		{Name: "bad name"},
		{APIKey: " " + testAPIKey},
		{APIKey: testAPIKey + "\n"},
		{Timeout: -1},
		{MaxResponseBytes: -1},
		{BaseURL: "https://user:secret@example.com/v1"},
	}
	for _, options := range badCases {
		_, err := New(options)
		if !model.IsCode(err, model.CodeInvalidInput) {
			t.Errorf("New(%#v) = %v, want invalid input", options, err)
		}
		if strings.Contains(errString(err), testAPIKey) {
			t.Error("validation error contains the API key")
		}
	}
}

func TestClientStringDoesNotLeakAPIKey(t *testing.T) {
	client, err := New(Options{Name: "local", BaseURL: "https://example.com/v1", APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	for _, format := range []string{"%v", "%+v", "%#v"} {
		rendered := fmt.Sprintf(format, client)
		if strings.Contains(rendered, testAPIKey) {
			t.Errorf("%s leaks the API key: %s", format, rendered)
		}
		if !strings.Contains(rendered, "local") {
			t.Errorf("%s = %q, want provider name", format, rendered)
		}
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
