package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/model"
	"shelton/internal/security"
)

type channelTestAdapter struct {
	capabilities Capabilities

	mu       sync.Mutex
	sink     InboundSink
	sent     []OutboundMessage
	startErr error
	sendErr  error
	starts   int
	stops    int
}

func (a *channelTestAdapter) Name() string { return "telegram" }

func (a *channelTestAdapter) Start(_ context.Context, sink InboundSink) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.startErr != nil {
		return a.startErr
	}
	a.starts++
	a.sink = sink
	return nil
}

func (a *channelTestAdapter) Stop(context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stops++
	a.sink = nil
	return nil
}

func (a *channelTestAdapter) Send(_ context.Context, message OutboundMessage) (Receipt, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sendErr != nil {
		return Receipt{}, a.sendErr
	}
	a.sent = append(a.sent, message)
	return Receipt{MessageIDs: []string{"sent-1"}}, nil
}

func (a *channelTestAdapter) Capabilities() Capabilities { return a.capabilities }

func (a *channelTestAdapter) deliver(ctx context.Context, event MessageEvent) error {
	a.mu.Lock()
	sink := a.sink
	a.mu.Unlock()
	if sink == nil {
		return errors.New("adapter is not started")
	}
	if resultSink, ok := sink.(InboundResultSink); ok {
		return resultSink.DeliverResult(ctx, event)
	}
	sink.Deliver(ctx, event)
	return nil
}

func (a *channelTestAdapter) sentMessages() []OutboundMessage {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]OutboundMessage(nil), a.sent...)
}

func (a *channelTestAdapter) setStartErr(err error) {
	a.mu.Lock()
	a.startErr = err
	a.mu.Unlock()
}

func channelTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func channelTestCapabilities() Capabilities {
	return Capabilities{
		MaxTextLength: 2000,
		Markdown:      true,
		Media:         true,
		Threads:       true,
		Typing:        true,
	}
}

func newChannelTestChannel(t *testing.T, adapter PlatformAdapter) *PlatformChannel {
	t.Helper()
	channel, err := NewPlatformChannel(PlatformChannelOptions{
		Adapter:  adapter,
		AuthKind: AuthPairing,
		Logger:   channelTestLogger(),
	})
	if err != nil {
		t.Fatalf("NewPlatformChannel: %v", err)
	}
	return channel
}

func TestNewInboundFromEventPreservesRoutingFields(t *testing.T) {
	received := time.Date(2026, 12, 2, 10, 30, 0, 0, time.UTC)
	event := MessageEvent{
		Platform:   PlatformTelegram,
		ChatType:   ChatGroup,
		ChatID:     "-100",
		ThreadID:   "7",
		UserID:     "42",
		UserName:   "alice",
		MessageID:  "11",
		Text:       "hello",
		ReplyTo:    "9",
		ReceivedAt: received,
		Attachments: []Attachment{
			{Kind: AttachmentImage, FileID: "photo-1", FileName: "photo.jpg", MIMEType: "image/jpeg", Size: 12},
			{Kind: AttachmentDocument, FileID: "doc-1", FileName: "report.pdf", MIMEType: "application/pdf", Size: 34},
		},
	}
	mapping := InboundMapping{
		Channel:      "telegram",
		Account:      "bot-1",
		AuthKind:     AuthPairing,
		Capabilities: channelTestCapabilities(),
	}
	inbound, err := NewInboundFromEvent(event, mapping)
	if err != nil {
		t.Fatalf("NewInboundFromEvent: %v", err)
	}
	if err := inbound.Validate(); err != nil {
		t.Fatalf("mapped inbound is invalid: %v", err)
	}
	if inbound.Kind != KindMessage {
		t.Errorf("kind = %q, want message", inbound.Kind)
	}
	if inbound.Origin.Channel != "telegram" || inbound.Origin.ChannelKind != ChannelExternal {
		t.Errorf("origin channel = %q/%q", inbound.Origin.Channel, inbound.Origin.ChannelKind)
	}
	if inbound.Origin.Account != "bot-1" || inbound.Origin.Peer != "-100" ||
		inbound.Origin.Thread != "7" || inbound.Origin.PlatformMessageID != "11" {
		t.Errorf("origin = %+v", inbound.Origin)
	}
	if !inbound.Origin.ReceivedAt.Equal(received) {
		t.Errorf("received_at = %v, want %v", inbound.Origin.ReceivedAt, received)
	}
	if inbound.Claims.Channel != "telegram" || inbound.Claims.ExternalID != "42" ||
		inbound.Claims.DisplayName != "alice" || inbound.Claims.AuthKind != AuthPairing {
		t.Errorf("claims = %+v", inbound.Claims)
	}
	if inbound.Content.Text != "hello" || inbound.Content.ReplyTo != "9" {
		t.Errorf("content = %+v", inbound.Content)
	}
	if len(inbound.Content.Attachments) != 2 {
		t.Fatalf("attachments = %+v", inbound.Content.Attachments)
	}
	if got := inbound.Content.Attachments[0]; got.Kind != ContentAttachmentImage || got.Ref != "photo-1" ||
		got.FileName != "photo.jpg" || got.MIMEType != "image/jpeg" || got.Size != 12 {
		t.Errorf("image attachment = %+v", got)
	}
	if got := inbound.Content.Attachments[1]; got.Kind != ContentAttachmentFile || got.Ref != "doc-1" {
		t.Errorf("document attachment = %+v", got)
	}
	var metadata struct {
		ChatType ChatType `json:"chat_type"`
	}
	if err := json.Unmarshal(inbound.Content.Metadata, &metadata); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if metadata.ChatType != ChatGroup {
		t.Errorf("metadata chat_type = %q", metadata.ChatType)
	}
	if inbound.Capabilities != mapping.Capabilities {
		t.Errorf("capabilities = %+v", inbound.Capabilities)
	}
	if want := DeriveIdempotencyKey(inbound.Origin); inbound.IdempotencyKey != want {
		t.Errorf("idempotency key = %q, want %q", inbound.IdempotencyKey, want)
	}
	// The same platform message must always map to the same key, including
	// after a redelivery with a fresh observation time.
	redelivered := event
	redelivered.ReceivedAt = received.Add(time.Minute)
	again, err := NewInboundFromEvent(redelivered, mapping)
	if err != nil {
		t.Fatalf("second NewInboundFromEvent: %v", err)
	}
	if again.IdempotencyKey != inbound.IdempotencyKey {
		t.Errorf("idempotency key changed across redelivery: %q -> %q",
			inbound.IdempotencyKey, again.IdempotencyKey)
	}
}

func TestNewInboundFromEventRejectsInvalidEvidence(t *testing.T) {
	valid := MessageEvent{
		Platform:  PlatformTelegram,
		ChatType:  ChatPrivate,
		ChatID:    "100",
		UserID:    "42",
		MessageID: "1",
		Text:      "hello",
	}
	mapping := InboundMapping{Channel: "telegram", AuthKind: AuthPairing}

	tests := []struct {
		name    string
		event   MessageEvent
		mapping InboundMapping
		code    ErrorCode
	}{
		{
			name:    "missing message id",
			event:   func() MessageEvent { event := valid; event.MessageID = ""; return event }(),
			mapping: mapping,
			code:    ErrorCodeInvalidEnvelope,
		},
		{
			name:    "invalid chat type",
			event:   func() MessageEvent { event := valid; event.ChatType = "forum"; return event }(),
			mapping: mapping,
			code:    ErrorCodeInvalidEnvelope,
		},
		{
			name:    "local token on external channel",
			event:   valid,
			mapping: InboundMapping{Channel: "telegram", AuthKind: AuthLocalToken},
			code:    ErrorCodeInvalidEnvelope,
		},
		{
			name:    "invalid channel name",
			event:   valid,
			mapping: InboundMapping{Channel: "bad channel", AuthKind: AuthPairing},
			code:    ErrorCodeInvalidEnvelope,
		},
		{
			name:    "oversized text",
			event:   func() MessageEvent { event := valid; event.Text = strings.Repeat("x", maxTextBytes+1); return event }(),
			mapping: mapping,
			code:    ErrorCodeInvalidEnvelope,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := NewInboundFromEvent(test.event, test.mapping)
			if err == nil {
				t.Fatal("invalid event was accepted")
			}
			if code := CodeOf(err); code != test.code {
				t.Errorf("code = %q, want %q (err: %v)", code, test.code, err)
			}
		})
	}
}

func TestNewPlatformChannelValidatesOptions(t *testing.T) {
	adapter := &channelTestAdapter{capabilities: channelTestCapabilities()}
	if _, err := NewPlatformChannel(PlatformChannelOptions{AuthKind: AuthPairing}); err == nil {
		t.Fatal("nil adapter was accepted")
	}
	if _, err := NewPlatformChannel(PlatformChannelOptions{
		Adapter: adapter, Channel: "bad channel", AuthKind: AuthPairing,
	}); err == nil {
		t.Fatal("invalid channel name was accepted")
	}
	if _, err := NewPlatformChannel(PlatformChannelOptions{
		Adapter: adapter, AuthKind: AuthLocalToken,
	}); err == nil {
		t.Fatal("local token auth was accepted for an external channel")
	}
	if _, err := NewPlatformChannel(PlatformChannelOptions{
		Adapter: adapter, AuthKind: AuthInternal,
	}); err == nil {
		t.Fatal("internal auth was accepted for an external channel")
	}

	channel, err := NewPlatformChannel(PlatformChannelOptions{
		Adapter:  &channelTestAdapter{capabilities: Capabilities{}},
		AuthKind: AuthAllowlist,
		Logger:   channelTestLogger(),
	})
	if err != nil {
		t.Fatalf("NewPlatformChannel: %v", err)
	}
	if channel.Name() != "telegram" || channel.Kind() != ChannelExternal {
		t.Errorf("name/kind = %q/%q", channel.Name(), channel.Kind())
	}
	if got := channel.Capabilities(); got.MaxTextLength != defaultTextLimit || got.Markdown {
		t.Errorf("normalized capabilities = %+v", got)
	}
}

func TestPlatformChannelLifecycle(t *testing.T) {
	adapter := &channelTestAdapter{capabilities: channelTestCapabilities()}
	channel := newChannelTestChannel(t, adapter)

	if health := channel.Health(); health.Status != HealthUnavailable {
		t.Errorf("health before start = %+v", health)
	}
	if err := channel.Start(nil, InboundEventSinkFunc(func(context.Context, Inbound) error { return nil })); err == nil {
		t.Fatal("nil context was accepted")
	}
	if err := channel.Start(context.Background(), nil); err == nil {
		t.Fatal("nil sink was accepted")
	}

	var mu sync.Mutex
	var received []Inbound
	sink := InboundEventSinkFunc(func(_ context.Context, inbound Inbound) error {
		mu.Lock()
		received = append(received, inbound)
		mu.Unlock()
		return nil
	})
	if err := channel.Start(context.Background(), sink); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if health := channel.Health(); health.Status != HealthHealthy {
		t.Errorf("health after start = %+v", health)
	}
	if err := channel.Start(context.Background(), sink); !IsCode(err, ErrorCodeInvalidTransition) {
		t.Errorf("second Start error = %v, want invalid transition", err)
	}
	event := MessageEvent{
		Platform: PlatformTelegram, ChatType: ChatPrivate, ChatID: "100",
		UserID: "42", MessageID: "1", Text: "hello", ReceivedAt: time.Now(),
	}
	if err := adapter.deliver(context.Background(), event); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	mu.Lock()
	count := len(received)
	mu.Unlock()
	if count != 1 {
		t.Fatalf("received %d inbound events, want 1", count)
	}

	if err := channel.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := channel.Stop(context.Background()); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	if health := channel.Health(); health.Status != HealthUnavailable {
		t.Errorf("health after stop = %+v", health)
	}
	adapter.mu.Lock()
	stops := adapter.stops
	adapter.mu.Unlock()
	if stops != 1 {
		t.Errorf("adapter stopped %d times, want 1", stops)
	}
}

func TestPlatformChannelStartFailureIsRetryable(t *testing.T) {
	adapter := &channelTestAdapter{capabilities: channelTestCapabilities()}
	adapter.setStartErr(errors.New("boom"))
	channel := newChannelTestChannel(t, adapter)
	sink := InboundEventSinkFunc(func(context.Context, Inbound) error { return nil })
	if err := channel.Start(context.Background(), sink); err == nil {
		t.Fatal("Start succeeded despite the adapter error")
	}
	if health := channel.Health(); health.Status != HealthUnavailable {
		t.Errorf("health after failed start = %+v", health)
	}
	adapter.setStartErr(nil)
	if err := channel.Start(context.Background(), sink); err != nil {
		t.Fatalf("restart after failed start: %v", err)
	}
	if err := channel.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestPlatformChannelSinkFailureDegradesHealth(t *testing.T) {
	adapter := &channelTestAdapter{capabilities: channelTestCapabilities()}
	channel := newChannelTestChannel(t, adapter)
	fail := true
	var mu sync.Mutex
	sink := InboundEventSinkFunc(func(context.Context, Inbound) error {
		mu.Lock()
		defer mu.Unlock()
		if fail {
			return errors.New("inbox is unavailable")
		}
		return nil
	})
	if err := channel.Start(context.Background(), sink); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = channel.Stop(context.Background()) }()

	event := MessageEvent{
		Platform: PlatformTelegram, ChatType: ChatPrivate, ChatID: "100",
		UserID: "42", MessageID: "1", Text: "hello", ReceivedAt: time.Now(),
	}
	if err := adapter.deliver(context.Background(), event); err == nil {
		t.Fatal("sink failure was not reported to the adapter")
	}
	if health := channel.Health(); health.Status != HealthDegraded {
		t.Errorf("health after sink failure = %+v", health)
	}
	mu.Lock()
	fail = false
	mu.Unlock()
	if err := adapter.deliver(context.Background(), event); err != nil {
		t.Fatalf("deliver after recovery: %v", err)
	}
	if health := channel.Health(); health.Status != HealthHealthy {
		t.Errorf("health after recovery = %+v", health)
	}

	// A mapping failure is also observable to a result-aware adapter.
	invalid := event
	invalid.MessageID = ""
	if err := adapter.deliver(context.Background(), invalid); err == nil {
		t.Fatal("invalid event was accepted")
	}
	if health := channel.Health(); health.Status != HealthDegraded {
		t.Errorf("health after mapping failure = %+v", health)
	}
}

func testOutboundEnvelope(t *testing.T, channelName string, attachments ...ContentAttachment) Envelope {
	t.Helper()
	eventID, err := NewEventID()
	if err != nil {
		t.Fatalf("NewEventID: %v", err)
	}
	bindingID, err := NewBindingID()
	if err != nil {
		t.Fatalf("NewBindingID: %v", err)
	}
	principalID, err := NewPrincipalID()
	if err != nil {
		t.Fatalf("NewPrincipalID: %v", err)
	}
	envelope := Envelope{
		EventID:        eventID,
		IdempotencyKey: "outbound-1",
		Direction:      DirectionOutbound,
		Kind:           KindMessage,
		Origin: Origin{
			Channel:           channelName,
			ChannelKind:       ChannelExternal,
			Account:           "bot-1",
			Peer:              "100",
			Thread:            "7",
			PlatformMessageID: "42",
			ReceivedAt:        time.Now().UTC(),
		},
		Principal: Principal{
			ID:      principalID,
			Kind:    PrincipalExternalUser,
			Channel: channelName,
			Trust:   TrustPaired,
			Scopes:  []string{},
			Status:  PrincipalActive,
		},
		Target: Target{
			BindingID:    bindingID,
			SessionKey:   "gw:telegram:private:100:7",
			AgentProfile: "default",
			Delivery: DeliveryTarget{
				Channel: channelName,
				Peer:    "100",
				Thread:  "7",
			},
		},
		Content: Content{
			Text:        "hello",
			ReplyTo:     "9",
			Attachments: attachments,
			Metadata:    json.RawMessage("{}"),
		},
		Capabilities: channelTestCapabilities(),
	}
	if err := envelope.Validate(); err != nil {
		t.Fatalf("outbound envelope is invalid: %v", err)
	}
	return envelope
}

func TestPlatformChannelSendMapsOutboundEnvelope(t *testing.T) {
	adapter := &channelTestAdapter{capabilities: channelTestCapabilities()}
	root := t.TempDir()
	for _, name := range []string{"photo.jpg", "report.pdf"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("data"), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	guard, err := security.NewPathGuard(root, nil)
	if err != nil {
		t.Fatalf("NewPathGuard: %v", err)
	}
	channel, err := NewPlatformChannel(PlatformChannelOptions{
		Adapter:    adapter,
		AuthKind:   AuthPairing,
		MediaRoots: []*security.PathGuard{guard},
		Logger:     channelTestLogger(),
	})
	if err != nil {
		t.Fatalf("NewPlatformChannel: %v", err)
	}
	envelope := testOutboundEnvelope(t, "telegram",
		ContentAttachment{Kind: ContentAttachmentImage, Ref: "photo.jpg", FileName: "photo.jpg", MIMEType: "image/jpeg"},
		ContentAttachment{Kind: ContentAttachmentFile, Ref: "report.pdf", FileName: "report.pdf", MIMEType: "application/pdf"},
	)
	receipt, err := channel.Send(context.Background(), envelope)
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if !reflect.DeepEqual(receipt.MessageIDs, []string{"sent-1"}) {
		t.Errorf("receipt = %+v", receipt)
	}
	sent := adapter.sentMessages()
	if len(sent) != 1 {
		t.Fatalf("sent = %+v", sent)
	}
	message := sent[0]
	if message.ChatID != "100" || message.ThreadID != "7" || message.ReplyTo != "9" {
		t.Errorf("routing = %+v", message)
	}
	if message.Text != "hello" || !message.Markdown {
		t.Errorf("text/markdown = %q/%v", message.Text, message.Markdown)
	}
	if len(message.Attachments) != 2 {
		t.Fatalf("attachments = %+v", message.Attachments)
	}
	if message.Attachments[0].Path != filepath.Join(root, "photo.jpg") || message.Attachments[0].Document {
		t.Errorf("image attachment = %+v", message.Attachments[0])
	}
	if message.Attachments[1].Path != filepath.Join(root, "report.pdf") || !message.Attachments[1].Document {
		t.Errorf("file attachment = %+v", message.Attachments[1])
	}
}

func TestPlatformChannelSendStructuredFailures(t *testing.T) {
	tests := []struct {
		name    string
		adapter *channelTestAdapter
		mutate  func(*Envelope)
		channel string
		check   func(*testing.T, error)
	}{
		{
			name:    "another channel target",
			adapter: &channelTestAdapter{capabilities: channelTestCapabilities()},
			mutate: func(envelope *Envelope) {
				envelope.Target.Delivery.Channel = "webhook"
			},
			check: func(t *testing.T, err error) {
				if !IsCode(err, ErrorCodeInvalidEnvelope) {
					t.Errorf("error = %v, want invalid envelope", err)
				}
			},
		},
		{
			name:    "inbound direction",
			adapter: &channelTestAdapter{capabilities: channelTestCapabilities()},
			mutate: func(envelope *Envelope) {
				envelope.Direction = DirectionInbound
			},
			check: func(t *testing.T, err error) {
				if !IsCode(err, ErrorCodeInvalidEnvelope) {
					t.Errorf("error = %v, want invalid envelope", err)
				}
			},
		},
		{
			name:    "media unsupported",
			adapter: &channelTestAdapter{capabilities: Capabilities{MaxTextLength: 1000}},
			mutate: func(envelope *Envelope) {
				envelope.Content.Attachments = []ContentAttachment{
					{Kind: ContentAttachmentFile, Ref: "report.pdf"},
				}
			},
			check: func(t *testing.T, err error) {
				var channelErr *ChannelError
				if !errors.As(err, &channelErr) || channelErr.Kind != ChannelErrorUnsupported {
					t.Errorf("error = %v, want unsupported ChannelError", err)
				}
				if code := ChannelErrorCode(err); code != ErrorCodeUnsupported {
					t.Errorf("gateway code = %q, want unsupported", code)
				}
			},
		},
		{
			name: "attachment too large",
			adapter: &channelTestAdapter{capabilities: Capabilities{
				MaxTextLength: 1000, Media: true, MaxAttachmentBytes: 10,
			}},
			mutate: func(envelope *Envelope) {
				envelope.Content.Attachments = []ContentAttachment{
					{Kind: ContentAttachmentFile, Ref: "report.pdf", Size: 11},
				}
			},
			check: func(t *testing.T, err error) {
				var channelErr *ChannelError
				if !errors.As(err, &channelErr) || channelErr.Kind != ChannelErrorUnsupported {
					t.Errorf("error = %v, want unsupported ChannelError", err)
				}
			},
		},
		{
			name:    "text exceeds the capability",
			adapter: &channelTestAdapter{capabilities: Capabilities{MaxTextLength: 5}},
			mutate: func(envelope *Envelope) {
				envelope.Content.Text = "123456"
			},
			check: func(t *testing.T, err error) {
				var channelErr *ChannelError
				if !errors.As(err, &channelErr) || channelErr.Kind != ChannelErrorUnsupported {
					t.Errorf("error = %v, want unsupported ChannelError", err)
				}
			},
		},
		{
			name:    "empty message",
			adapter: &channelTestAdapter{capabilities: channelTestCapabilities()},
			mutate: func(envelope *Envelope) {
				envelope.Content.Text = "  "
			},
			check: func(t *testing.T, err error) {
				var channelErr *ChannelError
				if !errors.As(err, &channelErr) || channelErr.Kind != ChannelErrorPermanent {
					t.Errorf("error = %v, want permanent ChannelError", err)
				}
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			channel := newChannelTestChannel(t, test.adapter)
			envelope := testOutboundEnvelope(t, "telegram")
			test.mutate(&envelope)
			_, err := channel.Send(context.Background(), envelope)
			if err == nil {
				t.Fatal("Send succeeded")
			}
			test.check(t, err)
		})
	}
}

type testRetryableError struct {
	retry bool
	delay time.Duration
}

func (e *testRetryableError) Error() string             { return "platform failure" }
func (e *testRetryableError) Retryable() bool           { return e.retry }
func (e *testRetryableError) RetryAfter() time.Duration { return e.delay }

func TestPlatformChannelSendClassifiesErrors(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		kind     ChannelErrorKind
		retry    time.Duration
		wantCode ErrorCode
	}{
		{
			name:     "retryable transport",
			err:      &testRetryableError{retry: true},
			kind:     ChannelErrorRetryable,
			wantCode: ErrorCodeChannelUnavailable,
		},
		{
			name:     "rate limited",
			err:      &testRetryableError{retry: true, delay: 3 * time.Second},
			kind:     ChannelErrorRateLimited,
			retry:    3 * time.Second,
			wantCode: ErrorCodeRateLimited,
		},
		{
			name:     "permanent invalid input",
			err:      model.NewError(model.CodeInvalidInput, "telegram.send", "bad chat"),
			kind:     ChannelErrorPermanent,
			wantCode: ErrorCodeDeliveryFailed,
		},
		{
			name:     "unavailable",
			err:      model.NewError(model.CodeUnavailable, "telegram.send", "network down"),
			kind:     ChannelErrorRetryable,
			wantCode: ErrorCodeChannelUnavailable,
		},
		{
			name:     "deadline is unknown",
			err:      context.DeadlineExceeded,
			kind:     ChannelErrorUnknown,
			wantCode: ErrorCodeDeliveryUnknown,
		},
		{
			name:     "unclassified is unknown",
			err:      errors.New("boom"),
			kind:     ChannelErrorUnknown,
			wantCode: ErrorCodeDeliveryUnknown,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			adapter := &channelTestAdapter{capabilities: channelTestCapabilities(), sendErr: test.err}
			channel := newChannelTestChannel(t, adapter)
			_, err := channel.Send(context.Background(), testOutboundEnvelope(t, "telegram"))
			if err == nil {
				t.Fatal("Send succeeded")
			}
			var channelErr *ChannelError
			if !errors.As(err, &channelErr) {
				t.Fatalf("error type = %T, want *ChannelError", err)
			}
			if channelErr.Kind != test.kind {
				t.Errorf("kind = %q, want %q", channelErr.Kind, test.kind)
			}
			if channelErr.RetryAfter() != test.retry {
				t.Errorf("retry after = %v, want %v", channelErr.RetryAfter(), test.retry)
			}
			if code := ChannelErrorCode(err); code != test.wantCode {
				t.Errorf("gateway code = %q, want %q", code, test.wantCode)
			}
			if strings.Contains(err.Error(), "boom") {
				t.Errorf("rendered error leaked the cause: %v", err)
			}
		})
	}
}

type recordingGatewayAudit struct {
	mu     sync.Mutex
	denied []string
}

func (a *recordingGatewayAudit) GatewayDenied(_ context.Context, event MessageEvent, reason string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.denied = append(a.denied, event.MessageID+":"+reason)
}

func (a *recordingGatewayAudit) events() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.denied...)
}

func newParityRouter(t *testing.T, adapter PlatformAdapter, runtime Runtime, audit AuditSink) *Router {
	t.Helper()
	router, err := NewRouter(RouterOptions{
		Adapter:    adapter,
		Runtime:    runtime,
		Authorizer: NewAuthorizer(allowedAuth(), nil),
		Audit:      audit,
		Logger:     channelTestLogger(),
	})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	t.Cleanup(router.Close)
	return router
}

// messageEventFromInbound reverses the channel mapping so the parity test can
// drive the same legacy behavior engine with the new path's data. It is test
// only; the control plane will pass the Inbound to its own pipeline.
func messageEventFromInbound(t *testing.T, inbound Inbound) MessageEvent {
	t.Helper()
	var metadata struct {
		ChatType ChatType `json:"chat_type"`
	}
	if err := json.Unmarshal(inbound.Content.Metadata, &metadata); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	attachments := make([]Attachment, 0, len(inbound.Content.Attachments))
	for _, attachment := range inbound.Content.Attachments {
		kind := AttachmentDocument
		switch attachment.Kind {
		case ContentAttachmentImage:
			kind = AttachmentImage
		case ContentAttachmentAudio:
			kind = AttachmentAudio
		case ContentAttachmentVideo:
			kind = AttachmentVideo
		}
		attachments = append(attachments, Attachment{
			Kind:     kind,
			FileID:   attachment.Ref,
			FileName: attachment.FileName,
			MIMEType: attachment.MIMEType,
			Size:     attachment.Size,
		})
	}
	return MessageEvent{
		Platform:    Platform(inbound.Origin.Channel),
		ChatType:    metadata.ChatType,
		ChatID:      inbound.Origin.Peer,
		ThreadID:    inbound.Origin.Thread,
		UserID:      inbound.Claims.ExternalID,
		UserName:    inbound.Claims.DisplayName,
		MessageID:   inbound.Origin.PlatformMessageID,
		Text:        inbound.Content.Text,
		Attachments: attachments,
		ReplyTo:     inbound.Content.ReplyTo,
		ReceivedAt:  inbound.Origin.ReceivedAt,
	}
}

func hasSentText(messages []OutboundMessage, text string) bool {
	for _, message := range messages {
		if message.Text == text {
			return true
		}
	}
	return false
}

func TestPlatformChannelParityWithLegacyRouter(t *testing.T) {
	events := []MessageEvent{
		{
			Platform: PlatformTelegram, ChatType: ChatPrivate, ChatID: "100",
			UserID: "42", UserName: "alice", MessageID: "1", Text: "hello",
		},
		{
			Platform: PlatformTelegram, ChatType: ChatPrivate, ChatID: "100",
			UserID: "42", UserName: "alice", MessageID: "2", Text: "/status",
		},
		{
			Platform: PlatformTelegram, ChatType: ChatPrivate, ChatID: "100",
			UserID: "99", UserName: "mallory", MessageID: "3", Text: "intruder",
		},
	}

	oldRuntime := newFakeGatewayRuntime()
	oldRuntime.status = SessionStatus{SessionID: "sess-1", State: "idle", Model: "fake/model", Messages: 2}
	oldAdapter := &channelTestAdapter{capabilities: channelTestCapabilities()}
	oldAudit := &recordingGatewayAudit{}
	oldRouter := newParityRouter(t, oldAdapter, oldRuntime, oldAudit)
	for _, event := range events {
		oldRouter.Handle(context.Background(), event)
	}

	newRuntime := newFakeGatewayRuntime()
	newRuntime.status = oldRuntime.status
	newAdapter := &channelTestAdapter{capabilities: channelTestCapabilities()}
	newAudit := &recordingGatewayAudit{}
	newRouter := newParityRouter(t, newAdapter, newRuntime, newAudit)
	newChannel := newChannelTestChannel(t, newAdapter)
	sink := InboundEventSinkFunc(func(ctx context.Context, inbound Inbound) error {
		newRouter.Handle(ctx, messageEventFromInbound(t, inbound))
		return nil
	})
	if err := newChannel.Start(context.Background(), sink); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = newChannel.Stop(context.Background()) }()
	for _, event := range events {
		if err := newAdapter.deliver(context.Background(), event); err != nil {
			t.Fatalf("deliver: %v", err)
		}
	}

	// Deliver the same assistant turn result through both runtimes.
	for _, runtime := range []*fakeGatewayRuntime{oldRuntime, newRuntime} {
		runtime.mu.Lock()
		runtime.bySession["sess-1"] = Messages{
			SessionID: "sess-1",
			Messages: []Message{
				{ID: "u1", Role: "user", Text: "hello"},
				{ID: "a1", Role: "assistant", Text: "Done"},
			},
		}
		runtime.mu.Unlock()
		runtime.emit(t, "gw:telegram:private:100", model.Event{
			Type: model.EventTurnFinished, SessionID: "sess-1", Status: "completed",
		})
	}
	eventually(t, time.Second, func() bool {
		return hasSentText(oldAdapter.sentMessages(), "Done") && hasSentText(newAdapter.sentMessages(), "Done")
	})

	if old, current := oldRuntime.submitted(), newRuntime.submitted(); !reflect.DeepEqual(old, current) {
		t.Errorf("runtime submissions differ:\nold: %+v\nnew: %+v", old, current)
	}
	if old, current := oldAdapter.sentMessages(), newAdapter.sentMessages(); !reflect.DeepEqual(old, current) {
		t.Errorf("outbound messages differ:\nold: %+v\nnew: %+v", old, current)
	}
	if old, current := oldAudit.events(), newAudit.events(); !reflect.DeepEqual(old, current) {
		t.Errorf("audit events differ:\nold: %+v\nnew: %+v", old, current)
	}
	if len(oldAudit.events()) == 0 {
		t.Fatal("parity scenario produced no denial audit event")
	}
	if newRuntime.newSessions != oldRuntime.newSessions || newRuntime.interrupts != oldRuntime.interrupts {
		t.Errorf("session operations differ: old=%d/%d new=%d/%d",
			oldRuntime.newSessions, oldRuntime.interrupts, newRuntime.newSessions, newRuntime.interrupts)
	}
}
