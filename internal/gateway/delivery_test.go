package gateway

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"
)

type fakeDeliveryAdapter struct {
	name string
	caps Capabilities

	mu    sync.Mutex
	calls []OutboundMessage
	send  func(message OutboundMessage) error
}

func (f *fakeDeliveryAdapter) Name() string { return f.name }

func (f *fakeDeliveryAdapter) Start(ctx context.Context, sink InboundSink) error { return nil }

func (f *fakeDeliveryAdapter) Stop(ctx context.Context) error { return nil }

func (f *fakeDeliveryAdapter) Send(ctx context.Context, message OutboundMessage) (Receipt, error) {
	f.mu.Lock()
	f.calls = append(f.calls, message)
	send := f.send
	f.mu.Unlock()
	if send != nil {
		if err := send(message); err != nil {
			return Receipt{}, err
		}
	}
	return Receipt{MessageIDs: []string{"1"}}, nil
}

func (f *fakeDeliveryAdapter) Capabilities() Capabilities { return f.caps }

func (f *fakeDeliveryAdapter) sent() []OutboundMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]OutboundMessage(nil), f.calls...)
}

type fakeRetryError struct {
	after time.Duration
}

func (e *fakeRetryError) Error() string { return "temporary failure" }

func (e *fakeRetryError) Retryable() bool { return true }

func (e *fakeRetryError) RetryAfter() time.Duration { return e.after }

func newTestDelivery(adapter PlatformAdapter) *Delivery {
	return NewDelivery(adapter, slog.New(slog.NewTextHandler(discardWriter{}, nil)))
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }

func TestDeliverySplitsAndKeepsReplyOnFirstChunk(t *testing.T) {
	adapter := &fakeDeliveryAdapter{
		name: "fake",
		caps: Capabilities{MaxTextLength: 5, Markdown: true},
	}
	delivery := newTestDelivery(adapter)
	if err := delivery.Send(context.Background(), OutboundMessage{
		ChatID:   "1",
		ReplyTo:  "42",
		Text:     "abcdefghij",
		Markdown: true,
	}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	calls := adapter.sent()
	if len(calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(calls))
	}
	if calls[0].ReplyTo != "42" || calls[1].ReplyTo != "" {
		t.Errorf("reply ids = %q, %q; want 42 and empty", calls[0].ReplyTo, calls[1].ReplyTo)
	}
	for _, call := range calls {
		if len([]rune(call.Text)) > 5 {
			t.Errorf("chunk exceeds the platform limit: %q", call.Text)
		}
		if !call.Markdown {
			t.Error("markdown flag was not preserved")
		}
	}
}

func TestDeliveryMarkdownFallsBackToPlain(t *testing.T) {
	adapter := &fakeDeliveryAdapter{
		name: "fake",
		caps: Capabilities{MaxTextLength: 100, Markdown: true},
		send: func(message OutboundMessage) error {
			if message.Markdown {
				return errors.New("cannot parse entities")
			}
			return nil
		},
	}
	delivery := newTestDelivery(adapter)
	if err := delivery.Send(context.Background(), OutboundMessage{
		ChatID: "1", Text: "*hello*", Markdown: true,
	}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	calls := adapter.sent()
	if len(calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(calls))
	}
	if !calls[0].Markdown || calls[1].Markdown {
		t.Errorf("markdown flags = %v, %v; want true,false", calls[0].Markdown, calls[1].Markdown)
	}
}

func TestDeliveryRetriesWithBackoff(t *testing.T) {
	var attempts int
	adapter := &fakeDeliveryAdapter{
		name: "fake",
		caps: Capabilities{MaxTextLength: 100, Markdown: true},
		send: func(message OutboundMessage) error {
			attempts++
			if attempts < 3 {
				return &fakeRetryError{}
			}
			return nil
		},
	}
	delivery := newTestDelivery(adapter)
	delivery.Attempts = 3
	delivery.Backoff = time.Millisecond
	var delays []time.Duration
	delivery.Sleep = func(ctx context.Context, delay time.Duration) error {
		delays = append(delays, delay)
		return nil
	}
	if err := delivery.Send(context.Background(), OutboundMessage{ChatID: "1", Text: "hi"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
	if len(delays) != 2 {
		t.Fatalf("delays = %v, want 2 entries", delays)
	}
	if delays[0] != time.Millisecond || delays[1] != 2*time.Millisecond {
		t.Errorf("delays = %v, want exponential 1ms,2ms", delays)
	}
}

func TestDeliveryHonorsRetryAfter(t *testing.T) {
	var attempts int
	adapter := &fakeDeliveryAdapter{
		name: "fake",
		caps: Capabilities{MaxTextLength: 100},
		send: func(message OutboundMessage) error {
			attempts++
			if attempts == 1 {
				return &fakeRetryError{after: 7 * time.Second}
			}
			return nil
		},
	}
	delivery := newTestDelivery(adapter)
	delivery.Attempts = 2
	delivery.Backoff = time.Millisecond
	var delays []time.Duration
	delivery.Sleep = func(ctx context.Context, delay time.Duration) error {
		delays = append(delays, delay)
		return nil
	}
	if err := delivery.Send(context.Background(), OutboundMessage{ChatID: "1", Text: "hi"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if len(delays) != 1 || delays[0] != 7*time.Second {
		t.Fatalf("delays = %v, want [7s]", delays)
	}
}

func TestDeliveryDoesNotRetryPermanentErrors(t *testing.T) {
	var attempts int
	adapter := &fakeDeliveryAdapter{
		name: "fake",
		caps: Capabilities{MaxTextLength: 100},
		send: func(message OutboundMessage) error {
			attempts++
			return errors.New("bad request")
		},
	}
	delivery := newTestDelivery(adapter)
	delivery.Attempts = 5
	if err := delivery.Send(context.Background(), OutboundMessage{ChatID: "1", Text: "hi"}); err == nil {
		t.Fatal("Send succeeded")
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
}

func TestDeliverySendsAttachmentsSeparately(t *testing.T) {
	adapter := &fakeDeliveryAdapter{
		name: "fake",
		caps: Capabilities{MaxTextLength: 100, Markdown: true, Media: true},
	}
	delivery := newTestDelivery(adapter)
	err := delivery.Send(context.Background(), OutboundMessage{
		ChatID:   "1",
		ReplyTo:  "42",
		Text:     "see files",
		Markdown: true,
		Attachments: []OutboundAttachment{
			{Path: "/tmp/a.png"},
			{Path: "/tmp/b.pdf", Document: true},
		},
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	calls := adapter.sent()
	if len(calls) != 3 {
		t.Fatalf("calls = %d, want 3", len(calls))
	}
	if calls[0].Text != "see files" || !calls[0].Markdown || calls[0].ReplyTo != "42" {
		t.Errorf("text call = %+v", calls[0])
	}
	for index, call := range calls[1:] {
		if len(call.Attachments) != 1 {
			t.Errorf("attachment call %d has %d attachments", index, len(call.Attachments))
		}
		if call.ReplyTo != "" {
			t.Errorf("attachment call %d repeats the reply anchor", index)
		}
		if call.Markdown {
			t.Errorf("attachment call %d is marked as markdown", index)
		}
	}
}

func TestDeliveryRejectsEmptyAndUnsupportedMedia(t *testing.T) {
	adapter := &fakeDeliveryAdapter{
		name: "fake",
		caps: Capabilities{MaxTextLength: 100, Markdown: true, Media: false},
	}
	delivery := newTestDelivery(adapter)
	if err := delivery.Send(context.Background(), OutboundMessage{ChatID: "1"}); err == nil {
		t.Fatal("empty message was accepted")
	}
	err := delivery.Send(context.Background(), OutboundMessage{
		ChatID: "1", Text: "hi", Attachments: []OutboundAttachment{{Path: "/tmp/a"}},
	})
	if err == nil {
		t.Fatal("attachment was sent to an adapter without media support")
	}
}
