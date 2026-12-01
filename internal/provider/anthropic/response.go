package anthropic

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"shelton/internal/model"
	"shelton/internal/provider"
)

type responseContentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Signature string          `json:"signature"`
	Data      string          `json:"data"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
}

type messagesResponse struct {
	ID           string                 `json:"id"`
	Type         string                 `json:"type"`
	Role         string                 `json:"role"`
	Model        string                 `json:"model"`
	Content      []responseContentBlock `json:"content"`
	StopReason   string                 `json:"stop_reason"`
	StopSequence *string                `json:"stop_sequence"`
	Usage        *wireUsage             `json:"usage"`
	Error        *wireError             `json:"error"`
}

type usageDetails struct {
	Ephemeral5mInputTokens int `json:"ephemeral_5m_input_tokens"`
	Ephemeral1hInputTokens int `json:"ephemeral_1h_input_tokens"`
}

// wireUsage is the Messages API usage object. input_tokens counts only tokens
// that were neither read from nor written to a cache; the normalized Usage
// keeps cache tokens inside InputTokens because Pricing subtracts them.
type wireUsage struct {
	InputTokens              int           `json:"input_tokens"`
	OutputTokens             int           `json:"output_tokens"`
	CacheCreationInputTokens int           `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int           `json:"cache_read_input_tokens"`
	CacheCreation            *usageDetails `json:"cache_creation"`
	CacheRead                *usageDetails `json:"cache_read"`
}

type wireError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// completeBlock is one fully assembled assistant content block. The streaming
// and non-streaming paths both produce these before building the message.
type completeBlock struct {
	kind      string
	text      string
	thinking  string
	signature string
	data      string
	id        string
	name      string
	input     json.RawMessage
}

// parseResponse converts a successful Messages body into the normalized
// internal message. An error envelope returned with HTTP 200 is treated as a
// provider error.
func (c *Client) parseResponse(data []byte) (provider.Response, error) {
	var decoded messagesResponse
	if err := json.Unmarshal(data, &decoded); err != nil {
		return provider.Response{}, c.contractErrorf("malformed response JSON")
	}
	if decoded.Type == "error" || decoded.Error != nil {
		return provider.Response{}, c.wireProviderError(decoded.Error)
	}
	if decoded.Role != "" && decoded.Role != "assistant" {
		return provider.Response{}, c.contractErrorf("response role is %q, want assistant", decoded.Role)
	}
	usage, err := convertUsage(decoded.Usage)
	if err != nil {
		return provider.Response{}, c.contractErrorf("invalid usage: %v", err)
	}

	blocks := make([]completeBlock, 0, len(decoded.Content))
	for i, block := range decoded.Content {
		converted, err := convertResponseBlock(block)
		if err != nil {
			return provider.Response{}, c.contractErrorf("content block %d: %v", i, err)
		}
		blocks = append(blocks, converted)
	}
	message, err := assembleMessage(blocks, usage, decoded.StopReason)
	if err != nil {
		return provider.Response{}, c.contractErrorf("invalid assistant message: %v", err)
	}
	return provider.Response{Message: message, Usage: usage}, nil
}

func convertResponseBlock(block responseContentBlock) (completeBlock, error) {
	converted := completeBlock{
		kind:      block.Type,
		text:      block.Text,
		thinking:  block.Thinking,
		signature: block.Signature,
		data:      block.Data,
		id:        block.ID,
		name:      block.Name,
		input:     block.Input,
	}
	switch block.Type {
	case "text", "thinking", "redacted_thinking", "tool_use":
		return converted, nil
	default:
		return completeBlock{}, fmt.Errorf("unsupported content block type %q", block.Type)
	}
}

// assembleMessage converts complete content blocks into a validated assistant
// message. Thinking blocks are persisted in Message.Extras in their original
// order so signatures and redacted payloads can be replayed unchanged.
func assembleMessage(blocks []completeBlock, usage model.Usage, stopReason string) (model.Message, error) {
	message := model.Message{
		Role:         model.RoleAssistant,
		FinishReason: stopReason,
		TokenCount:   usage.OutputTokens,
	}
	var (
		persisted []persistedThinkingBlock
		reasoning strings.Builder
		signature string
	)
	for i, block := range blocks {
		switch block.kind {
		case "text":
			if block.text != "" {
				message.Content = append(message.Content, model.TextPart(block.text))
			}
		case "thinking":
			// A thinking block without its signature cannot be replayed. Keep
			// its text for display but do not persist an invalid block.
			reasoning.WriteString(block.thinking)
			if block.signature == "" {
				continue
			}
			persisted = append(persisted, persistedThinkingBlock{
				Type:      "thinking",
				Thinking:  block.thinking,
				Signature: block.signature,
			})
			if signature == "" {
				signature = block.signature
			}
		case "redacted_thinking":
			if block.data == "" {
				continue
			}
			persisted = append(persisted, persistedThinkingBlock{
				Type: "redacted_thinking",
				Data: block.data,
			})
		case "tool_use":
			input, err := decodeToolInput(block.input, block.id)
			if err != nil {
				return model.Message{}, fmt.Errorf("tool block %d: %v", i, err)
			}
			call := model.ToolCall{ID: block.id, Name: block.name, Arguments: input}
			if err := call.Validate(); err != nil {
				return model.Message{}, fmt.Errorf("tool block %d: %v", i, err)
			}
			message.ToolCalls = append(message.ToolCalls, call)
		default:
			return model.Message{}, fmt.Errorf("unsupported content block type %q", block.kind)
		}
	}

	if reasoning.Len() > 0 || len(persisted) > 0 {
		message.Reasoning = &model.Reasoning{Text: reasoning.String(), Signature: signature}
	}
	if len(persisted) > 0 {
		raw, err := json.Marshal(persisted)
		if err != nil {
			return model.Message{}, fmt.Errorf("encode thinking blocks: %v", err)
		}
		message.Extras = map[string]json.RawMessage{thinkingExtrasKey: raw}
	}
	if err := message.Validate(); err != nil {
		return model.Message{}, err
	}
	return message, nil
}

func decodeToolInput(raw json.RawMessage, callID string) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage(`{}`), nil
	}
	canonical, err := model.CanonicalJSON(trimmed)
	if err != nil {
		return nil, fmt.Errorf("tool %s has malformed JSON input", callID)
	}
	if len(canonical) == 0 || canonical[0] != '{' {
		return nil, fmt.Errorf("tool %s input must be a JSON object", callID)
	}
	return json.RawMessage(canonical), nil
}

// convertUsage normalizes Anthropic's cache accounting. Anthropic reports
// non-cached input tokens separately from cache creation and cache read
// tokens; the internal Usage keeps the total in InputTokens and the two cache
// counters as subsets, matching Pricing.Estimate.
func convertUsage(usage *wireUsage) (model.Usage, error) {
	if usage == nil {
		return model.Usage{}, nil
	}
	cacheWrite := usage.CacheCreationInputTokens
	cacheRead := usage.CacheReadInputTokens
	if cacheWrite == 0 && usage.CacheCreation != nil {
		cacheWrite = usage.CacheCreation.Ephemeral5mInputTokens + usage.CacheCreation.Ephemeral1hInputTokens
	}
	if cacheRead == 0 && usage.CacheRead != nil {
		cacheRead = usage.CacheRead.Ephemeral5mInputTokens + usage.CacheRead.Ephemeral1hInputTokens
	}
	converted := model.Usage{
		InputTokens:      usage.InputTokens + cacheWrite + cacheRead,
		OutputTokens:     usage.OutputTokens,
		CacheReadTokens:  cacheRead,
		CacheWriteTokens: cacheWrite,
	}
	if err := converted.Validate(); err != nil {
		return model.Usage{}, err
	}
	return converted, nil
}
