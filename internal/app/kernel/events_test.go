package kernel

import (
	"context"
	"testing"

	agentevent "shelton/internal/agent/event"
	"shelton/internal/model"
)

func TestSessionEventSinkStampsAndForwards(t *testing.T) {
	bus := agentevent.NewBus(agentevent.Options{Buffer: 4})
	sub := bus.Subscribe()
	defer sub.Close()
	observed := ""
	onEvent := 0
	sink := &SessionEventSink{
		Bus:     bus,
		Stamp:   func(event *model.Event) { event.StableSessionID = "stable-1" },
		Observe: func(sessionID string) { observed = sessionID },
		OnEvent: func(model.Event) { onEvent++ },
	}
	sink.Emit(context.Background(), model.Event{Type: model.EventTurnStarted, SessionID: "s1", TurnID: "t1"})
	event := <-sub.Events()
	if event.StableSessionID != "stable-1" || observed != "s1" || onEvent != 1 {
		t.Fatalf("event=%+v observed=%q onEvent=%d", event, observed, onEvent)
	}
}

func TestApprovalEventRouterRoutesRequests(t *testing.T) {
	bus := agentevent.NewBus(agentevent.Options{Buffer: 4})
	sub := bus.Subscribe()
	defer sub.Close()
	router := NewApprovalEventRouter(nil)
	router.Register("s1", bus)
	router.Emit(context.Background(), model.Event{
		Type: model.EventApprovalRequested, SessionID: "s1",
		Data: []byte(`{"approval_id":"ap-1"}`),
	})
	if event := <-sub.Events(); event.Type != model.EventApprovalRequested {
		t.Fatalf("routed event = %+v", event)
	}
}
