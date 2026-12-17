package kernel

import (
	"context"

	agentevent "shelton/internal/agent/event"
	"shelton/internal/model"
)

// SessionEventSink forwards runner events to the session bus and invokes
// observation hooks before publishing. It owns no persistence state.
type SessionEventSink struct {
	Bus     *agentevent.Bus
	Stamp   func(*model.Event)
	Observe func(string)
	OnEvent func(model.Event)
}

func (s *SessionEventSink) Emit(ctx context.Context, event model.Event) {
	if s == nil {
		return
	}
	if s.Stamp != nil {
		s.Stamp(&event)
	}
	if s.Observe != nil && event.SessionID != "" {
		s.Observe(event.SessionID)
	}
	if s.OnEvent != nil {
		s.OnEvent(event)
	}
	if s.Bus != nil {
		s.Bus.Emit(ctx, event)
	}
}
