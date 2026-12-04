package openaichat

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"shelton/internal/model"
	"shelton/internal/provider"
)

type chatResponse struct {
	ID      string        `json:"id"`
	Model   string        `json:"model"`
	Choices []chatChoice  `json:"choices"`
	Usage   *chatUsage    `json:"usage"`
	Error   *chatAPIError `json:"error"`
}

type chatChoice struct {
	Index        int                  `json:"index"`
	Message      *chatResponseMessage `json:"message"`
	FinishReason string               `json:"finish_reason"`
}

type chatResponseMessage struct {
	Role             string                 `json:"role"`
	Content          json.RawMessage        `json:"content"`
	ReasoningContent string                 `json:"reasoning_content"`
	Reasoning        string                 `json:"reasoning"`
	ToolCalls        []chatResponseToolCall `json:"tool_calls"`
}

type chatResponseToolCall struct {
	ID       string                   `json:"id"`
	Type     string                   `json:"type"`
	Function chatResponseFunctionCall `json:"function"`
}

type chatResponseFunctionCall struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type chatAPIError struct {
	Message string `json:"message"`
	Type    string `json:"type"`
}

type chatUsage struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	TotalTokens         int `json:"total_tokens"`
	PromptTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
	// DeepSeek exposes cache accounting at the top level.
	PromptCacheHitTokens  int `json:"prompt_cache_hit_tokens"`
	PromptCacheMissTokens int `json:"prompt_cache_miss_tokens"`
}

type responseContentPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// parseResponse converts a successful Chat Completions body into the
// normalized internal message. Provider error envelopes returned with HTTP 200
// are treated as provider errors.
func (c *Client) parseResponse(data []byte) (provider.Response, error) {
	var decoded chatResponse
	if err := json.Unmarshal(data, &decoded); err != nil {
		return provider.Response{}, c.contractErrorf("malformed response JSON: %v", err)
	}
	if decoded.Error != nil {
		detail := strings.TrimSpace(decoded.Error.Message)
		if decoded.Error.Type != "" {
			detail = strings.TrimSpace(decoded.Error.Type + ": " + detail)
		}
		if detail == "" {
			detail = "provider returned an error object"
		}
		return provider.Response{}, c.contractErrorf("provider error: %s", detail)
	}
	if len(decoded.Choices) == 0 {
		return provider.Response{}, c.contractErrorf("response has no choices")
	}
	choice := decoded.Choices[0]
	if choice.Message == nil {
		return provider.Response{}, c.contractErrorf("response choice has no message")
	}
	if choice.Message.Role != "" && choice.Message.Role != "assistant" {
		return provider.Response{}, c.contractErrorf("response role is %q, want assistant", choice.Message.Role)
	}

	content, err := decodeResponseContent(choice.Message.Content)
	if err != nil {
		return provider.Response{}, c.contractErrorf("invalid assistant content: %v", err)
	}
	toolCalls, err := decodeToolCalls(choice.Message.ToolCalls)
	if err != nil {
		return provider.Response{}, c.contractErrorf("%v%s", err, finishReasonDetail(choice.FinishReason))
	}
	usage, err := convertUsage(decoded.Usage)
	if err != nil {
		return provider.Response{}, c.contractErrorf("invalid usage: %v", err)
	}

	message := model.Message{
		Role:         model.RoleAssistant,
		Content:      content,
		ToolCalls:    toolCalls,
		FinishReason: choice.FinishReason,
		TokenCount:   usage.OutputTokens,
	}
	if reasoning := reasoningText(choice.Message); reasoning != "" {
		message.Reasoning = &model.Reasoning{Text: reasoning}
	}
	if err := message.Validate(); err != nil {
		return provider.Response{}, c.contractErrorf("invalid assistant message: %v", err)
	}
	return provider.Response{Message: message, Usage: usage}, nil
}

func reasoningText(message *chatResponseMessage) string {
	if message.ReasoningContent != "" {
		return message.ReasoningContent
	}
	return message.Reasoning
}

func decodeResponseContent(raw json.RawMessage) ([]model.ContentPart, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	switch trimmed[0] {
	case '"':
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return nil, fmt.Errorf("content string is invalid")
		}
		if text == "" {
			return nil, nil
		}
		return []model.ContentPart{model.TextPart(text)}, nil
	case '[':
		var parts []responseContentPart
		if err := json.Unmarshal(trimmed, &parts); err != nil {
			return nil, fmt.Errorf("content array is invalid")
		}
		converted := make([]model.ContentPart, 0, len(parts))
		for i, part := range parts {
			switch part.Type {
			case "", "text":
				if part.Text == "" {
					continue
				}
				converted = append(converted, model.TextPart(part.Text))
			default:
				return nil, fmt.Errorf("unsupported content part %d type %q", i, part.Type)
			}
		}
		return converted, nil
	default:
		return nil, fmt.Errorf("content is neither a string nor an array")
	}
}

// finishReasonDetail adds non-sensitive completion context to contract errors.
// A length finish means the provider hit the output limit, which commonly
// truncates a large tool call mid-JSON. Raw arguments are never included.
func finishReasonDetail(reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return ""
	}
	if reason == "length" || reason == "max_tokens" {
		return fmt.Sprintf(" (finish_reason=%s: output was truncated before it was complete; raise model.max_output_tokens or split the task)", reason)
	}
	return fmt.Sprintf(" (finish_reason=%s)", reason)
}

func decodeToolCalls(calls []chatResponseToolCall) ([]model.ToolCall, error) {
	if len(calls) == 0 {
		return nil, nil
	}
	converted := make([]model.ToolCall, 0, len(calls))
	for i, call := range calls {
		if strings.TrimSpace(call.ID) == "" {
			return nil, fmt.Errorf("tool call %d has no id", i)
		}
		if call.Type != "" && call.Type != "function" {
			return nil, fmt.Errorf("tool call %d has unsupported type %q", i, call.Type)
		}
		name := strings.TrimSpace(call.Function.Name)
		if name == "" {
			return nil, fmt.Errorf("tool call %d has no function name", i)
		}
		arguments, err := decodeToolArguments(call.Function.Arguments)
		if err != nil {
			// Never echo raw arguments: they may contain user data.
			return nil, fmt.Errorf("tool call %d has malformed JSON arguments", i)
		}
		converted = append(converted, model.ToolCall{ID: call.ID, Name: name, Arguments: arguments})
	}
	return converted, nil
}

func decodeToolArguments(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage(`{}`), nil
	}
	arguments := trimmed
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return nil, err
		}
		text = strings.TrimSpace(text)
		if text == "" {
			return json.RawMessage(`{}`), nil
		}
		arguments = []byte(text)
	}
	canonical, err := model.CanonicalJSON(arguments)
	if err != nil {
		return nil, err
	}
	if len(canonical) == 0 || canonical[0] != '{' {
		return nil, fmt.Errorf("arguments must be a JSON object")
	}
	return json.RawMessage(canonical), nil
}

func convertUsage(usage *chatUsage) (model.Usage, error) {
	if usage == nil {
		return model.Usage{}, nil
	}
	converted := model.Usage{
		InputTokens:  usage.PromptTokens,
		OutputTokens: usage.CompletionTokens,
	}
	if usage.PromptTokensDetails != nil {
		converted.CacheReadTokens = usage.PromptTokensDetails.CachedTokens
	}
	if converted.CacheReadTokens == 0 {
		converted.CacheReadTokens = usage.PromptCacheHitTokens
	}
	if usage.CompletionTokensDetails != nil {
		converted.ReasoningTokens = usage.CompletionTokensDetails.ReasoningTokens
	}
	if err := converted.Validate(); err != nil {
		return model.Usage{}, err
	}
	return converted, nil
}
