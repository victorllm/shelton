package kernel

import (
	"sync"

	"shelton/internal/contract"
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
