package model

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Message is the normalized internal message format used by the agent loop,
// provider adapters, compaction, and persistence.
type Message struct {
	ID           string                     `json:"id,omitempty"`
	Role         Role                       `json:"role"`
	Content      []ContentPart              `json:"content,omitempty"`
	ToolCalls    []ToolCall                 `json:"tool_calls,omitempty"`
	ToolCallID   string                     `json:"tool_call_id,omitempty"`
	ToolName     string                     `json:"tool_name,omitempty"`
	Reasoning    *Reasoning                 `json:"reasoning,omitempty"`
	Extras       map[string]json.RawMessage `json:"extras,omitempty"`
	TokenCount   int                        `json:"token_count,omitempty"`
	FinishReason string                     `json:"finish_reason,omitempty"`
	CreatedAt    time.Time                  `json:"created_at,omitempty"`
}

// SystemMessage creates a system message.
func SystemMessage(text string) Message {
	return textMessage(RoleSystem, text)
}

// UserMessage creates a user message.
func UserMessage(text string) Message {
	return textMessage(RoleUser, text)
}

// UserContentMessage creates a user message from explicit content parts. It is
// used for multimodal input while UserMessage stays byte-for-byte compatible
// for text-only callers.
func UserContentMessage(parts []ContentPart) Message {
	return Message{Role: RoleUser, Content: append([]ContentPart(nil), parts...)}
}

// AssistantMessage creates an assistant message.
func AssistantMessage(text string) Message {
	return textMessage(RoleAssistant, text)
}

func textMessage(role Role, text string) Message {
	msg := Message{Role: role}
	if text != "" {
		msg.Content = []ContentPart{TextPart(text)}
	}
	return msg
}

// ToolMessage creates a tool-role message from a tool result.
func ToolMessage(result ToolResult) Message {
	return result.Message()
}

// Text concatenates text content parts.
func (m Message) Text() string {
	var builder strings.Builder
	for _, part := range m.Content {
		if part.Type == ContentText {
			builder.WriteString(part.Text)
		}
	}
	return builder.String()
}

// HasToolCalls reports whether this assistant message requests tools.
func (m Message) HasToolCalls() bool { return len(m.ToolCalls) > 0 }

// IsEmpty reports whether the message carries no content, calls or reason.
func (m Message) IsEmpty() bool {
	return len(m.Content) == 0 && len(m.ToolCalls) == 0 && m.Reasoning == nil
}

// Validate checks a single message. Sequence-level rules are enforced by
// ValidateSequence.
func (m Message) Validate() error {
	if !m.Role.Valid() {
		return NewError(CodeInvalidMessage, "message.validate", fmt.Sprintf("invalid role %q", m.Role))
	}
	if m.TokenCount < 0 {
		return NewError(CodeInvalidMessage, "message.validate", "token_count must be non-negative")
	}
	for i, part := range m.Content {
		if err := part.Validate(); err != nil {
			return WrapErrorf(CodeInvalidMessage, "message.validate", err, "content part %d", i)
		}
	}
	for key, raw := range m.Extras {
		if key == "" || len(raw) == 0 || !json.Valid(raw) {
			return NewError(CodeInvalidMessage, "message.validate", fmt.Sprintf("extras[%q] is not valid JSON", key))
		}
	}
	if m.Reasoning != nil {
		if m.Role != RoleAssistant {
			return NewError(CodeInvalidMessage, "message.validate", "reasoning is only allowed on assistant messages")
		}
		if err := m.Reasoning.Validate(); err != nil {
			return err
		}
	}
	for _, call := range m.ToolCalls {
		if err := call.Validate(); err != nil {
			return err
		}
	}

	switch m.Role {
	case RoleSystem, RoleUser:
		if len(m.ToolCalls) > 0 || m.ToolCallID != "" || m.ToolName != "" {
			return NewError(CodeInvalidMessage, "message.validate", fmt.Sprintf("%s messages cannot contain tool call fields", m.Role))
		}
		if len(m.Content) == 0 {
			return NewError(CodeInvalidMessage, "message.validate", fmt.Sprintf("%s message has no content", m.Role))
		}
	case RoleAssistant:
		if m.ToolCallID != "" || m.ToolName != "" {
			return NewError(CodeInvalidMessage, "message.validate", "assistant message cannot have tool_call_id/tool_name")
		}
		if len(m.Content) == 0 && len(m.ToolCalls) == 0 &&
			(m.Reasoning == nil || strings.TrimSpace(m.Reasoning.Text) == "") {
			return NewError(CodeInvalidMessage, "message.validate", "assistant message has no content, reasoning or tool calls")
		}
		seen := make(map[string]bool, len(m.ToolCalls))
		for _, call := range m.ToolCalls {
			if seen[call.ID] {
				return NewError(CodeInvalidMessage, "message.validate", fmt.Sprintf("duplicate tool call id %q", call.ID))
			}
			seen[call.ID] = true
		}
	case RoleTool:
		if len(m.ToolCalls) > 0 {
			return NewError(CodeInvalidMessage, "message.validate", "tool message cannot contain tool calls")
		}
		if strings.TrimSpace(m.ToolCallID) == "" {
			return NewError(CodeInvalidMessage, "message.validate", "tool message has no tool_call_id")
		}
		if strings.TrimSpace(m.ToolName) == "" {
			return NewError(CodeInvalidMessage, "message.validate", "tool message has no tool_name")
		}
	}
	return nil
}

// ToolCallByID returns the call with the given id.
func (m Message) ToolCallByID(id string) (ToolCall, bool) {
	for _, call := range m.ToolCalls {
		if call.ID == id {
			return call, true
		}
	}
	return ToolCall{}, false
}
