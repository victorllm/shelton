package model

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func mustCall(t *testing.T, id, name string, args any) ToolCall {
	t.Helper()
	call, err := NewToolCall(id, name, args)
	if err != nil {
		t.Fatalf("NewToolCall: %v", err)
	}
	return call
}

func TestMessageConstructors(t *testing.T) {
	system := SystemMessage("rules")
	if system.Role != RoleSystem || system.Text() != "rules" {
		t.Fatalf("system = %+v", system)
	}
	user := UserMessage("hi")
	if user.Role != RoleUser || user.Text() != "hi" {
		t.Fatalf("user = %+v", user)
	}
	assistant := AssistantMessage("hello")
	if assistant.Role != RoleAssistant || assistant.Text() != "hello" {
		t.Fatalf("assistant = %+v", assistant)
	}

	result := ToolResult{CallID: "call-1", Name: "terminal", Content: "ok", IsError: true, Artifacts: []string{"a.txt"}}
	tool := ToolMessage(result)
	if tool.Role != RoleTool || tool.ToolCallID != "call-1" || tool.ToolName != "terminal" || tool.Text() != "ok" {
		t.Fatalf("tool = %+v", tool)
	}
	if !json.Valid(tool.Extras["artifacts"]) || string(tool.Extras["is_error"]) != "true" {
		t.Fatalf("tool extras = %#v", tool.Extras)
	}
	if err := tool.Validate(); err != nil {
		t.Fatalf("tool message invalid: %v", err)
	}
}

func TestNewToolCall(t *testing.T) {
	call := mustCall(t, "call-1", "terminal", map[string]any{"command": "echo hi"})
	if !json.Valid(call.Arguments) {
		t.Fatalf("arguments = %s", call.Arguments)
	}
	if err := call.Validate(); err != nil {
		t.Fatalf("call invalid: %v", err)
	}

	empty := mustCall(t, "call-2", "todo", nil)
	if string(empty.Arguments) != "{}" {
		t.Fatalf("nil args = %s, want {}", empty.Arguments)
	}

	if _, err := NewToolCall("call-3", "bad", func() {}); err == nil {
		t.Fatal("NewToolCall accepted unmarshalable args")
	}
}

func TestContentPartValidate(t *testing.T) {
	cases := []struct {
		name    string
		part    ContentPart
		wantErr bool
	}{
		{"text", TextPart("hello"), false},
		{"empty text", ContentPart{Type: ContentText}, true},
		{"image url", ImagePart("https://example.com/a.png", "image/png"), false},
		{"image empty", ContentPart{Type: ContentImage}, true},
		{"image data", ContentPart{Type: ContentImage, Data: "base64"}, false},
		{"file path", FilePart("/tmp/a.txt", "a.txt", "text/plain"), false},
		{"file empty", ContentPart{Type: ContentFile}, true},
		{"unknown", ContentPart{Type: "audio"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.part.Validate()
			if tc.wantErr {
				if err == nil || !IsCode(err, CodeInvalidMessage) {
					t.Fatalf("Validate = %v, want invalid message", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Validate: %v", err)
			}
		})
	}
}

func TestMessageValidate(t *testing.T) {
	call := mustCall(t, "call-1", "terminal", map[string]any{"command": "ls"})
	invalidCall, err := NewToolCall("call-2", "bad", nil)
	if err != nil {
		t.Fatal(err)
	}
	invalidCall.Arguments = json.RawMessage(`{not-json`)

	cases := []struct {
		name    string
		message Message
		wantErr bool
	}{
		{"system", SystemMessage("rules"), false},
		{"user", UserMessage("hi"), false},
		{"assistant text", AssistantMessage("hi"), false},
		{"assistant calls", Message{Role: RoleAssistant, ToolCalls: []ToolCall{call}}, false},
		{"tool", ToolMessage(ToolResult{CallID: "call-1", Name: "terminal", Content: "ok"}), false},
		{"invalid role", Message{Role: "developer", Content: []ContentPart{TextPart("x")}}, true},
		{"system with call", Message{Role: RoleSystem, Content: []ContentPart{TextPart("x")}, ToolCalls: []ToolCall{call}}, true},
		{"user with tool id", Message{Role: RoleUser, Content: []ContentPart{TextPart("x")}, ToolCallID: "call-1"}, true},
		{"assistant empty", Message{Role: RoleAssistant}, true},
		{"assistant reasoning only", Message{Role: RoleAssistant, Reasoning: &Reasoning{Text: "thinking"}}, false},
		{"assistant duplicate calls", Message{Role: RoleAssistant, ToolCalls: []ToolCall{call, call}}, true},
		{"assistant invalid args", Message{Role: RoleAssistant, ToolCalls: []ToolCall{invalidCall}}, true},
		{"tool missing id", Message{Role: RoleTool, ToolName: "terminal"}, true},
		{"tool missing name", Message{Role: RoleTool, ToolCallID: "call-1"}, true},
		{"tool with calls", Message{Role: RoleTool, ToolCallID: "call-1", ToolName: "terminal", ToolCalls: []ToolCall{call}}, true},
		{"tool with reasoning", Message{Role: RoleTool, ToolCallID: "call-1", ToolName: "terminal", Reasoning: &Reasoning{Text: "x"}}, true},
		{"user with reasoning", Message{Role: RoleUser, Content: []ContentPart{TextPart("x")}, Reasoning: &Reasoning{Text: "x"}}, true},
		{"assistant invalid reasoning", Message{Role: RoleAssistant, Content: []ContentPart{TextPart("x")}, Reasoning: &Reasoning{Details: json.RawMessage(`{bad`)}}, true},
		{"negative tokens", Message{Role: RoleUser, Content: []ContentPart{TextPart("x")}, TokenCount: -1}, true},
		{"invalid extras", Message{Role: RoleUser, Content: []ContentPart{TextPart("x")}, Extras: map[string]json.RawMessage{"x": json.RawMessage(`{bad`)}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.message.Validate()
			if tc.wantErr {
				if err == nil {
					t.Fatal("Validate succeeded, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("Validate: %v", err)
			}
		})
	}
}

func TestMessageHelpers(t *testing.T) {
	msg := Message{
		Role:      RoleAssistant,
		Content:   []ContentPart{TextPart("a"), TextPart("b")},
		ToolCalls: []ToolCall{mustCall(t, "call-1", "terminal", nil)},
	}
	if msg.Text() != "ab" {
		t.Fatalf("Text = %q", msg.Text())
	}
	if !msg.HasToolCalls() {
		t.Fatal("HasToolCalls = false")
	}
	if msg.IsEmpty() {
		t.Fatal("IsEmpty = true")
	}
	call, ok := msg.ToolCallByID("call-1")
	if !ok || call.Name != "terminal" {
		t.Fatalf("ToolCallByID = %+v, %v", call, ok)
	}
	if _, ok := msg.ToolCallByID("missing"); ok {
		t.Fatal("ToolCallByID found missing")
	}
}

func TestToolResultValidate(t *testing.T) {
	if err := (ToolResult{CallID: "call-1", Name: "terminal"}).Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if err := (ToolResult{Name: "terminal"}).Validate(); err == nil {
		t.Fatal("missing call id validated")
	}
	if err := (ToolResult{CallID: "call-1"}).Validate(); err == nil {
		t.Fatal("missing name validated")
	}
}

func TestUsage(t *testing.T) {
	var usage Usage
	usage.Add(Usage{InputTokens: 10, OutputTokens: 5, CacheReadTokens: 3, CostUSD: 0.01})
	usage.Add(Usage{InputTokens: 1, OutputTokens: 2, ReasoningTokens: 4, CostUSD: 0.02})
	if usage.Total() != 18 {
		t.Fatalf("Total = %d, want 18", usage.Total())
	}
	if usage.InputTokens != 11 || usage.OutputTokens != 7 || usage.ReasoningTokens != 4 {
		t.Fatalf("usage = %+v", usage)
	}
	if err := usage.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	usage.CostUSD = -1
	if err := usage.Validate(); err == nil {
		t.Fatal("negative usage validated")
	}
}

func TestSessionAndConversationValidate(t *testing.T) {
	conv := Conversation{ID: "conv-1", Kind: ConversationGateway}
	if err := conv.Validate(); err != nil {
		t.Fatalf("conversation validate: %v", err)
	}
	if err := (Conversation{}).Validate(); err == nil {
		t.Fatal("empty conversation validated")
	}
	if err := (Conversation{ID: "c", Kind: "bad"}).Validate(); err == nil {
		t.Fatal("invalid conversation kind validated")
	}

	session := Session{
		ID:             "sess-1",
		ConversationID: "conv-1",
		Source:         SourceCLI,
		Status:         SessionActive,
		Usage:          Usage{InputTokens: 1},
	}
	if err := session.Validate(); err != nil {
		t.Fatalf("session validate: %v", err)
	}
	bad := session
	bad.Source = "unknown"
	if err := bad.Validate(); err == nil {
		t.Fatal("invalid source validated")
	}
	bad = session
	bad.Status = "paused"
	if err := bad.Validate(); err == nil {
		t.Fatal("invalid status validated")
	}
	bad = session
	bad.ModelConfig = json.RawMessage(`{bad`)
	if err := bad.Validate(); err == nil {
		t.Fatal("invalid model config validated")
	}
	bad = session
	bad.MessageCount = -1
	if err := bad.Validate(); err == nil {
		t.Fatal("negative message count validated")
	}
}

func TestEventValidate(t *testing.T) {
	event := Event{Type: EventTurnStarted, Data: json.RawMessage(`{"x":1}`)}
	if err := event.Validate(); err != nil {
		t.Fatalf("event validate: %v", err)
	}
	if err := (Event{}).Validate(); err == nil {
		t.Fatal("empty event validated")
	}
	if err := (Event{Type: EventTurnStarted, Data: json.RawMessage(`{bad`)}).Validate(); err == nil {
		t.Fatal("invalid event data validated")
	}
}

func TestRoleAndEnumValidity(t *testing.T) {
	for _, role := range []Role{RoleSystem, RoleUser, RoleAssistant, RoleTool} {
		if !role.Valid() {
			t.Errorf("%s invalid", role)
		}
	}
	if Role("developer").Valid() {
		t.Fatal("developer role valid")
	}
	for _, source := range []Source{SourceCLI, SourceGateway, SourceTelegram, SourceWebhook, SourceCron, SourceSubagent, SourceAPI} {
		if !source.Valid() {
			t.Errorf("%s invalid", source)
		}
	}
	for _, status := range []SessionStatus{SessionActive, SessionEnded, SessionInterrupted} {
		if !status.Valid() {
			t.Errorf("%s invalid", status)
		}
	}
	for _, kind := range []ConversationKind{ConversationCLI, ConversationGateway, ConversationCron, ConversationSubagent, ConversationAPI} {
		if !kind.Valid() {
			t.Errorf("%s invalid", kind)
		}
	}
}

func TestErrorCodesAndWrap(t *testing.T) {
	base := errors.New("boom")
	err := WrapErrorf(CodeProvider, "provider.stream", base, "model failed")
	if !IsCode(err, CodeProvider) {
		t.Fatalf("IsCode = false for %v", err)
	}
	if CodeOf(err) != CodeProvider {
		t.Fatalf("CodeOf = %q", CodeOf(err))
	}
	if !errors.Is(err, base) {
		t.Fatal("wrapped error does not unwrap to base")
	}
	if !strings.Contains(err.Error(), "provider.stream") {
		t.Fatalf("error = %q", err)
	}
	if CodeOf(nil) != "" {
		t.Fatalf("CodeOf(nil) = %q", CodeOf(nil))
	}
	if CodeOf(base) != CodeUnknown {
		t.Fatalf("CodeOf(untyped) = %q", CodeOf(base))
	}
}
