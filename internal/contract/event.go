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

// Event is the public/cross-entry event envelope. It carries only the stable
// public session id; internal segment/conversation identity is represented by
// InternalEvent for runtime/gateway delivery adapters.
type Event struct {
	Seq        uint64
	Type       string
	ID         string
	SessionKey string
	TurnID     string
	ToolCallID string
	ToolName   string
	ApprovalID string
	Text       string
	Status     string
	Data       []byte
	Usage      *model.Usage
	Error      *model.Error
	CreatedAt  time.Time
}

// InternalEvent adds runtime delivery identity to a public Event. It must not
// be serialized to public SSE/ACP surfaces.
type InternalEvent struct {
	Event
	SegmentID      string
	ConversationID string
}

// ModelEventStream is the raw in-process session event shape used by the
// runtime and its legacy adapters. Public adapters convert it to EventStream.
type ModelEventStream interface {
	Events() <-chan model.Event
	Close()
}

// EventStream is the public event stream contract.
type EventStream interface {
	Events() <-chan Event
	Close()
	Err() error
}

// InternalEventStream is used by internal delivery adapters (for example the
// durable gateway outbox) that need the segment id for history reads.
type InternalEventStream interface {
	Events() <-chan InternalEvent
	Close()
	Err() error
}
