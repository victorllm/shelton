package chatrt

import (
	"context"
	"strings"

	"shelton/internal/agent"
	"shelton/internal/app/ops/telemetry"
	"shelton/internal/model"
)

// runTurn runs one agent turn while a subscription renders streaming events.
// The subscription is closed only after RunTurn returns, so events already
// emitted by the turn (including turn.finished) are delivered before output is
// finalized.
func (c *Runtime) runTurn(ctx context.Context, text string) (agent.TurnResult, bool, error) {
	attachments := c.takePendingAttachments()
	if c.events == nil {
		turn, err := c.runner.RunTurn(ctx, agent.TurnInput{
			SessionID: c.sessionID, Text: text, Attachments: attachments,
		})
		c.adoptTurnSession(turn)
		c.scheduleTitle(turn)
		return turn, false, err
	}

	sub := c.events.Subscribe()
	renderer := NewRenderer(c.out, c.errOut)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for event := range sub.Events() {
			renderer.Handle(event)
		}
		renderer.Finish()
	}()

	turn, err := c.runner.RunTurn(ctx, agent.TurnInput{
		SessionID: c.sessionID, Text: text, Attachments: attachments,
	})
	c.adoptTurnSession(turn)
	c.scheduleTitle(turn)
	sub.Close()
	<-done
	return turn, renderer.WroteText(), err
}

// scheduleTitle requests one async automatic title after a successful final
// answer. Failures are handled inside the generator and never affect the turn.
func (c *Runtime) scheduleTitle(turn agent.TurnResult) {
	if c.titles == nil || c.conversationID == "" {
		return
	}
	if turn.Status != agent.TurnStatusCompleted || strings.TrimSpace(turn.Message.Text()) == "" {
		return
	}
	sessionID := turn.SessionID
	if sessionID == "" {
		sessionID = c.sessionID
	}
	c.titles.Schedule(c.conversationID, sessionID, turn.TurnID, c.emitTitleEvent)
}

func (c *Runtime) emitTitleEvent(event model.Event) {
	sink := &auditEventSink{next: c.events, audit: c.audit}
	sink.Emit(context.Background(), event)
}

type auditEventSink struct {
	next  EventSink
	audit *telemetry.AuditSink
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

// adoptTurnSession follows a session segment created by compression, even when
// the turn ended in an error: the old segment is already ended and the child is
// the only session that may receive the next turn.
func (c *Runtime) adoptTurnSession(turn agent.TurnResult) {
	if turn.SessionID != "" && turn.SessionID != c.sessionID {
		c.sessionID = turn.SessionID
	}
}
