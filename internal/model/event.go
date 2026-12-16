package model

import (
	"encoding/json"
	"fmt"
	"time"
)

// EventType names an agent/runtime event emitted to frontends and observers.
type EventType string

const (
	EventTurnStarted       EventType = "turn.started"
	EventModelStarted      EventType = "model.started"
	EventModelDelta        EventType = "model.delta"
	EventModelReasoning    EventType = "model.reasoning"
	EventModelUsage        EventType = "model.usage"
	EventToolStarted       EventType = "tool.started"
	EventToolProgress      EventType = "tool.progress"
	EventToolFinished      EventType = "tool.finished"
	EventApprovalRequested EventType = "approval.requested"
	EventApprovalResolved  EventType = "approval.resolved"
	EventContextCompressed EventType = "context.compressed"
	EventBudgetWarning     EventType = "budget.warning"
	EventBudgetExceeded    EventType = "budget.exceeded"
	EventBudgetCostUnknown EventType = "budget.cost_unknown"
	EventTurnFinished      EventType = "turn.finished"
	EventSessionError      EventType = "session.error"
)

// Event is the normalized in-process event payload. Extra structured data uses
// Data so the common fields remain stable for logging and SSE.
type Event struct {
	Type            EventType       `json:"type"`
	At              time.Time       `json:"at"`
	SessionID       string          `json:"session_id,omitempty"`
	StableSessionID string          `json:"-"`
	ConversationID  string          `json:"conversation_id,omitempty"`
	TurnID          string          `json:"turn_id,omitempty"`
	ToolCallID      string          `json:"tool_call_id,omitempty"`
	ToolName        string          `json:"tool_name,omitempty"`
	Text            string          `json:"text,omitempty"`
	Status          string          `json:"status,omitempty"`
	Usage           *Usage          `json:"usage,omitempty"`
	Error           *Error          `json:"error,omitempty"`
	Data            json.RawMessage `json:"data,omitempty"`
}

// Validate checks the event envelope.
func (e Event) Validate() error {
	if e.Type == "" {
		return NewError(CodeInvalidInput, "event.validate", "event type is empty")
	}
	if len(e.Data) > 0 && !json.Valid(e.Data) {
		return NewError(CodeInvalidInput, "event.validate", fmt.Sprintf("event %s data is invalid JSON", e.Type))
	}
	return nil
}
