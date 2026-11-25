package model

import (
	"encoding/json"
	"fmt"
	"strings"
)

// RepairIssue describes a lossy repair applied to an input message.
type RepairIssue struct {
	// Index is the source index, or -1 for a synthesized message.
	Index  int    `json:"index"`
	Reason string `json:"reason"`
}

type indexedMessage struct {
	message Message
	index   int
}

// Repair normalizes a message history into a sequence that should pass
// ValidateSequence. It drops invalid messages and orphan tool results, merges
// consecutive same-role messages, reorders tool results to match tool calls,
// and inserts synthetic error results for missing calls. All changes are
// reported in issues. The input slice and messages are not mutated.
func Repair(messages []Message) ([]Message, []RepairIssue) {
	issues := make([]RepairIssue, 0, 8)

	cleaned := make([]indexedMessage, 0, len(messages))
	for i, message := range messages {
		sanitized, ok, reasons := sanitizeMessage(message)
		for _, reason := range reasons {
			issues = append(issues, RepairIssue{Index: i, Reason: reason})
		}
		if !ok {
			continue
		}
		cleaned = append(cleaned, indexedMessage{message: sanitized, index: i})
	}

	filtered := make([]indexedMessage, 0, len(cleaned))
	seenNonSystem := false
	for _, item := range cleaned {
		if item.message.Role == RoleSystem && seenNonSystem {
			issues = append(issues, RepairIssue{Index: item.index, Reason: "dropped system message after conversation start"})
			continue
		}
		if item.message.Role != RoleSystem {
			seenNonSystem = true
		}
		filtered = append(filtered, item)
	}

	merged := mergeAdjacent(filtered, &issues)
	normalized := normalizeToolBlocks(merged, &issues)
	merged = mergeAdjacent(normalized, &issues)

	result := make([]Message, len(merged))
	for i, item := range merged {
		result[i] = item.message
	}
	if err := ValidateSequence(result); err != nil {
		issues = append(issues, RepairIssue{Index: -1, Reason: fmt.Sprintf("repair did not converge: %v", err)})
	}
	return result, issues
}

func sanitizeMessage(message Message) (Message, bool, []string) {
	var issues []string
	if !message.Role.Valid() {
		return Message{}, false, []string{fmt.Sprintf("dropped message with invalid role %q", message.Role)}
	}

	message.Content = sanitizeContent(message.Content, &issues)
	message.ToolCalls = sanitizeToolCalls(message.ToolCalls, &issues)
	message.Extras = sanitizeExtras(message.Extras, &issues)
	if message.TokenCount < 0 {
		issues = append(issues, "reset negative token_count to 0")
		message.TokenCount = 0
	}
	if message.Reasoning != nil {
		if message.Role != RoleAssistant {
			issues = append(issues, "removed reasoning from non-assistant message")
			message.Reasoning = nil
		} else if err := message.Reasoning.Validate(); err != nil {
			issues = append(issues, "removed invalid reasoning")
			message.Reasoning = nil
		} else {
			reasoning := *message.Reasoning
			reasoning.Details = append(json.RawMessage(nil), message.Reasoning.Details...)
			message.Reasoning = &reasoning
		}
	}

	switch message.Role {
	case RoleSystem, RoleUser:
		if len(message.ToolCalls) > 0 {
			issues = append(issues, "removed tool calls from non-assistant message")
			message.ToolCalls = nil
		}
		if message.ToolCallID != "" || message.ToolName != "" {
			issues = append(issues, "removed tool result fields from non-tool message")
			message.ToolCallID = ""
			message.ToolName = ""
		}
		if len(message.Content) == 0 {
			return Message{}, false, append(issues, fmt.Sprintf("dropped %s message with no content", message.Role))
		}
	case RoleAssistant:
		if message.ToolCallID != "" || message.ToolName != "" {
			issues = append(issues, "removed tool result fields from assistant message")
			message.ToolCallID = ""
			message.ToolName = ""
		}
		if len(message.Content) == 0 && len(message.ToolCalls) == 0 {
			return Message{}, false, append(issues, "dropped empty assistant message")
		}
	case RoleTool:
		if len(message.ToolCalls) > 0 {
			issues = append(issues, "removed tool calls from tool message")
			message.ToolCalls = nil
		}
		if strings.TrimSpace(message.ToolCallID) == "" {
			return Message{}, false, append(issues, "dropped tool message without tool_call_id")
		}
	}
	return message, true, issues
}

func sanitizeContent(parts []ContentPart, issues *[]string) []ContentPart {
	if len(parts) == 0 {
		return nil
	}
	out := make([]ContentPart, 0, len(parts))
	for i, part := range parts {
		if err := part.Validate(); err != nil {
			*issues = append(*issues, fmt.Sprintf("dropped invalid content part %d: %v", i, err))
			continue
		}
		out = append(out, part)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeToolCalls(calls []ToolCall, issues *[]string) []ToolCall {
	if len(calls) == 0 {
		return nil
	}
	out := make([]ToolCall, 0, len(calls))
	seen := make(map[string]bool, len(calls))
	for i, call := range calls {
		if err := call.Validate(); err != nil {
			if issues != nil {
				*issues = append(*issues, fmt.Sprintf("dropped invalid tool call %d: %v", i, err))
			}
			continue
		}
		if seen[call.ID] {
			if issues != nil {
				*issues = append(*issues, fmt.Sprintf("dropped duplicate tool call id %q", call.ID))
			}
			continue
		}
		seen[call.ID] = true
		call.Arguments = append(json.RawMessage(nil), call.Arguments...)
		out = append(out, call)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeExtras(extras map[string]json.RawMessage, issues *[]string) map[string]json.RawMessage {
	if len(extras) == 0 {
		return nil
	}
	out := make(map[string]json.RawMessage, len(extras))
	for key, raw := range extras {
		if key == "" || len(raw) == 0 || !json.Valid(raw) {
			if issues != nil {
				*issues = append(*issues, fmt.Sprintf("dropped invalid extras entry %q", key))
			}
			continue
		}
		out[key] = append(json.RawMessage(nil), raw...)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func mergeAdjacent(messages []indexedMessage, issues *[]RepairIssue) []indexedMessage {
	out := make([]indexedMessage, 0, len(messages))
	for _, item := range messages {
		if len(out) > 0 {
			last := &out[len(out)-1]
			if last.message.Role == item.message.Role &&
				(item.message.Role == RoleUser || item.message.Role == RoleAssistant) {
				last.message = mergeMessages(last.message, item.message)
				*issues = append(*issues, RepairIssue{
					Index:  item.index,
					Reason: fmt.Sprintf("merged consecutive %s messages", item.message.Role),
				})
				continue
			}
		}
		out = append(out, item)
	}
	return out
}

func mergeMessages(first, second Message) Message {
	merged := first
	merged.Content = joinContent(first.Content, second.Content)
	merged.TokenCount = first.TokenCount + second.TokenCount
	if merged.ID == "" {
		merged.ID = second.ID
	}
	if merged.CreatedAt.IsZero() {
		merged.CreatedAt = second.CreatedAt
	}
	if merged.FinishReason == "" {
		merged.FinishReason = second.FinishReason
	}
	merged.Extras = mergeExtras(first.Extras, second.Extras)

	if first.Role == RoleAssistant {
		merged.ToolCalls = sanitizeToolCalls(append(append([]ToolCall(nil), first.ToolCalls...), second.ToolCalls...), nil)
		merged.Reasoning = mergeReasoning(first.Reasoning, second.Reasoning)
	}
	return merged
}

func joinContent(first, second []ContentPart) []ContentPart {
	if len(first) == 0 {
		return append([]ContentPart(nil), second...)
	}
	if len(second) == 0 {
		return append([]ContentPart(nil), first...)
	}
	out := make([]ContentPart, 0, len(first)+len(second)+1)
	out = append(out, first...)
	out = append(out, TextPart("\n"))
	out = append(out, second...)
	return out
}

func mergeExtras(first, second map[string]json.RawMessage) map[string]json.RawMessage {
	if len(first) == 0 && len(second) == 0 {
		return nil
	}
	out := make(map[string]json.RawMessage, len(first)+len(second))
	for key, raw := range first {
		out[key] = append(json.RawMessage(nil), raw...)
	}
	for key, raw := range second {
		out[key] = append(json.RawMessage(nil), raw...)
	}
	return out
}

func mergeReasoning(first, second *Reasoning) *Reasoning {
	if first == nil {
		if second == nil {
			return nil
		}
		reasoning := *second
		reasoning.Details = append(json.RawMessage(nil), second.Details...)
		return &reasoning
	}
	if second == nil {
		reasoning := *first
		reasoning.Details = append(json.RawMessage(nil), first.Details...)
		return &reasoning
	}
	reasoning := *first
	reasoning.Details = append(json.RawMessage(nil), first.Details...)
	if reasoning.Text == "" {
		reasoning.Text = second.Text
	} else if second.Text != "" {
		reasoning.Text += "\n" + second.Text
	}
	if reasoning.Signature == "" {
		reasoning.Signature = second.Signature
	}
	if len(reasoning.Details) == 0 {
		reasoning.Details = append(json.RawMessage(nil), second.Details...)
	}
	return &reasoning
}

func normalizeToolBlocks(messages []indexedMessage, issues *[]RepairIssue) []indexedMessage {
	out := make([]indexedMessage, 0, len(messages))
	for i := 0; i < len(messages); i++ {
		item := messages[i]
		if item.message.Role == RoleTool {
			*issues = append(*issues, RepairIssue{Index: item.index, Reason: "dropped orphan tool result"})
			continue
		}
		out = append(out, item)
		if item.message.Role != RoleAssistant || len(item.message.ToolCalls) == 0 {
			continue
		}

		results := make(map[string]indexedMessage, len(item.message.ToolCalls))
		j := i + 1
		for j < len(messages) && messages[j].message.Role == RoleTool {
			toolItem := messages[j]
			call, ok := item.message.ToolCallByID(toolItem.message.ToolCallID)
			if !ok {
				*issues = append(*issues, RepairIssue{
					Index:  toolItem.index,
					Reason: fmt.Sprintf("dropped tool result for unknown call %q", toolItem.message.ToolCallID),
				})
				j++
				continue
			}
			if _, duplicate := results[call.ID]; duplicate {
				*issues = append(*issues, RepairIssue{
					Index:  toolItem.index,
					Reason: fmt.Sprintf("dropped duplicate tool result for call %q", call.ID),
				})
				j++
				continue
			}
			if toolItem.message.ToolName != call.Name {
				*issues = append(*issues, RepairIssue{
					Index:  toolItem.index,
					Reason: fmt.Sprintf("corrected tool result name for call %q", call.ID),
				})
				toolItem.message.ToolName = call.Name
			}
			results[call.ID] = toolItem
			j++
		}

		for _, call := range item.message.ToolCalls {
			if result, ok := results[call.ID]; ok {
				out = append(out, result)
				continue
			}
			synthetic := ToolResult{
				CallID:  call.ID,
				Name:    call.Name,
				Content: "tool result missing",
				IsError: true,
			}.Message()
			out = append(out, indexedMessage{message: synthetic, index: -1})
			*issues = append(*issues, RepairIssue{
				Index:  item.index,
				Reason: fmt.Sprintf("inserted missing tool result for call %q", call.ID),
			})
		}
		i = j - 1

		if j < len(messages) && messages[j].message.Role == RoleUser {
			out = append(out, indexedMessage{
				message: AssistantMessage("Tool execution completed."),
				index:   -1,
			})
			*issues = append(*issues, RepairIssue{
				Index:  messages[j].index,
				Reason: "inserted assistant message after tool results before user message",
			})
		}
	}
	return out
}
