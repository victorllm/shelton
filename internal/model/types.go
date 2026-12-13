package model

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Role is the author of a message.
type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

func (r Role) Valid() bool {
	switch r {
	case RoleSystem, RoleUser, RoleAssistant, RoleTool:
		return true
	default:
		return false
	}
}

// ContentType identifies the kind of a multimodal content part.
type ContentType string

const (
	ContentText  ContentType = "text"
	ContentImage ContentType = "image"
	ContentFile  ContentType = "file"
)

// ContentPart is one piece of message content. Text is used for text, while
// image and file parts use one of URL, Data or Path.
type ContentPart struct {
	Type ContentType `json:"type"`
	Text string      `json:"text,omitempty"`
	URL  string      `json:"url,omitempty"`
	Data string      `json:"data,omitempty"`
	Path string      `json:"path,omitempty"`
	// Ref is an opaque reference into the profile attachment store. It is
	// resolved to Data before a provider request; adapters never read it.
	Ref      string `json:"ref,omitempty"`
	MIMEType string `json:"mime_type,omitempty"`
	Name     string `json:"name,omitempty"`
}

// TextPart creates a text content part.
func TextPart(text string) ContentPart {
	return ContentPart{Type: ContentText, Text: text}
}

// ImagePart creates an image content part from a URL or data URI.
func ImagePart(url, mimeType string) ContentPart {
	return ContentPart{Type: ContentImage, URL: url, MIMEType: mimeType}
}

// FilePart creates a file reference content part.
func FilePart(path, name, mimeType string) ContentPart {
	return ContentPart{Type: ContentFile, Path: path, Name: name, MIMEType: mimeType}
}

// Validate checks a content part.
func (p ContentPart) Validate() error {
	switch p.Type {
	case ContentText:
		if p.Text == "" {
			return NewError(CodeInvalidMessage, "content.validate", "text content part is empty")
		}
	case ContentImage:
		if p.URL == "" && p.Data == "" && p.Path == "" && p.Ref == "" {
			return NewError(CodeInvalidMessage, "content.validate", "image content part has no URL, data, path or ref")
		}
	case ContentFile:
		if p.URL == "" && p.Data == "" && p.Path == "" && p.Ref == "" {
			return NewError(CodeInvalidMessage, "content.validate", "file content part has no URL, data, path or ref")
		}
	default:
		return NewError(CodeInvalidMessage, "content.validate", fmt.Sprintf("unknown content type %q", p.Type))
	}
	return nil
}

// ToolCall is a function call emitted by an assistant message.
type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// NewToolCall marshals args into canonical JSON arguments. A nil value becomes
// an empty object.
func NewToolCall(id, name string, args any) (ToolCall, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return ToolCall{}, WrapErrorf(CodeInvalidInput, "tool_call.new", err, "marshal arguments for %s", name)
	}
	if string(raw) == "null" {
		raw = json.RawMessage(`{}`)
	}
	return ToolCall{ID: id, Name: name, Arguments: raw}, nil
}

// Validate checks the call identifier, name and JSON arguments.
func (c ToolCall) Validate() error {
	if strings.TrimSpace(c.ID) == "" {
		return NewError(CodeInvalidMessage, "tool_call.validate", "tool call id is empty")
	}
	if strings.TrimSpace(c.Name) == "" {
		return NewError(CodeInvalidMessage, "tool_call.validate", "tool call name is empty")
	}
	if len(c.Arguments) == 0 || !json.Valid(c.Arguments) {
		return NewError(CodeInvalidMessage, "tool_call.validate", fmt.Sprintf("tool call %s has invalid JSON arguments", c.ID))
	}
	return nil
}

// ToolResult is the outcome of one tool call before it is converted into a
// tool-role message.
type ToolResult struct {
	CallID    string   `json:"call_id"`
	Name      string   `json:"name,omitempty"`
	Content   string   `json:"content,omitempty"`
	IsError   bool     `json:"is_error,omitempty"`
	Artifacts []string `json:"artifacts,omitempty"`
}

// Validate checks the minimum fields needed to pair a result with a call.
func (r ToolResult) Validate() error {
	if strings.TrimSpace(r.CallID) == "" {
		return NewError(CodeInvalidMessage, "tool_result.validate", "tool result call_id is empty")
	}
	if strings.TrimSpace(r.Name) == "" {
		return NewError(CodeInvalidMessage, "tool_result.validate", "tool result name is empty")
	}
	return nil
}

// Message converts the result into a tool-role message.
func (r ToolResult) Message() Message {
	msg := Message{
		Role:       RoleTool,
		ToolCallID: r.CallID,
		ToolName:   r.Name,
	}
	if r.Content != "" {
		msg.Content = []ContentPart{TextPart(r.Content)}
	}
	if r.IsError || len(r.Artifacts) > 0 {
		msg.Extras = make(map[string]json.RawMessage)
		if r.IsError {
			msg.Extras["is_error"] = json.RawMessage(`true`)
		}
		if len(r.Artifacts) > 0 {
			if raw, err := json.Marshal(r.Artifacts); err == nil {
				msg.Extras["artifacts"] = raw
			}
		}
	}
	return msg
}

// Reasoning is provider reasoning/thinking content. Signature and Details must
// be preserved for providers that require them on subsequent turns.
type Reasoning struct {
	Text      string          `json:"text,omitempty"`
	Signature string          `json:"signature,omitempty"`
	Details   json.RawMessage `json:"details,omitempty"`
}

// Validate checks opaque reasoning details.
func (r Reasoning) Validate() error {
	if len(r.Details) > 0 && !json.Valid(r.Details) {
		return NewError(CodeInvalidMessage, "reasoning.validate", "reasoning details are invalid JSON")
	}
	return nil
}

// Usage is the normalized token accounting for one model call or a session.
type Usage struct {
	InputTokens      int     `json:"input_tokens"`
	OutputTokens     int     `json:"output_tokens"`
	CacheReadTokens  int     `json:"cache_read_tokens"`
	CacheWriteTokens int     `json:"cache_write_tokens"`
	ReasoningTokens  int     `json:"reasoning_tokens"`
	CostUSD          float64 `json:"cost_usd,omitempty"`
}

// Total returns the non-cached token total exposed by the provider.
func (u Usage) Total() int {
	return u.InputTokens + u.OutputTokens
}

// Add accumulates another usage record.
func (u *Usage) Add(other Usage) {
	u.InputTokens += other.InputTokens
	u.OutputTokens += other.OutputTokens
	u.CacheReadTokens += other.CacheReadTokens
	u.CacheWriteTokens += other.CacheWriteTokens
	u.ReasoningTokens += other.ReasoningTokens
	u.CostUSD += other.CostUSD
}

// Validate rejects negative counters.
func (u Usage) Validate() error {
	if u.InputTokens < 0 || u.OutputTokens < 0 || u.CacheReadTokens < 0 ||
		u.CacheWriteTokens < 0 || u.ReasoningTokens < 0 || u.CostUSD < 0 {
		return NewError(CodeInvalidMessage, "usage.validate", "usage counters must be non-negative")
	}
	return nil
}

// Source identifies the entry point that created a session.
type Source string

const (
	SourceCLI      Source = "cli"
	SourceGateway  Source = "gateway"
	SourceTelegram Source = "telegram"
	SourceWebhook  Source = "webhook"
	SourceCron     Source = "cron"
	SourceSubagent Source = "subagent"
	SourceAPI      Source = "api"
	SourceResume   Source = "resume"
	SourceFork     Source = "fork"
)

func (s Source) Valid() bool {
	switch s {
	case SourceCLI, SourceGateway, SourceTelegram, SourceWebhook, SourceCron, SourceSubagent, SourceAPI, SourceResume, SourceFork:
		return true
	default:
		return false
	}
}

// SessionStatus is the lifecycle state of a session segment.
type SessionStatus string

const (
	SessionActive      SessionStatus = "active"
	SessionEnded       SessionStatus = "ended"
	SessionInterrupted SessionStatus = "interrupted"
)

func (s SessionStatus) Valid() bool {
	switch s {
	case SessionActive, SessionEnded, SessionInterrupted:
		return true
	default:
		return false
	}
}

// ConversationKind identifies why a conversation exists.
type ConversationKind string

const (
	ConversationCLI      ConversationKind = "cli"
	ConversationGateway  ConversationKind = "gateway"
	ConversationCron     ConversationKind = "cron"
	ConversationSubagent ConversationKind = "subagent"
	ConversationAPI      ConversationKind = "api"
)

func (k ConversationKind) Valid() bool {
	switch k {
	case ConversationCLI, ConversationGateway, ConversationCron, ConversationSubagent, ConversationAPI:
		return true
	default:
		return false
	}
}
