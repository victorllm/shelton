package kernel

import (
	"context"
	"testing"

	agentevent "shelton/internal/agent/event"
	"shelton/internal/model"
)

func TestSessionEventSinkNilBusAndHooks(t *testing.T) {
	bus := agentevent.NewBus(agentevent.Options{Buffer: 2})
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()
	sink := &SessionEventSink{Bus: bus, Observe: func(string) {}}
	sink.Emit(context.Background(), model.Event{Type: model.EventTurnFinished, SessionID: "s", Status: "completed"})
	if event := <-sub.Events(); event.Type != model.EventTurnFinished {
		t.Fatalf("event = %+v", event)
	}
	var nilSink *SessionEventSink
	nilSink.Emit(context.Background(), model.Event{})
}
