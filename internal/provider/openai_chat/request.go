package openaichat

import (
	"encoding/json"
	"fmt"
	"strings"

	"shelton/internal/model"
	"shelton/internal/provider"
)

// Wire types intentionally use structs rather than maps so request bodies are
// deterministic and easy to inspect in contract tests.

type chatRequest struct {
	Model       string               `json:"model"`
	Messages    []chatRequestMessage `json:"messages"`
	Tools       []chatRequestTool    `json:"tools,omitempty"`
	Temperature *float64             `json:"temperature,omitempty"`
	MaxTokens   int                  `json:"max_tokens,omitempty"`
	Stream      bool                 `json:"stream"`
}

type chatRequestMessage struct {
	Role       string                `json:"role"`
	Content    any                   `json:"content,omitempty"`
	ToolCalls  []chatRequestToolCall `json:"tool_calls,omitempty"`
	ToolCallID string                `json:"tool_call_id,omitempty"`
}

type chatRequestToolCall struct {
	ID       string                  `json:"id"`
	Type     string                  `json:"type"`
	Function chatRequestFunctionCall `json:"function"`
}

type chatRequestFunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type chatRequestTool struct {
	Type     string              `json:"type"`
	Function chatRequestFunction `json:"function"`
}

type chatRequestFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters"`
}

type chatContentPart struct {
	Type     string        `json:"type"`
	Text     string        `json:"text,omitempty"`
	ImageURL *chatImageURL `json:"image_url,omitempty"`
}

type chatImageURL struct {
	URL string `json:"url"`
}

// buildRequest validates the provider request and converts it to the OpenAI
// Chat Completions wire format with streaming disabled.
func buildRequest(request provider.Request) (chatRequest, error) {
	return buildRequestWithStream(request, false)
}

// buildRequestWithStream is the shared conversion used by streaming and
// non-streaming requests.
func buildRequestWithStream(request provider.Request, stream bool) (chatRequest, error) {
	if err := request.Validate(); err != nil {
		return chatRequest{}, err
	}

	built := chatRequest{
		Model:       request.Model,
		Temperature: request.Temperature,
		MaxTokens:   request.MaxTokens,
		Stream:      stream,
	}
	if system := systemText(request.System); system != "" {
		built.Messages = append(built.Messages, chatRequestMessage{Role: "system", Content: system})
	}
	for i, message := range request.Messages {
		converted, err := convertMessage(message)
		if err != nil {
			return chatRequest{}, requestErrorf("messages[%d]: %v", i, err)
		}
		built.Messages = append(built.Messages, converted)
	}
	if len(request.Tools) > 0 {
		built.Tools = make([]chatRequestTool, 0, len(request.Tools))
		for _, tool := range request.Tools {
			parameters := tool.Parameters
			if len(parameters) == 0 {
				parameters = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			built.Tools = append(built.Tools, chatRequestTool{
				Type: "function",
				Function: chatRequestFunction{
					Name:        tool.Name,
					Description: tool.Description,
					Parameters:  parameters,
				},
			})
		}
	}
	return built, nil
}

func convertMessage(message model.Message) (chatRequestMessage, error) {
	if err := message.Validate(); err != nil {
		return chatRequestMessage{}, err
	}
	content, err := convertContent(message.Content)
	if err != nil {
		return chatRequestMessage{}, err
	}

	converted := chatRequestMessage{Role: string(message.Role), Content: content}
	switch message.Role {
	case model.RoleAssistant:
		for _, call := range message.ToolCalls {
			arguments := string(call.Arguments)
			if arguments == "" {
				arguments = "{}"
			}
			converted.ToolCalls = append(converted.ToolCalls, chatRequestToolCall{
				ID:   call.ID,
				Type: "function",
				Function: chatRequestFunctionCall{
					Name:      call.Name,
					Arguments: arguments,
				},
			})
		}
	case model.RoleTool:
		if converted.Content == nil {
			// OpenAI requires a content field on tool messages even when the
			// tool produced no text.
			converted.Content = ""
		}
		converted.ToolCallID = message.ToolCallID
	}
	return converted, nil
}

// convertContent renders a string for text-only content and an array for
// multimodal content. Reasoning and provider extras are not sent back on
// Chat Completions requests.
func convertContent(parts []model.ContentPart) (any, error) {
	if len(parts) == 0 {
		return nil, nil
	}
	textOnly := true
	for _, part := range parts {
		if part.Type != model.ContentText {
			textOnly = false
			break
		}
	}
	if textOnly {
		var builder strings.Builder
		for _, part := range parts {
			builder.WriteString(part.Text)
		}
		return builder.String(), nil
	}

	converted := make([]chatContentPart, 0, len(parts))
	for i, part := range parts {
		switch part.Type {
		case model.ContentText:
			converted = append(converted, chatContentPart{Type: "text", Text: part.Text})
		case model.ContentImage:
			imageURL, err := convertImage(part)
			if err != nil {
				return nil, requestErrorf("content part %d: %v", i, err)
			}
			converted = append(converted, chatContentPart{
				Type:     "image_url",
				ImageURL: &chatImageURL{URL: imageURL},
			})
		default:
			return nil, requestErrorf("content part %d: type %q is not supported by openai_chat", i, part.Type)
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
	// Never read local files in a provider adapter; path policy belongs to the
	// tool layer.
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
	return model.NewError(model.CodeInvalidInput, "openai_chat.request", fmt.Sprintf(format, args...))
}
