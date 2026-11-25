package model

import "fmt"

// SequenceError identifies the first invalid position in a message sequence.
type SequenceError struct {
	Index  int
	Reason string
}

func (e *SequenceError) Error() string {
	return fmt.Sprintf("invalid message sequence at index %d: %s", e.Index, e.Reason)
}

// ErrorCode classifies a sequence error.
func (e *SequenceError) ErrorCode() ErrorCode { return CodeInvalidSequence }

type pendingToolCalls struct {
	calls []ToolCall
	next  int
}

// ValidateSequence enforces role alternation and tool-call/result pairing for
// a complete history. A history may end with a user message (awaiting the
// model) or with a complete tool-result block (awaiting the model's next
// assistant response), but it may not end with unmatched tool calls.
func ValidateSequence(messages []Message) error {
	var (
		pending       *pendingToolCalls
		previous      Role
		seenNonSystem bool
	)

	for i, message := range messages {
		if err := message.Validate(); err != nil {
			return &SequenceError{Index: i, Reason: fmt.Sprintf("invalid message: %v", err)}
		}

		if pending != nil {
			if message.Role != RoleTool {
				return &SequenceError{
					Index:  i,
					Reason: fmt.Sprintf("expected tool result for call %q", pending.calls[pending.next].ID),
				}
			}
			call := pending.calls[pending.next]
			if message.ToolCallID != call.ID {
				return &SequenceError{
					Index:  i,
					Reason: fmt.Sprintf("expected tool result for call %q, got %q", call.ID, message.ToolCallID),
				}
			}
			if message.ToolName != call.Name {
				return &SequenceError{
					Index:  i,
					Reason: fmt.Sprintf("tool result name %q does not match call name %q", message.ToolName, call.Name),
				}
			}
			pending.next++
			if pending.next == len(pending.calls) {
				pending = nil
				if i+1 < len(messages) && messages[i+1].Role != RoleAssistant {
					return &SequenceError{
						Index:  i + 1,
						Reason: "tool results must be followed by an assistant message",
					}
				}
			}
			previous = message.Role
			continue
		}

		if message.Role == RoleSystem {
			if seenNonSystem {
				return &SequenceError{Index: i, Reason: "system message appears after the conversation started"}
			}
			previous = message.Role
			continue
		}

		if !seenNonSystem {
			seenNonSystem = true
			if message.Role == RoleTool {
				return &SequenceError{Index: i, Reason: "orphan tool result at start of conversation"}
			}
		}

		switch message.Role {
		case RoleUser:
			if previous == RoleUser {
				return &SequenceError{Index: i, Reason: "consecutive user messages"}
			}
			if previous == RoleTool {
				return &SequenceError{Index: i, Reason: "tool results must be followed by an assistant message"}
			}
		case RoleAssistant:
			if previous == RoleAssistant {
				return &SequenceError{Index: i, Reason: "consecutive assistant messages"}
			}
			if len(message.ToolCalls) > 0 {
				pending = &pendingToolCalls{calls: message.ToolCalls}
				if i == len(messages)-1 {
					return &SequenceError{Index: i, Reason: "assistant tool calls have no tool results"}
				}
			}
		case RoleTool:
			return &SequenceError{Index: i, Reason: "orphan tool result"}
		}
		previous = message.Role
	}

	if pending != nil {
		return &SequenceError{Index: len(messages) - 1, Reason: "assistant tool calls have missing tool results"}
	}
	return nil
}
