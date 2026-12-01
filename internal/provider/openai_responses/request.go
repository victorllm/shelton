package openairesponses

import (
	"encoding/json"
	"fmt"
	"strings"

	"shelton/internal/model"
	"shelton/internal/provider"
)

// itemsExtrasKey stores the Responses output item ids on an assistant message.
// The API treats ids as optional on replay, but preserving them keeps
// reasoning/tool continuations stable across turns and matches what the
// provider emitted. The shape is documented by persistedItems.
const itemsExtrasKey = "openai_responses_items"

// persistedItems is the JSON stored in Message.Extras. MessageIDs holds the
// message item ids in output order; FunctionCallIDs maps a normalized tool
// call id (call_id) to its output item id.
type persistedItems struct {
	MessageIDs      []string          `json:"message_ids,omitempty"`
	FunctionCallIDs map[string]string `json:"function_call_ids,omitempty"`
}

type responsesRequest struct {
	Model           string        `json:"model"`
	Instructions    string        `json:"instructions,omitempty"`
	Input           []any         `json:"input"`
	Tools           []requestTool `json:"tools,omitempty"`
	Temperature     *float64      `json:"temperature,omitempty"`
	MaxOutputTokens int           `json:"max_output_tokens,omitempty"`
	Stream          bool          `json:"stream"`
	Store           bool          `json:"store"`
	PromptCacheKey  string        `json:"prompt_cache_key,omitempty"`
}

type requestTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters"`
}

type requestMessageItem struct {
	Type    string               `json:"type"`
	Role    string               `json:"role"`
	Content []requestContentPart `json:"content"`
	ID      string               `json:"id,omitempty"`
}

type requestContentPart struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	ImageURL string `json:"image_url,omitempty"`
}

type requestFunctionCallItem struct {
	Type      string `json:"type"`
	ID        string `json:"id,omitempty"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type requestFunctionCallOutputItem struct {
	Type   string `json:"type"`
	CallID string `json:"call_id"`
	Output string `json:"output"`
}

// buildRequestWithStream is the shared conversion used by streaming and
// non-streaming requests.
func (c *Client) buildRequestWithStream(request provider.Request, stream bool) (responsesRequest, error) {
	if err := request.Validate(); err != nil {
		return responsesRequest{}, err
	}

	built := responsesRequest{
		Model:           request.Model,
		Instructions:    systemText(request.System),
		Temperature:     request.Temperature,
		MaxOutputTokens: request.MaxTokens,
		Stream:          stream,
		// Nothing is stored server-side: conversation history is owned by
		// SQLite and replayed in full on every request.
		Store:          false,
		PromptCacheKey: strings.TrimSpace(request.CacheKey),
	}
	built.Input = make([]any, 0, len(request.Messages))
	for i, message := range request.Messages {
		items, err := convertMessage(message)
		if err != nil {
			return responsesRequest{}, requestErrorf("messages[%d]: %v", i, err)
		}
		built.Input = append(built.Input, items...)
	}
	if len(request.Tools) > 0 {
		built.Tools = make([]requestTool, 0, len(request.Tools))
		for _, tool := range request.Tools {
			parameters := tool.Parameters
			if len(parameters) == 0 {
				parameters = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			built.Tools = append(built.Tools, requestTool{
				Type:        "function",
				Name:        tool.Name,
				Description: tool.Description,
				Parameters:  parameters,
			})
		}
	}
	return built, nil
}

// convertMessage turns one normalized message into Responses input items.
// Assistant tool calls become standalone function_call items; tool results
// become function_call_output items.
func convertMessage(message model.Message) ([]any, error) {
	if err := message.Validate(); err != nil {
		return nil, err
	}
	switch message.Role {
	case model.RoleUser:
		content, err := convertContent(message.Content, "input_text", "input_image")
		if err != nil {
			return nil, err
		}
		return []any{requestMessageItem{Type: "message", Role: "user", Content: content}}, nil

	case model.RoleAssistant:
		items := persistedItemsFrom(message)
		var out []any
		if text := message.Text(); text != "" {
			item := requestMessageItem{
				Type:    "message",
				Role:    "assistant",
				Content: []requestContentPart{{Type: "output_text", Text: text}},
			}
			if len(items.MessageIDs) > 0 {
				item.ID = items.MessageIDs[0]
			}
			out = append(out, item)
		}
		for _, call := range message.ToolCalls {
			arguments := string(call.Arguments)
			if strings.TrimSpace(arguments) == "" {
				arguments = "{}"
			}
			out = append(out, requestFunctionCallItem{
				Type:      "function_call",
				ID:        items.FunctionCallIDs[call.ID],
				CallID:    call.ID,
				Name:      call.Name,
				Arguments: arguments,
			})
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("assistant message has no replayable content")
		}
		return out, nil

	case model.RoleTool:
		// The Responses API accepts a plain string for function_call_output.
		// Tool results are untrusted data and are never expanded into
		// instructions.
		return []any{requestFunctionCallOutputItem{
			Type:   "function_call_output",
			CallID: message.ToolCallID,
			Output: message.Text(),
		}}, nil

	default:
		return nil, fmt.Errorf("role %q is not supported by openai_responses", message.Role)
	}
}

// persistedItemsFrom reads replay metadata. Malformed extras are ignored: the
// ids are an optimization, while the message content is authoritative.
func persistedItemsFrom(message model.Message) persistedItems {
	raw, ok := message.Extras[itemsExtrasKey]
	if !ok || len(raw) == 0 {
		return persistedItems{}
	}
	var items persistedItems
	if err := json.Unmarshal(raw, &items); err != nil {
		return persistedItems{}
	}
	for _, id := range items.MessageIDs {
		if strings.TrimSpace(id) == "" {
			return persistedItems{}
		}
	}
	return items
}

// convertContent renders text and image parts. Responses distinguishes input
// text from output text, so the caller selects the part names.
func convertContent(parts []model.ContentPart, textType, imageType string) ([]requestContentPart, error) {
	if len(parts) == 0 {
		return nil, fmt.Errorf("content is empty")
	}
	converted := make([]requestContentPart, 0, len(parts))
	for i, part := range parts {
		switch part.Type {
		case model.ContentText:
			converted = append(converted, requestContentPart{Type: textType, Text: part.Text})
		case model.ContentImage:
			if textType != "input_text" {
				return nil, fmt.Errorf("content part %d: images are only supported in user input", i)
			}
			imageURL, err := convertImage(part)
			if err != nil {
				return nil, fmt.Errorf("content part %d: %v", i, err)
			}
			converted = append(converted, requestContentPart{Type: imageType, ImageURL: imageURL})
		default:
			return nil, fmt.Errorf("content part %d: type %q is not supported by openai_responses", i, part.Type)
		}
	}
	return converted, nil
}

func convertImage(part model.ContentPart) (string, error) {
	if part.URL != "" {
		return part.URL, nil
	}
	if part.Data != "" {
		if strings.HasPrefix(part.Data, "data:") {
			return part.Data, nil
		}
		if strings.TrimSpace(part.MIMEType) == "" {
			return "", fmt.Errorf("inline image data requires a mime type")
		}
		return "data:" + part.MIMEType + ";base64," + part.Data, nil
	}
	// Provider adapters never read local files; path policy belongs to tools.
	return "", fmt.Errorf("image content with only a local path is not supported; load the image first")
}

func systemText(blocks []provider.Block) string {
	texts := make([]string, 0, len(blocks))
	for _, block := range blocks {
		if block.Text == "" {
			continue
		}
		texts = append(texts, block.Text)
	}
	return strings.Join(texts, "\n\n")
}

func requestErrorf(format string, args ...any) error {
	return model.NewError(model.CodeInvalidInput, "openai_responses.request", fmt.Sprintf(format, args...))
}
