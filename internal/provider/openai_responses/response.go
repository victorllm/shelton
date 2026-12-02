package openairesponses

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"shelton/internal/model"
	"shelton/internal/provider"
)

// responsesResponse is the non-streaming response body and the nested
// `response` object carried by terminal SSE events. Both paths share one
// assembly so streamed and non-streamed turns produce identical messages.
type responsesResponse struct {
	ID                string                    `json:"id"`
	Object            string                    `json:"object"`
	Status            string                    `json:"status"`
	Model             string                    `json:"model"`
	Output            []responseOutputItem      `json:"output"`
	Usage             *responseUsage            `json:"usage"`
	Error             *wireError                `json:"error"`
	IncompleteDetails *responseIncompleteDetail `json:"incomplete_details"`
}

type responseIncompleteDetail struct {
	Reason string `json:"reason"`
}

type responseOutputItem struct {
	Type      string                     `json:"type"`
	ID        string                     `json:"id"`
	Role      string                     `json:"role"`
	Status    string                     `json:"status"`
	Content   []responseOutputContent    `json:"content"`
	Summary   []responseReasoningSummary `json:"summary"`
	CallID    string                     `json:"call_id"`
	Name      string                     `json:"name"`
	Arguments json.RawMessage            `json:"arguments"`
}

type responseOutputContent struct {
	Type    string `json:"type"`
	Text    string `json:"text"`
	Refusal string `json:"refusal"`
}

type responseReasoningSummary struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type responseUsage struct {
	InputTokens        int `json:"input_tokens"`
	OutputTokens       int `json:"output_tokens"`
	TotalTokens        int `json:"total_tokens"`
	InputTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"input_tokens_details"`
	OutputTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
}

// parseResponse converts a successful Responses body into the normalized
// response. Provider error envelopes returned with HTTP 200 are treated as
// provider errors, and a failed status is rejected even without an envelope.
func (c *Client) parseResponse(data []byte) (provider.Response, error) {
	var decoded responsesResponse
	if err := json.Unmarshal(data, &decoded); err != nil {
		return provider.Response{}, c.contractErrorf("malformed response JSON: %v", err)
	}
	return c.convertResponse(decoded)
}

func (c *Client) convertResponse(decoded responsesResponse) (provider.Response, error) {
	if decoded.Error != nil {
		return provider.Response{}, c.responseError(decoded.Error)
	}
	if decoded.Status == "failed" {
		return provider.Response{}, c.contractErrorf("provider reported a failed response without error details")
	}

	message, err := c.assembleMessage(decoded)
	if err != nil {
		return provider.Response{}, err
	}
	usage, err := convertUsage(decoded.Usage)
	if err != nil {
		return provider.Response{}, c.contractErrorf("invalid usage: %v", err)
	}
	message.TokenCount = usage.OutputTokens
	if err := message.Validate(); err != nil {
		return provider.Response{}, c.contractErrorf("invalid assistant message: %v", err)
	}
	return provider.Response{Message: message, Usage: usage}, nil
}

func (c *Client) assembleMessage(decoded responsesResponse) (model.Message, error) {
	var (
		texts     []string
		reasoning []string
		calls     []model.ToolCall
		items     persistedItems
	)
	for i, item := range decoded.Output {
		switch item.Type {
		case "message":
			if item.Role != "" && item.Role != "assistant" {
				return model.Message{}, c.contractErrorf("output item %d role is %q, want assistant", i, item.Role)
			}
			if item.ID != "" {
				items.MessageIDs = append(items.MessageIDs, item.ID)
			}
			for _, part := range item.Content {
				switch part.Type {
				case "output_text":
					if part.Text != "" {
						texts = append(texts, part.Text)
					}
				case "refusal":
					if part.Refusal != "" {
						texts = append(texts, part.Refusal)
					}
				case "", "input_text":
					// Tolerate proxies that echo input-style text in output.
					if part.Text != "" {
						texts = append(texts, part.Text)
					}
				default:
					// Unknown output content (annotations, files) is ignored.
				}
			}
		case "function_call":
			call, err := c.convertFunctionCall(item)
			if err != nil {
				return model.Message{}, c.contractErrorf("output item %d: %v", i, err)
			}
			calls = append(calls, call)
			if item.ID != "" && call.ID != "" {
				if items.FunctionCallIDs == nil {
					items.FunctionCallIDs = make(map[string]string)
				}
				items.FunctionCallIDs[call.ID] = item.ID
			}
		case "reasoning":
			for _, summary := range item.Summary {
				if summary.Text != "" {
					reasoning = append(reasoning, summary.Text)
				}
			}
		default:
			// Unknown output item types are ignored for forward compatibility;
			// they are not replayed because the adapter cannot validate them.
		}
	}

	message := model.Message{Role: model.RoleAssistant}
	if text := strings.Join(texts, ""); text != "" {
		message.Content = []model.ContentPart{model.TextPart(text)}
	}
	if len(reasoning) > 0 {
		message.Reasoning = &model.Reasoning{Text: strings.Join(reasoning, "\n")}
	}
	message.ToolCalls = calls
	switch {
	case len(calls) > 0:
		message.FinishReason = "tool_calls"
	case decoded.Status == "incomplete":
		message.FinishReason = "incomplete"
	default:
		message.FinishReason = "stop"
	}
	if len(items.MessageIDs) > 0 || len(items.FunctionCallIDs) > 0 {
		raw, err := json.Marshal(items)
		if err != nil {
			return model.Message{}, c.contractErrorf("failed to encode output item ids")
		}
		message.Extras = map[string]json.RawMessage{itemsExtrasKey: raw}
	}
	return message, nil
}

func (c *Client) convertFunctionCall(item responseOutputItem) (model.ToolCall, error) {
	callID := strings.TrimSpace(item.CallID)
	if callID == "" {
		return model.ToolCall{}, fmt.Errorf("function call has no call_id")
	}
	name := strings.TrimSpace(item.Name)
	if name == "" {
		return model.ToolCall{}, fmt.Errorf("function call %q has no name", callID)
	}
	arguments, err := decodeToolArguments(item.Arguments)
	if err != nil {
		// Never echo raw arguments: they may contain user data.
		return model.ToolCall{}, fmt.Errorf("function call %q has malformed JSON arguments", callID)
	}
	call := model.ToolCall{ID: callID, Name: name, Arguments: arguments}
	if err := call.Validate(); err != nil {
		return model.ToolCall{}, err
	}
	return call, nil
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

func convertUsage(usage *responseUsage) (model.Usage, error) {
	if usage == nil {
		return model.Usage{}, nil
	}
	converted := model.Usage{
		InputTokens:  usage.InputTokens,
		OutputTokens: usage.OutputTokens,
	}
	// Responses reports input_tokens as the total including cached tokens;
	// Pricing.Estimate subtracts cached reads, matching the other adapters.
	if usage.InputTokensDetails != nil {
		converted.CacheReadTokens = usage.InputTokensDetails.CachedTokens
	}
	if usage.OutputTokensDetails != nil {
		converted.ReasoningTokens = usage.OutputTokensDetails.ReasoningTokens
	}
	if err := converted.Validate(); err != nil {
		return model.Usage{}, err
	}
	return converted, nil
}
