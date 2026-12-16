package app

import (
	"context"
	"encoding/json"
	"sync"

	"shelton/internal/contract"
	"shelton/internal/model"
)

type eventSource interface {
	Events() <-chan model.Event
	Close()
}

type internalEventStream struct {
	inner   eventSource
	out     chan contract.InternalEvent
	done    chan struct{}
	closeCh chan struct{}
	once    sync.Once
	errMu   sync.Mutex
	err     error
	resolve func(model.Event) string
}

func newInternalEventStream(inner eventSource, resolve func(model.Event) string) *internalEventStream {
	stream := &internalEventStream{inner: inner, out: make(chan contract.InternalEvent, 64),
		done: make(chan struct{}), closeCh: make(chan struct{}), resolve: resolve}
	go stream.copy()
	return stream
}

func (r *Runtime) contractSubscribeInternal(ctx context.Context, key string,
	resolve func(model.Event) string,
) (contract.InternalEventStream, error) {
	stream, err := r.Subscribe(ctx, key)
	if err != nil {
		return nil, err
	}
	return newInternalEventStream(stream, resolve), nil
}

func (s *internalEventStream) copy() {
	defer close(s.out)
	defer close(s.done)
	cache := make(map[string]string)
	for event := range s.inner.Events() {
		converted := convertInternalEvent(event)
		if converted.ID == "" && event.StableSessionID != "" {
			converted.ID = event.StableSessionID
		}
		if converted.ID == "" && s.resolve != nil && (event.SessionID != "" || event.ConversationID != "") {
			cacheKey := event.SessionID + "\x00" + event.ConversationID
			if id, ok := cache[cacheKey]; ok {
				converted.ID = id
			} else if id := s.resolve(event); id != "" {
				cache[cacheKey] = id
				converted.ID = id
			}
		}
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
			ID:   event.StableSessionID,
			Type: string(event.Type), TurnID: event.TurnID,
			ToolCallID: event.ToolCallID, ToolName: event.ToolName, Text: event.Text,
			Status: event.Status, Data: append([]byte(nil), event.Data...),
			Usage: event.Usage, Error: event.Error, CreatedAt: event.At,
		},
		SegmentID:      event.SessionID,
		ConversationID: event.ConversationID,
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
