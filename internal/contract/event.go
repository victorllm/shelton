package contract

import (
	"time"

	"shelton/internal/model"
)

const (
	EventSessionStarted    = "session.started"
	EventTurnStarted       = "turn.started"
	EventModelDelta        = "model.delta"
	EventToolStarted       = "tool.started"
	EventToolFinished      = "tool.finished"
	EventApprovalRequested = "approval.requested"
	EventApprovalResolved  = "approval.resolved"
	EventContextCompressed = "context.compressed"
	EventTurnFinished      = "turn.finished"
	EventSessionError      = "session.error"
)

type Event struct {
	Seq  uint64
	Type string
	// ID is the stable public session id derived from the event's conversation.
	// SessionID remains the internal segment id used by gateway delivery.
	ID             string
	SessionID      string
	SessionKey     string
	ConversationID string
	TurnID         string
	ToolCallID     string
	ToolName       string
	ApprovalID     string
	Text           string
	Status         string
	Data           []byte
	Usage          *model.Usage
	Error          *model.Error
	CreatedAt      time.Time
}

// EventStream is the internal event contract. Adapters map it to SSE, ACP
// session/update or channel delivery without owning session semantics.
type EventStream interface {
	Events() <-chan Event
	Close()
	Err() error
}
