package provider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"shelton/internal/model"
)

func TestIdleReaderTimesOut(t *testing.T) {
	reader, writer := io.Pipe()
	defer writer.Close()
	idle := NewIdleReader(reader, 20*time.Millisecond)
	defer idle.Close()

	_, err := idle.Read(make([]byte, 16))
	if !errors.Is(err, ErrStreamIdle) {
		t.Fatalf("Read error = %v, want ErrStreamIdle", err)
	}
}

func TestIdleReaderResetsOnData(t *testing.T) {
	reader, writer := io.Pipe()
	idle := NewIdleReader(reader, 60*time.Millisecond)
	defer idle.Close()

	done := make(chan error, 1)
	go func() {
		buf := make([]byte, 16)
		for i := 0; i < 3; i++ {
			if _, err := idle.Read(buf); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for i := 0; i < 3; i++ {
		time.Sleep(15 * time.Millisecond)
		_, _ = writer.Write([]byte("x"))
	}
	_ = writer.Close()
	if err := <-done; err != nil {
		t.Fatalf("Read: %v", err)
	}
}

func TestRetryAfterParsing(t *testing.T) {
	header := http.Header{}
	if got := RetryAfter(header); got != 0 {
		t.Fatalf("empty header = %v", got)
	}
	header.Set("Retry-After", "2")
	if got := RetryAfter(header); got != 2*time.Second {
		t.Fatalf("seconds = %v", got)
	}
	header.Set("Retry-After", "invalid")
	if got := RetryAfter(header); got != 0 {
		t.Fatalf("invalid = %v", got)
	}
	header.Set("Retry-After", time.Now().Add(2*time.Second).UTC().Format(http.TimeFormat))
	if got := RetryAfter(header); got <= 0 || got > 3*time.Second {
		t.Fatalf("date = %v", got)
	}
}

type retryFakeProvider struct {
	name  string
	mu    sync.Mutex
	calls int
	first func() (<-chan Event, error)
	next  func() (<-chan Event, error)
}

func (p *retryFakeProvider) Name() string { return p.name }

func (p *retryFakeProvider) Stream(context.Context, Request) (<-chan Event, error) {
	p.mu.Lock()
	p.calls++
	call := p.calls
	p.mu.Unlock()
	if call == 1 {
		return p.first()
	}
	return p.next()
}

func (p *retryFakeProvider) Calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func streamEvents(events ...Event) <-chan Event {
	ch := make(chan Event, len(events))
	for _, event := range events {
		ch <- event
	}
	close(ch)
	return ch
}

func TestRetryProviderRetriesBeforeVisibleOutput(t *testing.T) {
	inner := &retryFakeProvider{
		name: "retry",
		first: func() (<-chan Event, error) {
			return streamEvents(
				Event{Type: EventStarted},
				Event{Type: EventError, Err: &model.Error{Code: model.CodeTimeout, Retryable: true}},
			), nil
		},
		next: func() (<-chan Event, error) {
			message := model.AssistantMessage("ok")
			return streamEvents(
				Event{Type: EventStarted},
				Event{Type: EventTextDelta, Text: "ok"},
				Event{Type: EventCompleted, Message: &message},
			), nil
		},
	}
	wrapped, err := NewRetryProvider(inner, RetryOptions{
		MaxAttempts: 2, InitialBackoff: time.Millisecond, MaxBackoff: 2 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewRetryProvider: %v", err)
	}
	stream, err := wrapped.Stream(context.Background(), Request{Model: "m", Messages: []model.Message{model.UserMessage("hi")}})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	response, err := Collect(context.Background(), stream)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if response.Message.Text() != "ok" || inner.Calls() != 2 {
		t.Fatalf("response = %q calls = %d", response.Message.Text(), inner.Calls())
	}
}

func TestRetryProviderDoesNotRetryAfterVisibleOutput(t *testing.T) {
	inner := &retryFakeProvider{
		name: "retry",
		first: func() (<-chan Event, error) {
			return streamEvents(
				Event{Type: EventTextDelta, Text: "partial"},
				Event{Type: EventError, Err: &model.Error{Code: model.CodeTimeout, Retryable: true}},
			), nil
		},
		next: func() (<-chan Event, error) {
			message := model.AssistantMessage("unexpected")
			return streamEvents(Event{Type: EventCompleted, Message: &message}), nil
		},
	}
	wrapped, err := NewRetryProvider(inner, RetryOptions{
		MaxAttempts: 3, InitialBackoff: time.Millisecond, MaxBackoff: 2 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewRetryProvider: %v", err)
	}
	stream, err := wrapped.Stream(context.Background(), Request{Model: "m", Messages: []model.Message{model.UserMessage("hi")}})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	_, err = Collect(context.Background(), stream)
	if !model.IsCode(err, model.CodeTimeout) {
		t.Fatalf("Collect error = %v, want timeout", err)
	}
	if inner.Calls() != 1 {
		t.Fatalf("calls = %d, want 1", inner.Calls())
	}
}

func TestRetryProviderDoesNotRetryNonRetryableErrors(t *testing.T) {
	inner := &retryFakeProvider{
		name: "retry",
		first: func() (<-chan Event, error) {
			return nil, &model.Error{Code: model.CodeUnauthorized}
		},
		next: func() (<-chan Event, error) {
			message := model.AssistantMessage("unexpected")
			return streamEvents(Event{Type: EventCompleted, Message: &message}), nil
		},
	}
	wrapped, err := NewRetryProvider(inner, RetryOptions{
		MaxAttempts: 3, InitialBackoff: time.Millisecond, MaxBackoff: 2 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewRetryProvider: %v", err)
	}
	stream, err := wrapped.Stream(context.Background(), Request{Model: "m", Messages: []model.Message{model.UserMessage("hi")}})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	_, err = Collect(context.Background(), stream)
	if !model.IsCode(err, model.CodeUnauthorized) {
		t.Fatalf("Collect error = %v, want unauthorized", err)
	}
	if inner.Calls() != 1 {
		t.Fatalf("calls = %d, want 1", inner.Calls())
	}
}

func TestRetryProviderDisabledReturnsInner(t *testing.T) {
	inner := &retryFakeProvider{name: "retry"}
	wrapped, err := NewRetryProvider(inner, RetryOptions{MaxAttempts: 1})
	if err != nil {
		t.Fatalf("NewRetryProvider: %v", err)
	}
	if wrapped != inner {
		t.Fatal("MaxAttempts=1 should return the inner provider")
	}
}
