package event

import (
	"context"
	"sync"
	"sync/atomic"

	"shelton/internal/model"
)

// DefaultBuffer is the default per-subscriber event buffer.
const DefaultBuffer = 64

// Options configures a Bus. A zero or negative Buffer selects DefaultBuffer.
type Options struct {
	Buffer int
}

// Bus fans normalized agent events out to in-process subscribers.
//
// Emit never blocks. When a subscriber's buffer is full, non-critical progress
// events are dropped. Critical events (turn boundaries, model text, usage and
// errors) evict the oldest buffered event to make room, so a slow consumer
// cannot stall the agent. Dropped counts every lost event.
type Bus struct {
	mu     sync.Mutex
	buffer int
	nextID uint64
	closed bool
	subs   map[uint64]*Subscription
}

// NewBus creates an open Bus.
func NewBus(options Options) *Bus {
	buffer := options.Buffer
	if buffer <= 0 {
		buffer = DefaultBuffer
	}
	return &Bus{
		buffer: buffer,
		subs:   make(map[uint64]*Subscription),
	}
}

// Subscribe registers a new subscriber. Callers must Close the subscription
// when they stop consuming. A subscription created after the bus is closed is
// returned already closed.
func (b *Bus) Subscribe() *Subscription {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.nextID++
	sub := &Subscription{
		bus:    b,
		id:     b.nextID,
		events: make(chan model.Event, b.buffer),
	}
	if b.closed {
		sub.closed = true
		close(sub.events)
		return sub
	}
	b.subs[sub.id] = sub
	return sub
}

// Emit publishes one event to every current subscriber. The context is part
// of the EventSink contract but does not gate delivery: terminal events must
// remain observable after a turn is canceled. Invalid events are ignored.
func (b *Bus) Emit(_ context.Context, event model.Event) {
	if err := event.Validate(); err != nil {
		return
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	subs := make([]*Subscription, 0, len(b.subs))
	for _, sub := range b.subs {
		subs = append(subs, sub)
	}
	b.mu.Unlock()

	for _, sub := range subs {
		sub.enqueue(event)
	}
}

// SubscriberCount reports the number of live subscriptions. The runtime uses
// it to keep a session actor resident while an attach/Web/SSE client is
// connected.
func (b *Bus) SubscriberCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.subs)
}

// Close closes all subscriptions and rejects future events. Buffered events
// remain readable until subscribers drain their channels.
func (b *Bus) Close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	subs := make([]*Subscription, 0, len(b.subs))
	for _, sub := range b.subs {
		subs = append(subs, sub)
	}
	b.subs = make(map[uint64]*Subscription)
	b.mu.Unlock()

	for _, sub := range subs {
		sub.Close()
	}
}

// Subscription is one bounded event stream.
type Subscription struct {
	bus    *Bus
	id     uint64
	events chan model.Event

	mu      sync.Mutex
	closed  bool
	dropped atomic.Uint64
}

// Events returns the receive side of the subscription. The channel is closed
// by Close, after previously buffered events have been delivered.
func (s *Subscription) Events() <-chan model.Event { return s.events }

// Dropped reports the number of events discarded for this subscriber because
// its buffer was full.
func (s *Subscription) Dropped() uint64 { return s.dropped.Load() }

// Close unsubscribes and closes the event channel. Close is idempotent.
func (s *Subscription) Close() {
	if s.bus != nil {
		s.bus.mu.Lock()
		if s.bus.subs[s.id] == s {
			delete(s.bus.subs, s.id)
		}
		s.bus.mu.Unlock()
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	close(s.events)
}

func (s *Subscription) enqueue(event model.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}

	select {
	case s.events <- event:
		return
	default:
	}

	if droppable(event.Type) {
		s.dropped.Add(1)
		return
	}

	// Critical event: make room by discarding the oldest buffered event. The
	// subscriber may have consumed it concurrently; the final non-blocking
	// send still succeeds because the buffer has capacity.
	select {
	case <-s.events:
		s.dropped.Add(1)
	default:
	}
	select {
	case s.events <- event:
	default:
		s.dropped.Add(1)
	}
}

// droppable identifies progress that a slow frontend can miss without losing
// the turn's authoritative result. Model text is not droppable because it is
// the user-visible answer.
func droppable(eventType model.EventType) bool {
	switch eventType {
	case model.EventModelReasoning, model.EventToolProgress:
		return true
	default:
		return false
	}
}
