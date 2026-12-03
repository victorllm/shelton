package event_test

import (
	"context"
	"testing"
	"time"

	"shelton/internal/agent/event"
	"shelton/internal/model"
)

func testEvent(eventType model.EventType) model.Event {
	return model.Event{
		Type: eventType,
		At:   time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC),
	}
}

func readEvent(t *testing.T, events <-chan model.Event) model.Event {
	t.Helper()
	select {
	case event, ok := <-events:
		if !ok {
			t.Fatal("event channel closed unexpectedly")
		}
		return event
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for event")
		return model.Event{}
	}
}

func TestBusFanoutPreservesPerSubscriberOrder(t *testing.T) {
	bus := event.NewBus(event.Options{Buffer: 8})
	defer bus.Close()
	first := bus.Subscribe()
	defer first.Close()
	second := bus.Subscribe()
	defer second.Close()

	want := []model.EventType{
		model.EventTurnStarted,
		model.EventModelStarted,
		model.EventModelDelta,
		model.EventModelUsage,
		model.EventTurnFinished,
	}
	for _, eventType := range want {
		bus.Emit(context.Background(), testEvent(eventType))
	}

	for _, sub := range []*event.Subscription{first, second} {
		for i, eventType := range want {
			got := readEvent(t, sub.Events())
			if got.Type != eventType {
				t.Fatalf("event %d = %q, want %q", i, got.Type, eventType)
			}
		}
		if dropped := sub.Dropped(); dropped != 0 {
			t.Errorf("dropped = %d, want 0", dropped)
		}
	}
}

func TestBusDropsProgressBeforeCriticalEvents(t *testing.T) {
	bus := event.NewBus(event.Options{Buffer: 1})
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()

	bus.Emit(context.Background(), testEvent(model.EventToolProgress))
	// Buffer is full; this progress event is discarded rather than blocking.
	bus.Emit(context.Background(), testEvent(model.EventToolProgress))
	if dropped := sub.Dropped(); dropped != 1 {
		t.Fatalf("dropped after progress overflow = %d, want 1", dropped)
	}

	// A critical event evicts the oldest progress event to make room.
	bus.Emit(context.Background(), testEvent(model.EventTurnFinished))
	if got := readEvent(t, sub.Events()); got.Type != model.EventTurnFinished {
		t.Fatalf("first delivered event = %q, want turn.finished", got.Type)
	}
	if dropped := sub.Dropped(); dropped != 2 {
		t.Errorf("dropped = %d, want 2", dropped)
	}
}

func TestBusEmitDoesNotBlockOnSlowSubscriber(t *testing.T) {
	bus := event.NewBus(event.Options{Buffer: 1})
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 10_000; i++ {
			bus.Emit(context.Background(), testEvent(model.EventToolProgress))
		}
		bus.Emit(context.Background(), testEvent(model.EventTurnFinished))
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Emit blocked on a slow subscriber")
	}
	if got := readEvent(t, sub.Events()); got.Type != model.EventTurnFinished {
		t.Fatalf("delivered event = %q, want turn.finished", got.Type)
	}
	if sub.Dropped() == 0 {
		t.Error("expected progress events to be dropped")
	}
}

func TestBusCloseDrainsBufferedEvents(t *testing.T) {
	bus := event.NewBus(event.Options{Buffer: 4})
	sub := bus.Subscribe()
	bus.Emit(context.Background(), testEvent(model.EventTurnStarted))
	bus.Emit(context.Background(), testEvent(model.EventTurnFinished))
	bus.Close()

	var got []model.EventType
	for event := range sub.Events() {
		got = append(got, event.Type)
	}
	want := []model.EventType{model.EventTurnStarted, model.EventTurnFinished}
	if len(got) != len(want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("event %d = %q, want %q", i, got[i], want[i])
		}
	}
	bus.Emit(context.Background(), testEvent(model.EventTurnFinished))
	sub.Close() // idempotent after bus close
}

func TestBusSubscribeAfterCloseReturnsClosedChannel(t *testing.T) {
	bus := event.NewBus(event.Options{Buffer: 1})
	bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()
	if _, ok := <-sub.Events(); ok {
		t.Fatal("subscription created after Close delivered an event")
	}
}

func TestBusIgnoresInvalidEvents(t *testing.T) {
	bus := event.NewBus(event.Options{Buffer: 1})
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()

	bus.Emit(context.Background(), model.Event{})
	bus.Emit(context.Background(), model.Event{Type: model.EventModelDelta, Data: []byte("{")})
	bus.Emit(context.Background(), testEvent(model.EventTurnFinished))
	if got := readEvent(t, sub.Events()); got.Type != model.EventTurnFinished {
		t.Fatalf("delivered event = %q, want turn.finished", got.Type)
	}
}

func TestBusConcurrentSubscribers(t *testing.T) {
	bus := event.NewBus(event.Options{Buffer: 16})
	defer bus.Close()

	subs := make([]*event.Subscription, 4)
	for i := range subs {
		subs[i] = bus.Subscribe()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 100; i++ {
			bus.Emit(context.Background(), testEvent(model.EventModelDelta))
		}
	}()

	for _, sub := range subs {
		readEvent(t, sub.Events())
		sub.Close()
	}
	<-done
}

func TestBusSubscriberCount(t *testing.T) {
	bus := event.NewBus(event.Options{Buffer: 1})
	defer bus.Close()
	if got := bus.SubscriberCount(); got != 0 {
		t.Fatalf("SubscriberCount() = %d, want 0", got)
	}
	first := bus.Subscribe()
	second := bus.Subscribe()
	if got := bus.SubscriberCount(); got != 2 {
		t.Fatalf("SubscriberCount() = %d, want 2", got)
	}
	first.Close()
	if got := bus.SubscriberCount(); got != 1 {
		t.Fatalf("SubscriberCount() after Close = %d, want 1", got)
	}
	second.Close()
	second.Close()
	if got := bus.SubscriberCount(); got != 0 {
		t.Fatalf("SubscriberCount() after double Close = %d, want 0", got)
	}
}
