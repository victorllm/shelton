package model

import (
	"fmt"
	"strings"
	"time"
)

// SessionQueueState is the durable lifecycle of one locally queued user
// message. Only queued rows are replayed after a restart.
type SessionQueueState string

const (
	SessionQueueQueued      SessionQueueState = "queued"
	SessionQueueDispatched  SessionQueueState = "dispatched"
	SessionQueueCompleted   SessionQueueState = "completed"
	SessionQueueCanceled    SessionQueueState = "canceled"
	SessionQueueInterrupted SessionQueueState = "interrupted"
	SessionQueueFailed      SessionQueueState = "failed"
)

// Valid reports whether the state is known.
func (s SessionQueueState) Valid() bool {
	switch s {
	case SessionQueueQueued, SessionQueueDispatched, SessionQueueCompleted,
		SessionQueueCanceled, SessionQueueInterrupted, SessionQueueFailed:
		return true
	default:
		return false
	}
}

// Terminal reports whether the state is final.
func (s SessionQueueState) Terminal() bool {
	switch s {
	case SessionQueueCompleted, SessionQueueCanceled, SessionQueueInterrupted, SessionQueueFailed:
		return true
	default:
		return false
	}
}

// SessionQueueMessage is one durable local actor queue row.
type SessionQueueMessage struct {
	ID             string
	SessionKey     string
	ConversationID string
	Text           string
	Attachments    []ContentPart
	Source         string
	State          SessionQueueState
	Priority       int
	CreatedAt      time.Time
	DispatchedAt   *time.Time
	CompletedAt    *time.Time
	Attempts       int
	ErrorCode      string
	ErrorSummary   string
}

// Validate checks queue row invariants. Attachments use the same content-part
// rules as messages and normally carry an opaque attachment reference.
func (m SessionQueueMessage) Validate() error {
	if strings.TrimSpace(m.ID) == "" {
		return NewError(CodeInvalidInput, "session_queue.validate", "id is empty")
	}
	if strings.TrimSpace(m.SessionKey) == "" {
		return NewError(CodeInvalidInput, "session_queue.validate", "session key is empty")
	}
	if strings.TrimSpace(m.ConversationID) == "" {
		return NewError(CodeInvalidInput, "session_queue.validate", "conversation id is empty")
	}
	if strings.TrimSpace(m.Text) == "" && len(m.Attachments) == 0 {
		return NewError(CodeInvalidInput, "session_queue.validate", "text and attachments are empty")
	}
	if !m.State.Valid() {
		return NewError(CodeInvalidInput, "session_queue.validate",
			fmt.Sprintf("invalid state %q", m.State))
	}
	if m.Priority < 0 || m.Priority > 100 {
		return NewError(CodeInvalidInput, "session_queue.validate", "priority must be between 0 and 100")
	}
	if m.CreatedAt.IsZero() {
		return NewError(CodeInvalidInput, "session_queue.validate", "created_at is empty")
	}
	for index, part := range m.Attachments {
		if err := part.Validate(); err != nil {
			return WrapErrorf(CodeInvalidInput, "session_queue.validate", err,
				"attachment %d", index+1)
		}
	}
	return nil
}
