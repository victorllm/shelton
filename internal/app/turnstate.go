package app

import (
	"context"
	"log/slog"
	"shelton/internal/app/kernel"
	"time"

	"shelton/internal/model"
	"shelton/internal/observability"
)

// turnMarkerTimeout bounds the two small state_meta writes per turn. They are
// synchronous so a crash cannot outrun the "turn started" marker.
const turnMarkerTimeout = 2 * time.Second

// turnStateStore is the persistence needed to make crash recovery aware of
// in-flight turns. Implemented by the SQLite store.
type turnStateStore interface {
	MarkTurnRunning(ctx context.Context, turnID, sessionID string) error
	ClearTurnRunning(ctx context.Context, turnID string) error
}

type eventEmitter interface {
	Emit(ctx context.Context, event model.Event)
}

// turnStateSink records turn.start/finish markers before forwarding events to
// the UI bus. A failed marker write is logged but never fails the turn; a
// stale marker only causes a conservative "interrupted" status next startup.
type turnStateSink struct {
	next   eventEmitter
	store  turnStateStore
	logger *slog.Logger
	// turns is optional; the resident Runtime uses it to count terminal turn
	// states for /local/metrics.
	turns *kernel.TurnCounters
}

func (s *turnStateSink) Emit(ctx context.Context, event model.Event) {
	switch event.Type {
	case model.EventTurnStarted:
		if event.TurnID != "" && event.SessionID != "" {
			s.write(event, true)
		}
	case model.EventTurnFinished:
		if event.TurnID != "" {
			s.write(event, false)
		}
		s.turns.Observe(event.Status)
	}
	if s.next != nil {
		s.next.Emit(ctx, event)
	}
}

func (s *turnStateSink) write(event model.Event, mark bool) {
	if s.store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), turnMarkerTimeout)
	defer cancel()
	var err error
	if mark {
		err = s.store.MarkTurnRunning(ctx, event.TurnID, event.SessionID)
	} else {
		err = s.store.ClearTurnRunning(ctx, event.TurnID)
	}
	if err == nil || s.logger == nil {
		return
	}
	s.logger.Warn("record turn state",
		observability.Component("app.turnstate"),
		observability.SessionID(event.SessionID),
		observability.TurnID(event.TurnID),
		observability.Err(err))
}
