package anthropic

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"shelton/internal/model"
	"shelton/internal/provider"
)

const (
	// defaultMaxTokens is used when the caller leaves Request.MaxTokens at zero.
	// The Messages API requires max_tokens on every request.
	defaultMaxTokens = 8192

	// thinkingExtrasKey stores the ordered Anthropic thinking and
	// redacted_thinking blocks emitted by the provider. Signatures are opaque
	// and must be replayed byte-for-byte on later turns.
	thinkingExtrasKey = "anthropic_thinking"
)

type cacheControl struct {
	Type string `json:"type"`
	TTL  string `json:"ttl,omitempty"`
}

type systemTextBlock struct {
	Type         string        `json:"type"`
	Text         string        `json:"text"`
	CacheControl *cacheControl `json:"cache_control,omitempty"`
}

type imageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
	URL       string `json:"url,omitempty"`
}

type imageRequestBlock struct {
	Type         string        `json:"type"`
	Source       imageSource   `json:"source"`
	CacheControl *cacheControl `json:"cache_control,omitempty"`
}

type textRequestBlock struct {
	Type         string        `json:"type"`
	Text         string        `json:"text"`
	CacheControl *cacheControl `json:"cache_control,omitempty"`
}

type thinkingRequestBlock struct {
	Type      string `json:"type"`
	Thinking  string `json:"thinking"`
	Signature string `json:"signature"`
}

type redactedThinkingRequestBlock struct {
	Type string `json:"type"`
	Data string `json:"data"`
}

type toolUseRequestBlock struct {
	Type         string          `json:"type"`
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Input        json.RawMessage `json:"input"`
	CacheControl *cacheControl   `json:"cache_control,omitempty"`
}

type toolResultRequestBlock struct {
	Type         string        `json:"type"`
	ToolUseID    string        `json:"tool_use_id"`
	Content      string        `json:"content"`
	IsError      bool          `json:"is_error,omitempty"`
	CacheControl *cacheControl `json:"cache_control,omitempty"`
}

type requestMessage struct {
	Role    string `json:"role"`
	Content []any  `json:"content"`
}

type requestTool struct {
	Name         string          `json:"name"`
	Description  string          `json:"description,omitempty"`
	InputSchema  json.RawMessage `json:"input_schema"`
	CacheControl *cacheControl   `json:"cache_control,omitempty"`
}

type messagesRequest struct {
	Model       string            `json:"model"`
	MaxTokens   int               `json:"max_tokens"`
	System      []systemTextBlock `json:"system,omitempty"`
	Messages    []requestMessage  `json:"messages"`
	Tools       []requestTool     `json:"tools,omitempty"`
	Temperature *float64          `json:"temperature,omitempty"`
	Stream      bool              `json:"stream"`
}

// persistedThinkingBlock is the JSON stored in Message.Extras. It mirrors the
// provider blocks that must be replayed unchanged.
type persistedThinkingBlock struct {
	Type      string `json:"type"`
	Thinking  string `json:"thinking,omitempty"`
	Signature string `json:"signature,omitempty"`
	Data      string `json:"data,omitempty"`
}

func (c *Client) cacheControl() *cacheControl {
	control := &cacheControl{Type: "ephemeral"}
	if c.cacheTTL == "1h" {
		control.TTL = "1h"
	}
	return control
}

// buildRequestWithStream is the shared conversion used by streaming and
// non-streaming requests.
func (c *Client) buildRequestWithStream(request provider.Request, stream bool) (messagesRequest, error) {
	if err := request.Validate(); err != nil {
		return messagesRequest{}, err
	}
	if request.Temperature != nil && *request.Temperature > 1 {
		return messagesRequest{}, requestErrorf("temperature must be between 0 and 1 for the Messages API")
	}

	maxTokens := request.MaxTokens
	if maxTokens == 0 {
		maxTokens = defaultMaxTokens
	}
	built := messagesRequest{
		Model:       request.Model,
		MaxTokens:   maxTokens,
		Temperature: request.Temperature,
		Stream:      stream,
	}
	built.System = convertSystem(request.System, c.cacheControl())

	if len(request.Tools) > 0 {
		built.Tools = make([]requestTool, 0, len(request.Tools))
		for _, tool := range request.Tools {
			schema := tool.Parameters
			if len(schema) == 0 {
				schema = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			built.Tools = append(built.Tools, requestTool{
				Name:        tool.Name,
				Description: tool.Description,
				InputSchema: schema,
			})
		}
		// The stable tool list is rendered before system and messages, so a
		// breakpoint on its last definition caches the whole tool prefix.
		built.Tools[len(built.Tools)-1].CacheControl = c.cacheControl()
	}

	for i := 0; i < len(request.Messages); i++ {
		message := request.Messages[i]
		if message.Role == model.RoleTool {
			// The Messages API carries tool results as user content blocks and
			// expects all results for one assistant turn in a single message.
			var content []any
			for ; i < len(request.Messages) && request.Messages[i].Role == model.RoleTool; i++ {
				block, err := convertToolResult(request.Messages[i])
				if err != nil {
					return messagesRequest{}, requestErrorf("messages[%d]: %v", i, err)
				}
				content = append(content, block)
			}
			i--
			built.Messages = append(built.Messages, requestMessage{Role: "user", Content: content})
			continue
		}
		converted, err := convertMessage(message)
		if err != nil {
			return messagesRequest{}, requestErrorf("messages[%d]: %v", i, err)
		}
		built.Messages = append(built.Messages, converted)
	}

	// Put the final breakpoint on the growing conversation tail. Everything
	// before it is byte-stable across turns, so the next request reads the
	// cached prefix and extends it.
	if len(built.Messages) > 0 {
		markLastCacheable(built.Messages[len(built.Messages)-1].Content, c.cacheControl())
	}

	if count := countCacheBreakpoints(built); count > maxCacheBreakpoints {
		return messagesRequest{}, model.NewError(model.CodeInternal, "anthropic.request",
			fmt.Sprintf("request has %d cache breakpoints, limit is %d", count, maxCacheBreakpoints))
	}
	return built, nil
}

func convertSystem(blocks []provider.Block, control *cacheControl) []systemTextBlock {
	if len(blocks) == 0 {
		return nil
	}
	converted := make([]systemTextBlock, 0, len(blocks))
	lastCacheable := -1
	for _, block := range blocks {
		if block.Text == "" {
			continue
		}
		converted = append(converted, systemTextBlock{Type: "text", Text: block.Text})
		if block.Cacheable {
			lastCacheable = len(converted) - 1
		}
	}
	if lastCacheable >= 0 {
		converted[lastCacheable].CacheControl = control
	}
	return converted
}

func convertMessage(message model.Message) (requestMessage, error) {
	if err := message.Validate(); err != nil {
		return requestMessage{}, err
	}
	switch message.Role {
	case model.RoleUser:
		content, err := convertUserContent(message)
		if err != nil {
			return requestMessage{}, err
		}
		return requestMessage{Role: "user", Content: content}, nil
	case model.RoleAssistant:
		content, err := convertAssistantContent(message)
		if err != nil {
			return requestMessage{}, err
		}
		return requestMessage{Role: "assistant", Content: content}, nil
	default:
		return requestMessage{}, fmt.Errorf("role %q is not supported in a Messages request", message.Role)
	}
}

func convertUserContent(message model.Message) ([]any, error) {
	content := make([]any, 0, len(message.Content))
	for i, part := range message.Content {
		switch part.Type {
		case model.ContentText:
			if part.Text == "" {
				continue
			}
			content = append(content, textRequestBlock{Type: "text", Text: part.Text})
		case model.ContentImage:
			block, err := convertImage(part)
			if err != nil {
				return nil, requestErrorf("content part %d: %v", i, err)
			}
			content = append(content, block)
		default:
			return nil, requestErrorf("content part %d: type %q is not supported by anthropic_messages", i, part.Type)
		}
	}
	if len(content) == 0 {
		return nil, fmt.Errorf("message has no supported content")
	}
	return content, nil
}

func convertAssistantContent(message model.Message) ([]any, error) {
	content := make([]any, 0, len(message.Content)+len(message.ToolCalls)+1)
	thinking, err := replayThinkingBlocks(message)
	if err != nil {
		return nil, err
	}
	content = append(content, thinking...)

	for _, part := range message.Content {
		switch part.Type {
		case model.ContentText:
			if part.Text == "" {
				continue
			}
			content = append(content, textRequestBlock{Type: "text", Text: part.Text})
		case model.ContentImage:
			block, err := convertImage(part)
			if err != nil {
				return nil, err
			}
			content = append(content, block)
		default:
			return nil, requestErrorf("assistant content type %q is not supported by anthropic_messages", part.Type)
		}
	}
	for _, call := range message.ToolCalls {
		input, err := canonicalToolInput(call)
		if err != nil {
			return nil, err
		}
		content = append(content, toolUseRequestBlock{
			Type:  "tool_use",
			ID:    call.ID,
			Name:  call.Name,
			Input: input,
		})
	}
	if len(content) == 0 {
		return nil, fmt.Errorf("assistant message has no replayable content")
	}
	return content, nil
}

// replayThinkingBlocks returns the provider blocks stored on a previous
// assistant message. Extras is authoritative because it preserves block order,
// including redacted_thinking. Reasoning.Text/Signature is a fallback for data
// written before Extras was populated; a block without a signature cannot be
// replayed and is omitted rather than sent invalid.
func replayThinkingBlocks(message model.Message) ([]any, error) {
	if raw, ok := message.Extras[thinkingExtrasKey]; ok {
		var blocks []persistedThinkingBlock
		if err := json.Unmarshal(raw, &blocks); err != nil {
			return nil, requestErrorf("stored %s blocks are invalid JSON", thinkingExtrasKey)
		}
		converted := make([]any, 0, len(blocks))
		for i, block := range blocks {
			switch block.Type {
			case "thinking":
				if block.Signature == "" {
					return nil, requestErrorf("stored thinking block %d has no signature", i)
				}
				converted = append(converted, thinkingRequestBlock{
					Type:      "thinking",
					Thinking:  block.Thinking,
					Signature: block.Signature,
				})
			case "redacted_thinking":
				if block.Data == "" {
					return nil, requestErrorf("stored redacted_thinking block %d has no data", i)
				}
				converted = append(converted, redactedThinkingRequestBlock{Type: "redacted_thinking", Data: block.Data})
			default:
				return nil, requestErrorf("stored thinking block %d has unsupported type %q", i, block.Type)
			}
		}
		return converted, nil
	}
	if message.Reasoning != nil && message.Reasoning.Signature != "" {
		return []any{thinkingRequestBlock{
			Type:      "thinking",
			Thinking:  message.Reasoning.Text,
			Signature: message.Reasoning.Signature,
		}}, nil
	}
	return nil, nil
}

func convertToolResult(message model.Message) (toolResultRequestBlock, error) {
	if err := message.Validate(); err != nil {
		return toolResultRequestBlock{}, err
	}
	text := message.Text()
	return toolResultRequestBlock{
		Type:      "tool_result",
		ToolUseID: message.ToolCallID,
		Content:   text,
		IsError:   toolResultIsError(message),
	}, nil
}

func toolResultIsError(message model.Message) bool {
	raw, ok := message.Extras["is_error"]
	if !ok {
		return false
	}
	var isError bool
	if err := json.Unmarshal(raw, &isError); err != nil {
		return false
	}
	return isError
}

func canonicalToolInput(call model.ToolCall) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(call.Arguments)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage(`{}`), nil
	}
	canonical, err := model.CanonicalJSON(trimmed)
	if err != nil {
		return nil, requestErrorf("tool call %s has invalid JSON arguments", call.ID)
	}
	if len(canonical) == 0 || canonical[0] != '{' {
		return nil, requestErrorf("tool call %s arguments must be a JSON object", call.ID)
	}
	return json.RawMessage(canonical), nil
}

func convertImage(part model.ContentPart) (imageRequestBlock, error) {
	rawURL := strings.TrimSpace(part.URL)
	if strings.HasPrefix(rawURL, "data:") {
		mediaType, data, err := parseDataURI(rawURL)
		if err != nil {
			return imageRequestBlock{}, err
		}
		return base64Image(mediaType, data), nil
	}
	if part.Data != "" {
		if strings.HasPrefix(part.Data, "data:") {
			mediaType, data, err := parseDataURI(part.Data)
			if err != nil {
				return imageRequestBlock{}, err
			}
			return base64Image(mediaType, data), nil
		}
		mediaType := strings.TrimSpace(part.MIMEType)
		if mediaType == "" {
			return imageRequestBlock{}, fmt.Errorf("inline image data requires a mime type")
		}
		return base64Image(mediaType, part.Data), nil
	}
	if rawURL != "" {
		parsed, err := url.Parse(rawURL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return imageRequestBlock{}, fmt.Errorf("image URL must be an absolute http or https URL")
		}
		if parsed.User != nil {
			return imageRequestBlock{}, fmt.Errorf("image URL must not contain credentials")
		}
		return imageRequestBlock{
			Type:   "image",
			Source: imageSource{Type: "url", URL: rawURL},
		}, nil
	}
	// Never read local files in a provider adapter; path policy belongs to the
	// tool layer.
	return imageRequestBlock{}, fmt.Errorf("image content with only a local path is not supported; load the image first")
}

func base64Image(mediaType, data string) imageRequestBlock {
	return imageRequestBlock{
		Type: "image",
		Source: imageSource{
			Type:      "base64",
			MediaType: mediaType,
			Data:      data,
		},
	}
}

func parseDataURI(uri string) (mediaType, data string, err error) {
	rest, ok := strings.CutPrefix(uri, "data:")
	if !ok {
		return "", "", fmt.Errorf("image data URI is malformed")
	}
	comma := strings.Index(rest, ",")
	if comma < 0 {
		return "", "", fmt.Errorf("image data URI is malformed")
	}
	meta := rest[:comma]
	payload := rest[comma+1:]
	if !strings.HasSuffix(meta, ";base64") {
		return "", "", fmt.Errorf("image data URI must be base64 encoded")
	}
	mediaType = strings.TrimSuffix(meta, ";base64")
	if mediaType == "" {
		return "", "", fmt.Errorf("image data URI has no media type")
	}
	if payload == "" {
		return "", "", fmt.Errorf("image data URI has no data")
	}
	if strings.ContainsAny(payload, " \t\r\n") {
		return "", "", fmt.Errorf("image data URI contains whitespace")
	}
	return mediaType, payload, nil
}

// markLastCacheable marks the final content block that can carry a cache
// breakpoint. Thinking blocks cannot be modified and are skipped.
func markLastCacheable(content []any, control *cacheControl) bool {
	for i := len(content) - 1; i >= 0; i-- {
		switch block := content[i].(type) {
		case textRequestBlock:
			block.CacheControl = control
			content[i] = block
			return true
		case imageRequestBlock:
			block.CacheControl = control
			content[i] = block
			return true
		case toolUseRequestBlock:
			block.CacheControl = control
			content[i] = block
			return true
		case toolResultRequestBlock:
			block.CacheControl = control
			content[i] = block
			return true
		}
	}
	return false
}

func countCacheBreakpoints(request messagesRequest) int {
	count := 0
	for _, block := range request.System {
		if block.CacheControl != nil {
			count++
		}
	}
	for _, tool := range request.Tools {
		if tool.CacheControl != nil {
			count++
		}
	}
	for _, message := range request.Messages {
		for _, raw := range message.Content {
			switch block := raw.(type) {
			case textRequestBlock:
				if block.CacheControl != nil {
					count++
				}
			case imageRequestBlock:
				if block.CacheControl != nil {
					count++
				}
			case toolUseRequestBlock:
				if block.CacheControl != nil {
					count++
				}
			case toolResultRequestBlock:
				if block.CacheControl != nil {
					count++
				}
			}
		}
	}
	return count
}

func requestErrorf(format string, args ...any) error {
	return model.NewError(model.CodeInvalidInput, "anthropic.request", fmt.Sprintf(format, args...))
}
