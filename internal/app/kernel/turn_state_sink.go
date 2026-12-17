package kernel

import (
	"context"
	"log/slog"
	"time"

	"shelton/internal/model"
	"shelton/internal/observability"
)

const turnMarkerTimeout = 2 * time.Second

// TurnStateStore persists turn start/clear markers for crash recovery.
type TurnStateStore interface {
	MarkTurnRunning(ctx context.Context, turnID, sessionID string) error
	ClearTurnRunning(ctx context.Context, turnID string) error
}

// EventEmitter forwards events to a UI/session bus.
type EventEmitter interface {
	Emit(ctx context.Context, event model.Event)
}

// TurnStateSink records turn markers before forwarding events to the UI bus.
type TurnStateSink struct {
	Next   EventEmitter
	Store  TurnStateStore
	Logger *slog.Logger
	Turns  *TurnCounters
}

func (s *TurnStateSink) Emit(ctx context.Context, event model.Event) {
	switch event.Type {
	case model.EventTurnStarted:
		if event.TurnID != "" && event.SessionID != "" {
			s.write(event, true)
		}
	case model.EventTurnFinished:
		if event.TurnID != "" {
			s.write(event, false)
		}
		if s != nil && s.Turns != nil {
			s.Turns.Observe(event.Status)
		}
	}
	if s != nil && s.Next != nil {
		s.Next.Emit(ctx, event)
	}
}

func (s *TurnStateSink) write(event model.Event, mark bool) {
	if s == nil || s.Store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), turnMarkerTimeout)
	defer cancel()
	var err error
	if mark {
		err = s.Store.MarkTurnRunning(ctx, event.TurnID, event.SessionID)
	} else {
		err = s.Store.ClearTurnRunning(ctx, event.TurnID)
	}
	if err == nil || s.Logger == nil {
		return
	}
	s.Logger.Warn("record turn state",
		observability.Component("app.turnstate"),
		observability.SessionID(event.SessionID),
		observability.TurnID(event.TurnID),
		observability.Err(err))
}
