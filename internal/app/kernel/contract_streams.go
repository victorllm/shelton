package kernel

import (
	"context"
	"encoding/json"
	"sync"

	"shelton/internal/contract"
	"shelton/internal/model"
)

// PublicEventStream drops internal segment/conversation identity.
type PublicEventStream struct {
	inner contract.InternalEventStream
	out   chan contract.Event
	done  chan struct{}
	once  sync.Once
}

func NewPublicEventStream(inner contract.InternalEventStream) *PublicEventStream {
	s := &PublicEventStream{inner: inner, out: make(chan contract.Event, 64), done: make(chan struct{})}
	go func() {
		defer close(s.out)
		defer close(s.done)
		for event := range inner.Events() {
			s.out <- event.Event
		}
	}()
	return s
}
func (s *PublicEventStream) Events() <-chan contract.Event { return s.out }
func (s *PublicEventStream) Err() error                    { return s.inner.Err() }
func (s *PublicEventStream) Close() {
	s.once.Do(func() {
		s.inner.Close()
		<-s.done
	})
}

// EventSource is the internal raw event stream shape produced by a session bus.
type EventSource interface {
	Events() <-chan model.Event
	Close()
}

type internalEventStream struct {
	inner   EventSource
	out     chan contract.InternalEvent
	done    chan struct{}
	closeCh chan struct{}
	once    sync.Once
	errMu   sync.Mutex
	err     error
}

// NewInternalEventStream adapts a raw session event stream to contract events
// with internal segment identity preserved for trusted delivery adapters.
func NewInternalEventStream(inner EventSource) contract.InternalEventStream {
	return newInternalEventStream(inner)
}

func newInternalEventStream(inner EventSource) *internalEventStream {
	stream := &internalEventStream{inner: inner, out: make(chan contract.InternalEvent, 64),
		done: make(chan struct{}), closeCh: make(chan struct{})}
	go stream.copy()
	return stream
}

func (s *internalEventStream) copy() {
	defer close(s.out)
	defer close(s.done)
	for event := range s.inner.Events() {
		converted := convertInternalEvent(event)
		select {
		case s.out <- converted:
		case <-s.closeCh:
			s.errMu.Lock()
			s.err = context.Canceled
			s.errMu.Unlock()
			return
		}
	}
}

func (s *internalEventStream) Events() <-chan contract.InternalEvent { return s.out }
func (s *internalEventStream) Err() error {
	s.errMu.Lock()
	defer s.errMu.Unlock()
	return s.err
}
func (s *internalEventStream) Close() {
	s.once.Do(func() {
		close(s.closeCh)
		s.inner.Close()
		<-s.done
	})
}

func convertInternalEvent(event model.Event) contract.InternalEvent {
	out := contract.InternalEvent{
		Event: contract.Event{
			ID: event.StableSessionID, Type: string(event.Type), TurnID: event.TurnID,
			ToolCallID: event.ToolCallID, ToolName: event.ToolName, Text: event.Text,
			Status: event.Status, Data: append([]byte(nil), event.Data...),
			Usage: event.Usage, Error: event.Error, CreatedAt: event.At,
		},
		SegmentID: event.SessionID, ConversationID: event.ConversationID,
	}
	if len(event.Data) > 0 {
		var payload struct {
			ApprovalID string `json:"approval_id"`
		}
		_ = json.Unmarshal(event.Data, &payload)
		out.ApprovalID = payload.ApprovalID
	}
	return out
}
