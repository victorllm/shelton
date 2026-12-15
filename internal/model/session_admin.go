package model

import (
	"fmt"
	"strings"
	"time"
)

// SessionSummary is one session segment's metadata for `shelton session list`
// and `show`. It intentionally contains no message text or prompt content.
type SessionSummary struct {
	// ID is the stable public session id (the conversation's root segment).
	ID string `json:"id"`
	// ConversationID, ParentSessionID and SessionKeys are internal storage
	// details and are never serialized.
	ConversationID   string           `json:"-"`
	ConversationKind ConversationKind `json:"conversation_kind"`
	Title            string           `json:"title,omitempty"`
	ParentSessionID  string           `json:"-"`
	Source           Source           `json:"source"`
	Model            string           `json:"model,omitempty"`
	Status           SessionStatus    `json:"status"`
	StartedAt        time.Time        `json:"started_at"`
	EndedAt          *time.Time       `json:"ended_at,omitempty"`
	EndReason        string           `json:"end_reason,omitempty"`
	MessageCount     int              `json:"message_count"`
	ToolCallCount    int              `json:"tool_call_count"`
	Usage            Usage            `json:"usage"`
	SessionKeys      []string         `json:"-"`
}

// SessionListQuery narrows the offline session listing.
type SessionListQuery struct {
	Limit           int    `json:"limit"`
	Source          Source `json:"source,omitempty"`
	IncludeArchived bool   `json:"include_archived,omitempty"`
}

// Validate checks the listing bounds. Zero values select the CLI defaults.
func (q SessionListQuery) Validate() error {
	if q.Limit < 0 || q.Limit > 200 {
		return NewError(CodeInvalidInput, "session_list_query.validate",
			"limit must be between 0 and 200")
	}
	if q.Source != "" && !q.Source.Valid() {
		return NewError(CodeInvalidInput, "session_list_query.validate",
			fmt.Sprintf("invalid session source %q", q.Source))
	}
	return nil
}

// SessionListResult is the newest-first offline session listing.
type SessionListResult struct {
	Sessions []SessionSummary `json:"sessions"`
}

// SessionResolveResult maps a session id or key to the conversation's current
// active segment and the still-valid binding key. It is read-only and used by
// `attach --resume`; a session that cannot be attached is reported as an error
// instead of a zero value.
type SessionResolveResult struct {
	// SessionID is the internal active (or attachable interrupted) segment id.
	SessionID string `json:"session_id"`
	// StableSessionID is the conversation's root segment id exposed as the
	// public session id. It does not change across compression or resume.
	StableSessionID string        `json:"stable_session_id"`
	ConversationID  string        `json:"conversation_id"`
	SessionKey      string        `json:"session_key"`
	Source          Source        `json:"source"`
	Status          SessionStatus `json:"status"`
	// Active reports whether the resolved segment is still active. An
	// interrupted segment is attachable (the runtime reactivates it) but is
	// not active before the attachment.
	Active bool `json:"active"`
}

// SessionConversationInfo is the conversation record shown by `session show`.
type SessionConversationInfo struct {
	ID                   string           `json:"-"`
	Kind                 ConversationKind `json:"kind"`
	Title                string           `json:"title,omitempty"`
	ParentConversationID string           `json:"-"`
	Workspace            string           `json:"workspace,omitempty"`
	CreatedAt            time.Time        `json:"created_at"`
	UpdatedAt            time.Time        `json:"updated_at"`
}

// SessionBindingInfo is one persisted session key bound to a conversation.
type SessionBindingInfo struct {
	SessionKey string    `json:"session_key"`
	UserID     string    `json:"user_id,omitempty"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// SessionSubagentInfo is one delegated job related to the shown conversation.
// Goal and result text are never included.
type SessionSubagentInfo struct {
	ID                   string     `json:"id"`
	Status               string     `json:"status"`
	ParentConversationID string     `json:"-"`
	ChildConversationID  string     `json:"-"`
	CreatedAt            time.Time  `json:"created_at"`
	CompletedAt          *time.Time `json:"completed_at,omitempty"`
}

// SessionDetail is the metadata bundle returned by `shelton session show`:
// the resolved segment, its conversation, every segment in that conversation
// (compression lineage), bindings, conversation-wide usage and related
// subagent jobs. It never includes transcript messages.
type SessionDetail struct {
	Session      SessionSummary          `json:"session"`
	Conversation SessionConversationInfo `json:"conversation"`
	// ActiveSessionID is the internal active segment used for context and
	// message reads. Segments and Bindings are internal views.
	ActiveSessionID string                `json:"-"`
	Segments        []SessionSummary      `json:"-"`
	Bindings        []SessionBindingInfo  `json:"-"`
	Usage           Usage                 `json:"usage"`
	Context         *SessionContextInfo   `json:"context,omitempty"`
	SubagentJobs    []SessionSubagentInfo `json:"subagent_jobs,omitempty"`
}

// SessionContextInfo is a read-only estimate of the active session's context
// usage. It never changes prompt assembly, compaction or billing.
type SessionContextInfo struct {
	EstimatedTokens int     `json:"estimated_tokens"`
	ContextWindow   int     `json:"context_window"`
	MaxOutputTokens int     `json:"max_output_tokens"`
	Percent         float64 `json:"percent"`
	Source          string  `json:"source"`
}

// SessionDeleteTarget selects a conversation cascade for deletion. Exactly one
// field must be set: Session accepts a session id or binding key, Conversation
// accepts a conversation id.
type SessionDeleteTarget struct {
	Session      string `json:"session,omitempty"`
	Conversation string `json:"conversation,omitempty"`
}

// Validate normalizes the target and requires exactly one selector.
func (t *SessionDeleteTarget) Validate() error {
	if t == nil {
		return NewError(CodeInvalidInput, "session_delete_target.validate", "target is nil")
	}
	t.Session = strings.TrimSpace(t.Session)
	t.Conversation = strings.TrimSpace(t.Conversation)
	if (t.Session == "") == (t.Conversation == "") {
		return NewError(CodeInvalidInput, "session_delete_target.validate",
			"exactly one of session or conversation is required")
	}
	return nil
}

// SessionDeleteCounts is the per-table row count for a conversation cascade.
type SessionDeleteCounts struct {
	Conversations   int `json:"conversations"`
	Sessions        int `json:"sessions"`
	Messages        int `json:"messages"`
	UsageEvents     int `json:"usage_events"`
	SessionBindings int `json:"session_bindings"`
	GatewayBindings int `json:"gateway_bindings"`
	Approvals       int `json:"approvals"`
	ToolAudit       int `json:"tool_audit"`
	SessionQueue    int `json:"session_queue"`
	SubagentJobs    int `json:"subagent_jobs"`
	CronRunsCleared int `json:"cron_runs_cleared"`
	GatewayInbox    int `json:"gateway_inbox"`
	GatewayOutbox   int `json:"gateway_outbox"`
}

// SessionDeletePlan is the shared selection result for `--dry-run` and the
// actual deletion. IDs are the exact rows the delete transaction will touch.
type SessionDeletePlan struct {
	TargetConversationID string              `json:"target_conversation_id"`
	TargetSessionID      string              `json:"target_session_id,omitempty"`
	ConversationIDs      []string            `json:"conversation_ids"`
	SessionIDs           []string            `json:"session_ids"`
	SessionKeys          []string            `json:"session_keys"`
	Counts               SessionDeleteCounts `json:"counts"`
}
