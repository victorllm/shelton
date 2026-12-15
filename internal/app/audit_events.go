package app

import (
	"context"

	"shelton/internal/model"
)

// auditEventSink forwards events to the normal fan-out and mirrors the
// auditable subset to the JSONL log. Forwarding happens first so a slow disk
// cannot delay a frontend update.
type auditEventSink struct {
	next  EventSink
	audit *auditSink
}

type EventSink interface {
	Emit(ctx context.Context, event model.Event)
}

func (s *auditEventSink) Emit(ctx context.Context, event model.Event) {
	if s == nil {
		return
	}
	if s.next != nil {
		s.next.Emit(ctx, event)
	}
	if s.audit == nil {
		return
	}
	switch event.Type {
	case model.EventTurnStarted, model.EventTurnFinished,
		model.EventContextCompressed, model.EventBudgetWarning,
		model.EventBudgetExceeded, model.EventBudgetCostUnknown,
		model.EventSessionError:
		s.audit.RecordEvent(event)
	case model.EventApprovalRequested:
		s.audit.RecordApprovalRequest(ctx, event)
	}
}
