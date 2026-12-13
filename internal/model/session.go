package model

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Conversation is the logical, long-lived thread. Compression creates new
// session segments beneath the same conversation.
type Conversation struct {
	ID                       string            `json:"id"`
	Kind                     ConversationKind  `json:"kind"`
	Title                    string            `json:"title,omitempty"`
	ParentConversationID     string            `json:"parent_conversation_id,omitempty"`
	CreatedAt                time.Time         `json:"created_at"`
	UpdatedAt                time.Time         `json:"updated_at"`
	ArchivedAt               *time.Time        `json:"archived_at,omitempty"`
	ArchiveReason            string            `json:"archive_reason,omitempty"`
	ForkedFromConversationID string            `json:"forked_from_conversation_id,omitempty"`
	Metadata                 map[string]string `json:"metadata,omitempty"`
}

// Validate checks the minimum conversation fields.
func (c Conversation) Validate() error {
	if strings.TrimSpace(c.ID) == "" {
		return NewError(CodeInvalidMessage, "conversation.validate", "conversation id is empty")
	}
	if !c.Kind.Valid() {
		return NewError(CodeInvalidMessage, "conversation.validate", fmt.Sprintf("invalid conversation kind %q", c.Kind))
	}
	return nil
}

// Session end reasons and metadata keys shared by ctxmgr, the store and the
// agent runner. Compression creates a child segment; the parent keeps its
// messages and records why it ended.
const (
	SessionEndReasonCompressed   = "compressed"
	SessionEndReasonInterrupted  = "interrupted"
	SessionEndReasonResumedOther = "resumed_other"
	SessionEndReasonForked       = "forked"

	SessionMetadataContextSummary         = "context_summary"
	SessionMetadataCompressedFrom         = "compressed_from"
	SessionMetadataCacheInvalidatedAt     = "cache_invalidated_at"
	SessionMetadataCacheInvalidationCause = "cache_invalidation_reason"

	// ConversationMetadataWorkspace persists the resolved working directory an
	// editor session was opened with. Conversations without it (legacy rows)
	// use agent.workspace. The value is a canonical absolute path.
	ConversationMetadataWorkspace = "workspace"
	// ConversationMetadataTitle persists the automatic conversation title.
	// It is written once after the first successful interactive turn and is
	// never overwritten; readers prefer it over the legacy conversations.title
	// column.
	ConversationMetadataTitle = "title"
)

// Session is one active/compressed segment inside a conversation.
type Session struct {
	ID              string            `json:"id"`
	ConversationID  string            `json:"conversation_id"`
	ParentSessionID string            `json:"parent_session_id,omitempty"`
	Source          Source            `json:"source"`
	Model           string            `json:"model,omitempty"`
	ModelConfig     json.RawMessage   `json:"model_config,omitempty"`
	PromptSnapshot  json.RawMessage   `json:"prompt_snapshot,omitempty"`
	Status          SessionStatus     `json:"status"`
	StartedAt       time.Time         `json:"started_at"`
	EndedAt         *time.Time        `json:"ended_at,omitempty"`
	EndReason       string            `json:"end_reason,omitempty"`
	MessageCount    int               `json:"message_count"`
	ToolCallCount   int               `json:"tool_call_count"`
	Usage           Usage             `json:"usage"`
	Metadata        map[string]string `json:"metadata,omitempty"`
}

// Validate checks the minimum session fields and JSON payloads.
func (s Session) Validate() error {
	if strings.TrimSpace(s.ID) == "" {
		return NewError(CodeInvalidMessage, "session.validate", "session id is empty")
	}
	if strings.TrimSpace(s.ConversationID) == "" {
		return NewError(CodeInvalidMessage, "session.validate", "conversation id is empty")
	}
	if !s.Source.Valid() {
		return NewError(CodeInvalidMessage, "session.validate", fmt.Sprintf("invalid session source %q", s.Source))
	}
	if !s.Status.Valid() {
		return NewError(CodeInvalidMessage, "session.validate", fmt.Sprintf("invalid session status %q", s.Status))
	}
	if s.MessageCount < 0 || s.ToolCallCount < 0 {
		return NewError(CodeInvalidMessage, "session.validate", "message/tool call counts must be non-negative")
	}
	if len(s.ModelConfig) > 0 && !json.Valid(s.ModelConfig) {
		return NewError(CodeInvalidMessage, "session.validate", "model_config is invalid JSON")
	}
	if len(s.PromptSnapshot) > 0 && !json.Valid(s.PromptSnapshot) {
		return NewError(CodeInvalidMessage, "session.validate", "prompt_snapshot is invalid JSON")
	}
	return s.Usage.Validate()
}
