package model

import (
	"errors"
	"testing"
)

func toolResultMessage(id, name, content string) Message {
	return ToolMessage(ToolResult{CallID: id, Name: name, Content: content})
}

func TestValidateSequenceValid(t *testing.T) {
	call1 := mustCall(t, "call-1", "terminal", nil)
	call2 := mustCall(t, "call-2", "read_file", nil)

	cases := []struct {
		name     string
		messages []Message
	}{
		{"empty", nil},
		{"system only", []Message{SystemMessage("rules")}},
		{"system then user", []Message{SystemMessage("rules"), UserMessage("hi")}},
		{"user assistant", []Message{UserMessage("hi"), AssistantMessage("hello")}},
		{"awaiting model after user", []Message{SystemMessage("rules"), UserMessage("hi")}},
		{"multiple leading system", []Message{SystemMessage("a"), SystemMessage("b"), UserMessage("hi")}},
		{
			"assistant tool block",
			[]Message{
				UserMessage("run"),
				Message{Role: RoleAssistant, ToolCalls: []ToolCall{call1}},
				toolResultMessage("call-1", "terminal", "ok"),
			},
		},
		{
			"assistant tool block then assistant",
			[]Message{
				UserMessage("run"),
				Message{Role: RoleAssistant, ToolCalls: []ToolCall{call1}},
				toolResultMessage("call-1", "terminal", "ok"),
				AssistantMessage("done"),
			},
		},
		{
			"multiple tool calls in order",
			[]Message{
				UserMessage("run"),
				Message{Role: RoleAssistant, ToolCalls: []ToolCall{call1, call2}},
				toolResultMessage("call-1", "terminal", "ok"),
				toolResultMessage("call-2", "read_file", "ok"),
				AssistantMessage("done"),
			},
		},
		{
			"new user turn after assistant",
			[]Message{
				UserMessage("one"),
				AssistantMessage("two"),
				UserMessage("three"),
				AssistantMessage("four"),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateSequence(tc.messages); err != nil {
				t.Fatalf("ValidateSequence: %v", err)
			}
		})
	}
}

func TestValidateSequenceInvalid(t *testing.T) {
	call1 := mustCall(t, "call-1", "terminal", nil)
	call2 := mustCall(t, "call-2", "read_file", nil)

	cases := []struct {
		name     string
		messages []Message
	}{
		{"system after user", []Message{UserMessage("hi"), SystemMessage("late")}},
		{"consecutive user", []Message{UserMessage("a"), UserMessage("b")}},
		{"consecutive assistant", []Message{AssistantMessage("a"), AssistantMessage("b")}},
		{"orphan tool at start", []Message{toolResultMessage("call-1", "terminal", "ok")}},
		{"tool after user", []Message{UserMessage("hi"), toolResultMessage("call-1", "terminal", "ok")}},
		{"tool after assistant without calls", []Message{AssistantMessage("hi"), toolResultMessage("call-1", "terminal", "ok")}},
		{"assistant calls at end", []Message{UserMessage("hi"), Message{Role: RoleAssistant, ToolCalls: []ToolCall{call1}}}},
		{"missing tool result before user", []Message{
			UserMessage("hi"),
			Message{Role: RoleAssistant, ToolCalls: []ToolCall{call1}},
			UserMessage("again"),
		}},
		{"missing one of two results", []Message{
			UserMessage("hi"),
			Message{Role: RoleAssistant, ToolCalls: []ToolCall{call1, call2}},
			toolResultMessage("call-1", "terminal", "ok"),
			AssistantMessage("done"),
		}},
		{"wrong result order", []Message{
			UserMessage("hi"),
			Message{Role: RoleAssistant, ToolCalls: []ToolCall{call1, call2}},
			toolResultMessage("call-2", "read_file", "ok"),
			toolResultMessage("call-1", "terminal", "ok"),
			AssistantMessage("done"),
		}},
		{"wrong tool name", []Message{
			UserMessage("hi"),
			Message{Role: RoleAssistant, ToolCalls: []ToolCall{call1}},
			toolResultMessage("call-1", "other", "ok"),
			AssistantMessage("done"),
		}},
		{"extra result", []Message{
			UserMessage("hi"),
			Message{Role: RoleAssistant, ToolCalls: []ToolCall{call1}},
			toolResultMessage("call-1", "terminal", "ok"),
			toolResultMessage("call-2", "read_file", "ok"),
			AssistantMessage("done"),
		}},
		{"user after tool block", []Message{
			UserMessage("hi"),
			Message{Role: RoleAssistant, ToolCalls: []ToolCall{call1}},
			toolResultMessage("call-1", "terminal", "ok"),
			UserMessage("new turn"),
		}},
		{"invalid message", []Message{UserMessage("hi"), {Role: RoleUser}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateSequence(tc.messages)
			if err == nil {
				t.Fatal("ValidateSequence succeeded, want error")
			}
			var seqErr *SequenceError
			if !errors.As(err, &seqErr) {
				t.Fatalf("error type = %T, want *SequenceError", err)
			}
			if !IsCode(err, CodeInvalidSequence) {
				t.Fatalf("IsCode = false, code = %q", CodeOf(err))
			}
			if seqErr.Index < 0 || seqErr.Index >= len(tc.messages) {
				t.Fatalf("SequenceError.Index = %d for %d messages", seqErr.Index, len(tc.messages))
			}
		})
	}
}

func TestSequenceErrorIndex(t *testing.T) {
	err := ValidateSequence([]Message{UserMessage("a"), UserMessage("b")})
	var seqErr *SequenceError
	if !errors.As(err, &seqErr) {
		t.Fatalf("error type = %T", err)
	}
	if seqErr.Index != 1 {
		t.Fatalf("index = %d, want 1", seqErr.Index)
	}
}
