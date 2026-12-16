package model

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// TurnDeliveryState is the durable lifecycle of one external reply delivery.
// The record is created before the inbound item is acknowledged as handled and
// survives process restarts independently of the in-memory session event bus.
type TurnDeliveryState string

const (
	TurnDeliveryAccepted     TurnDeliveryState = "accepted"
	TurnDeliveryRunning      TurnDeliveryState = "running"
	TurnDeliveryResultReady  TurnDeliveryState = "result_ready"
	TurnDeliveryOutboxQueued TurnDeliveryState = "outbox_queued"
	TurnDeliveryDelivered    TurnDeliveryState = "delivered"
	TurnDeliveryFailed       TurnDeliveryState = "failed"
	TurnDeliveryCanceled     TurnDeliveryState = "canceled"
)

// Valid reports whether the state is known.
func (s TurnDeliveryState) Valid() bool {
	switch s {
	case TurnDeliveryAccepted, TurnDeliveryRunning, TurnDeliveryResultReady,
		TurnDeliveryOutboxQueued, TurnDeliveryDelivered, TurnDeliveryFailed,
		TurnDeliveryCanceled:
		return true
	default:
		return false
	}
}

// Terminal reports whether no further transition is allowed.
func (s TurnDeliveryState) Terminal() bool {
	switch s {
	case TurnDeliveryDelivered, TurnDeliveryFailed, TurnDeliveryCanceled:
		return true
	default:
		return false
	}
}

// CanTransition reports whether a delivery may move from one state to another.
func CanTransitionTurnDelivery(from, to TurnDeliveryState) bool {
	switch from {
	case TurnDeliveryAccepted:
		return to == TurnDeliveryRunning || to == TurnDeliveryFailed || to == TurnDeliveryCanceled
	case TurnDeliveryRunning:
		return to == TurnDeliveryResultReady || to == TurnDeliveryFailed || to == TurnDeliveryCanceled
	case TurnDeliveryResultReady:
		return to == TurnDeliveryOutboxQueued || to == TurnDeliveryFailed || to == TurnDeliveryCanceled
	case TurnDeliveryOutboxQueued:
		return to == TurnDeliveryDelivered || to == TurnDeliveryFailed
	case TurnDeliveryDelivered, TurnDeliveryFailed, TurnDeliveryCanceled:
		return false
	default:
		return false
	}
}

// TurnDeliveryTarget carries the opaque channel routing data needed to build
// an outbound envelope. It is stored as JSON so the store does not depend on
// the gateway package.
type TurnDeliveryTarget struct {
	Channel     string `json:"channel,omitempty"`
	Account     string `json:"account,omitempty"`
	Peer        string `json:"peer,omitempty"`
	Thread      string `json:"thread,omitempty"`
	ReplyTo     string `json:"reply_to,omitempty"`
	PrincipalID string `json:"principal_id,omitempty"`
	BindingID   string `json:"binding_id,omitempty"`
}

// TurnDelivery is one durable correlation between an external inbound
// message, a session turn and the eventual outbound reply.
type TurnDelivery struct {
	ID               string
	QueueMessageID   string
	SessionKey       string
	ConversationID   string
	OutboxID         string
	Target           TurnDeliveryTarget
	State            TurnDeliveryState
	TerminalStatus   string
	ResultMessageIDs []string
	ErrorCode        string
	ErrorSummary     string
	Attempts         int
	LeaseOwner       string
	LeaseUntil       *time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
	DispatchedAt     *time.Time
	ResultAt         *time.Time
	OutboxAt         *time.Time
	DeliveredAt      *time.Time
}

// TurnDeliveryUpdate contains optional fields applied by a state transition.
type TurnDeliveryUpdate struct {
	OutboxID         string
	TerminalStatus   string
	ResultMessageIDs []string
	ErrorCode        string
	ErrorSummary     string
	LeaseOwner       string
	LeaseUntil       *time.Time
	IncrementAttempt bool
}

// Validate checks the base delivery invariants.
func (d TurnDelivery) Validate() error {
	if strings.TrimSpace(d.ID) == "" {
		return NewError(CodeInvalidInput, "turn_delivery.validate", "id is empty")
	}
	if strings.TrimSpace(d.QueueMessageID) == "" {
		return NewError(CodeInvalidInput, "turn_delivery.validate", "queue message id is empty")
	}
	if strings.TrimSpace(d.SessionKey) == "" {
		return NewError(CodeInvalidInput, "turn_delivery.validate", "session key is empty")
	}
	if d.State == "" {
		d.State = TurnDeliveryAccepted
	}
	if !d.State.Valid() {
		return NewError(CodeInvalidInput, "turn_delivery.validate",
			fmt.Sprintf("invalid state %q", d.State))
	}
	if d.CreatedAt.IsZero() {
		return NewError(CodeInvalidInput, "turn_delivery.validate", "created_at is empty")
	}
	if len(d.ErrorSummary) > 500 {
		return NewError(CodeInvalidInput, "turn_delivery.validate", "error summary exceeds 500 characters")
	}
	return nil
}

// MarshalTarget encodes the routing target for persistence.
func (d TurnDelivery) MarshalTarget() (string, error) {
	raw, err := json.Marshal(d.Target)
	if err != nil {
		return "", WrapError(CodeInternal, "turn_delivery.target", err)
	}
	return string(raw), nil
}

// MarshalResultMessageIDs encodes the delivered message identifiers.
func (d TurnDelivery) MarshalResultMessageIDs() (string, error) {
	if len(d.ResultMessageIDs) == 0 {
		return "[]", nil
	}
	raw, err := json.Marshal(d.ResultMessageIDs)
	if err != nil {
		return "", WrapError(CodeInternal, "turn_delivery.result_messages", err)
	}
	return string(raw), nil
}
