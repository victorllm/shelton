package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func testPrincipal() Principal {
	return Principal{
		ID:         "gwp_0123456789abcdef0123456789abcdef",
		Kind:       PrincipalLocalOwner,
		Channel:    "local",
		ExternalID: "cli",
		Trust:      TrustTrustedLocal,
		Scopes:     []string{"session:unified", "approval:present"},
		Status:     PrincipalActive,
	}
}

func testBinding() Binding {
	return Binding{
		ID:           "gwb_0123456789abcdef0123456789abcdef",
		Channel:      "local",
		AccountID:    "cli",
		PeerID:       "default",
		PrincipalID:  "gwp_0123456789abcdef0123456789abcdef",
		SessionKey:   "local:cli:default",
		AgentProfile: "default",
		Mode:         BindingIsolated,
		Status:       BindingActive,
	}
}

func testInbound() Inbound {
	return Inbound{
		Kind: KindMessage,
		Origin: Origin{
			Channel:           "local",
			ChannelKind:       ChannelLocal,
			Account:           "cli",
			Peer:              "default",
			PlatformMessageID: "turn-1",
			ReceivedAt:        time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC),
		},
		Claims: PrincipalClaims{
			Channel:    "local",
			ExternalID: "cli",
			AuthKind:   AuthLocalToken,
		},
		Content: Content{
			Text:     "hello",
			Metadata: json.RawMessage(`{"ok":true}`),
		},
		Capabilities: Capabilities{MaxTextLength: 4096},
	}
}

func TestNewInboundEnvelope(t *testing.T) {
	principal := testPrincipal()
	binding := testBinding()
	envelope, err := NewInboundEnvelope(testInbound(), principal, binding)
	if err != nil {
		t.Fatalf("NewInboundEnvelope: %v", err)
	}
	if !strings.HasPrefix(envelope.EventID, "gwe_") {
		t.Fatalf("event id = %q", envelope.EventID)
	}
	if envelope.Direction != DirectionInbound || envelope.Kind != KindMessage {
		t.Fatalf("direction/kind = %s/%s", envelope.Direction, envelope.Kind)
	}
	if envelope.IdempotencyKey != "local:cli:default:turn-1" {
		t.Fatalf("idempotency key = %q", envelope.IdempotencyKey)
	}
	if envelope.Target.BindingID != binding.ID || envelope.Target.SessionKey != binding.SessionKey {
		t.Fatalf("target = %+v", envelope.Target)
	}
	if err := envelope.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded Envelope
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("decoded Validate: %v", err)
	}
}

func TestNewInboundEnvelopeThreadFallback(t *testing.T) {
	in := testInbound()
	in.Origin.Thread = "topic-1"
	envelope, err := NewInboundEnvelope(in, testPrincipal(), testBinding())
	if err != nil {
		t.Fatalf("NewInboundEnvelope: %v", err)
	}
	if envelope.Target.Delivery.Thread != "topic-1" {
		t.Fatalf("delivery thread = %q", envelope.Target.Delivery.Thread)
	}
}

func TestNewInboundEnvelopeUnifiedCrossPrincipal(t *testing.T) {
	principal := testPrincipal()
	binding := testBinding()
	binding.Mode = BindingUnified
	binding.PrincipalID = "gwp_fedcba9876543210fedcba9876543210"
	envelope, err := NewInboundEnvelope(testInbound(), principal, binding)
	if err != nil {
		t.Fatalf("NewInboundEnvelope: %v", err)
	}
	if envelope.Principal.ID != principal.ID {
		t.Fatalf("principal = %q", envelope.Principal.ID)
	}
}

func TestInboundEnvelopeValidation(t *testing.T) {
	principal := testPrincipal()
	binding := testBinding()
	tests := []struct {
		name   string
		mutate func(*Inbound, *Principal, *Binding)
	}{
		{
			name: "text too large",
			mutate: func(in *Inbound, _ *Principal, _ *Binding) {
				in.Content.Text = strings.Repeat("a", maxTextBytes+1)
			},
		},
		{
			name: "sensitive metadata",
			mutate: func(in *Inbound, _ *Principal, _ *Binding) {
				in.Content.Metadata = json.RawMessage(`{"api_key":"secret"}`)
			},
		},
		{
			name: "metadata not object",
			mutate: func(in *Inbound, _ *Principal, _ *Binding) {
				in.Content.Metadata = json.RawMessage(`[]`)
			},
		},
		{
			name: "too many attachments",
			mutate: func(in *Inbound, _ *Principal, _ *Binding) {
				in.Content.Attachments = make([]ContentAttachment, maxAttachments+1)
				for i := range in.Content.Attachments {
					in.Content.Attachments[i] = ContentAttachment{Kind: ContentAttachmentFile, Ref: "r"}
				}
			},
		},
		{
			name: "claim channel mismatch",
			mutate: func(in *Inbound, _ *Principal, _ *Binding) {
				in.Claims.Channel = "telegram"
			},
		},
		{
			name: "raw ref escape",
			mutate: func(in *Inbound, _ *Principal, _ *Binding) {
				in.RawRef = "../artifacts/x"
			},
		},
		{
			name: "non UTC timestamp",
			mutate: func(in *Inbound, _ *Principal, _ *Binding) {
				in.Origin.ReceivedAt = time.Date(2026, 12, 2, 12, 0, 0, 0, time.FixedZone("x", 3600))
			},
		},
		{
			name: "unknown kind",
			mutate: func(in *Inbound, _ *Principal, _ *Binding) {
				in.Kind = "reaction"
			},
		},
		{
			name: "bad capability",
			mutate: func(in *Inbound, _ *Principal, _ *Binding) {
				in.Capabilities.MaxTextLength = 0
			},
		},
		{
			name: "principal trust mismatch",
			mutate: func(_ *Inbound, p *Principal, _ *Binding) {
				p.Kind = PrincipalExternalUser
				p.Trust = TrustService
			},
		},
		{
			name: "binding route mismatch",
			mutate: func(_ *Inbound, _ *Principal, b *Binding) {
				b.PeerID = "other"
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := testInbound()
			p := principal
			b := binding
			test.mutate(&in, &p, &b)
			_, err := NewInboundEnvelope(in, p, b)
			if err == nil {
				t.Fatal("NewInboundEnvelope accepted invalid input")
			}
			if code := CodeOf(err); code != ErrorCodeInvalidEnvelope {
				t.Fatalf("error code = %q, want %q (%v)", code, ErrorCodeInvalidEnvelope, err)
			}
		})
	}
}

func TestPrincipalOriginMismatch(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Principal)
	}{
		{
			name: "principal channel differs from origin",
			mutate: func(p *Principal) {
				p.Channel = "telegram"
			},
		},
		{
			name: "external user on local origin",
			mutate: func(p *Principal) {
				p.Kind = PrincipalExternalUser
				p.Trust = TrustPaired
			},
		},
		{
			name: "system principal on local origin",
			mutate: func(p *Principal) {
				p.Kind = PrincipalSystem
				p.Trust = TrustService
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p := testPrincipal()
			test.mutate(&p)
			_, err := NewInboundEnvelope(testInbound(), p, testBinding())
			if err == nil {
				t.Fatal("NewInboundEnvelope accepted a cross-transport principal")
			}
			if code := CodeOf(err); code != ErrorCodeUnauthorized {
				t.Fatalf("error code = %q, want %q (%v)", code, ErrorCodeUnauthorized, err)
			}
		})
	}
}

func TestInboundEnvelopeRejectsInactive(t *testing.T) {
	t.Run("principal", func(t *testing.T) {
		p := testPrincipal()
		p.Status = PrincipalRevoked
		_, err := NewInboundEnvelope(testInbound(), p, testBinding())
		if code := CodeOf(err); code != ErrorCodeUnauthorized {
			t.Fatalf("error code = %q, want %q (%v)", code, ErrorCodeUnauthorized, err)
		}
	})
	t.Run("binding", func(t *testing.T) {
		b := testBinding()
		b.Status = BindingPaused
		_, err := NewInboundEnvelope(testInbound(), testPrincipal(), b)
		if code := CodeOf(err); code != ErrorCodeUnauthorized {
			t.Fatalf("error code = %q, want %q (%v)", code, ErrorCodeUnauthorized, err)
		}
	})
}

func TestEnvelopeRejectsUnknownFields(t *testing.T) {
	raw := []byte(`{
		"event_id":"gwe_0123456789abcdef0123456789abcdef",
		"idempotency_key":"k",
		"direction":"inbound",
		"kind":"message",
		"origin":{"channel":"local","channel_kind":"local","account":"cli","peer":"default","thread":"","platform_message_id":"m","received_at":"2026-12-02T12:00:00Z"},
		"principal":{"principal_id":"gwp_0123456789abcdef0123456789abcdef","kind":"local_owner","trust":"trusted_local","scopes":["session:isolated"]},
		"target":{"binding_id":"gwb_0123456789abcdef0123456789abcdef","session_key":"local:cli:default","agent_profile":"default","delivery":{"channel":"local","peer":"default","thread":""}},
		"content":{"text":"hello","attachments":[],"metadata":{}},
		"capabilities":{"max_text_length":4096},
		"unexpected":true
	}`)
	var envelope Envelope
	err := json.Unmarshal(raw, &envelope)
	if err == nil {
		t.Fatal("unknown envelope field accepted")
	}
	if code := CodeOf(err); code != ErrorCodeInvalidEnvelope {
		t.Fatalf("error code = %q, want %q (%v)", code, ErrorCodeInvalidEnvelope, err)
	}
}

func TestChannelErrorClassification(t *testing.T) {
	cause := errors.New("network down")
	rate := &ChannelError{
		Kind:            ChannelErrorRateLimited,
		Message:         "slow down",
		RetryAfterDelay: 2 * time.Second,
		Cause:           cause,
	}
	if !rate.Retryable() {
		t.Fatal("rate-limited error should be retryable")
	}
	if delay, ok := IsRetryable(rate); !ok || delay != 2*time.Second {
		t.Fatalf("IsRetryable = %v/%v", delay, ok)
	}
	if rate.ErrorCode() != ErrorCodeRateLimited {
		t.Fatalf("error code = %s", rate.ErrorCode())
	}
	if strings.Contains(rate.Error(), "network down") {
		t.Fatal("ChannelError rendered its cause")
	}
	if !errors.Is(rate, cause) {
		t.Fatal("ChannelError did not unwrap its cause")
	}

	permanent := &ChannelError{Kind: ChannelErrorPermanent, Message: "bad target"}
	if permanent.Retryable() {
		t.Fatal("permanent error marked retryable")
	}
	if permanent.ErrorCode() != ErrorCodeDeliveryFailed {
		t.Fatalf("permanent code = %s", permanent.ErrorCode())
	}
	if got := (&ChannelError{Kind: ChannelErrorUnknown}).ErrorCode(); got != ErrorCodeDeliveryUnknown {
		t.Fatalf("unknown code = %s", got)
	}
	if got := (&ChannelError{Kind: ChannelErrorUnsupported}).ErrorCode(); got != ErrorCodeUnsupported {
		t.Fatalf("unsupported code = %s", got)
	}
	if got := ChannelErrorCode(nil); got != "" {
		t.Fatalf("nil code = %q", got)
	}
}

func TestChannelHealth(t *testing.T) {
	health := Health{Status: HealthHealthy, CheckedAt: time.Now().UTC()}
	if !health.Healthy() {
		t.Fatal("healthy status not healthy")
	}
	if err := health.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if err := (Health{Status: "broken"}).Validate(); err == nil {
		t.Fatal("invalid health status accepted")
	}
	if err := (Health{Status: HealthHealthy, RetryAfter: -time.Second}).Validate(); err == nil {
		t.Fatal("negative retry delay accepted")
	}
}

type fakeChannel struct {
	mu     sync.Mutex
	name   string
	kind   ChannelKind
	caps   Capabilities
	health Health
	sink   InboundEventSink
	sent   []Envelope
}

func (c *fakeChannel) Name() string               { return c.name }
func (c *fakeChannel) Kind() ChannelKind          { return c.kind }
func (c *fakeChannel) Capabilities() Capabilities { return c.caps }
func (c *fakeChannel) Health() Health             { return c.health }

func (c *fakeChannel) Start(_ context.Context, sink InboundEventSink) error {
	c.sink = sink
	return nil
}

func (c *fakeChannel) Stop(context.Context) error { return nil }

func (c *fakeChannel) Send(_ context.Context, envelope Envelope) (Receipt, error) {
	if envelope.Direction != DirectionOutbound {
		return Receipt{}, NewChannelError(ChannelErrorPermanent, "not an outbound envelope", nil)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent = append(c.sent, envelope)
	return Receipt{MessageIDs: []string{"fake-1"}}, nil
}

var _ Channel = (*fakeChannel)(nil)

type fakeInternalOrigin struct{}

func (fakeInternalOrigin) Name() string                                  { return "cron" }
func (fakeInternalOrigin) Kind() ChannelKind                             { return ChannelInternal }
func (fakeInternalOrigin) Start(context.Context, InboundEventSink) error { return nil }
func (fakeInternalOrigin) Stop(context.Context) error                    { return nil }

var _ InternalOrigin = fakeInternalOrigin{}

type fixedPrincipalResolver struct{ principal Principal }

func (r fixedPrincipalResolver) Resolve(context.Context, PrincipalClaims, Origin) (Principal, error) {
	return r.principal, nil
}

type fixedBindingResolver struct{ binding Binding }

func (r fixedBindingResolver) Resolve(context.Context, Principal, Origin) (Binding, error) {
	return r.binding, nil
}

type acceptAdmission struct {
	envelopes []Envelope
}

func (a *acceptAdmission) Admit(_ context.Context, envelope Envelope) (AdmissionDecision, error) {
	a.envelopes = append(a.envelopes, envelope)
	return AdmissionDecision{Mode: AdmissionInterrupt}, nil
}

type targetRouter struct{}

func (targetRouter) Route(_ context.Context, envelope Envelope) (Route, error) {
	route := Route(envelope.Target)
	if err := route.Validate(); err != nil {
		return Route{}, err
	}
	return route, nil
}

type memoryOutbox struct {
	envelopes []Envelope
}

func (o *memoryOutbox) Enqueue(_ context.Context, envelope Envelope) (string, error) {
	if envelope.Direction != DirectionOutbound {
		return "", NewError(ErrorCodeInvalidEnvelope, "test.outbox", "not an outbound envelope")
	}
	o.envelopes = append(o.envelopes, envelope)
	return NewOutboxID()
}

type loopSink struct {
	ctx        context.Context
	resolver   PrincipalResolver
	bindings   BindingResolver
	admission  *acceptAdmission
	router     EnvelopeRouter
	outbox     *memoryOutbox
	channel    *fakeChannel
	outboundID string
}

func (s *loopSink) Deliver(_ context.Context, inbound Inbound) error {
	if err := inbound.Validate(); err != nil {
		return err
	}
	principal, err := s.resolver.Resolve(s.ctx, inbound.Claims, inbound.Origin)
	if err != nil {
		return err
	}
	binding, err := s.bindings.Resolve(s.ctx, principal, inbound.Origin)
	if err != nil {
		return err
	}
	envelope, err := NewInboundEnvelope(inbound, principal, binding)
	if err != nil {
		return err
	}
	decision, err := s.admission.Admit(s.ctx, envelope)
	if err != nil {
		return err
	}
	if decision.Mode == AdmissionReject {
		return NewError(ErrorCodeUnauthorized, "test.admission", decision.Reason)
	}
	route, err := s.router.Route(s.ctx, envelope)
	if err != nil {
		return err
	}
	outbound := envelope
	outbound.Direction = DirectionOutbound
	outbound.Content = Content{
		Text:     "reply",
		Metadata: json.RawMessage(`{}`),
	}
	outbound.Target = Target(route)
	outbound.Trace.TurnID = "turn-1"
	eventID, err := NewEventID()
	if err != nil {
		return err
	}
	outbound.EventID = eventID
	if err := outbound.Validate(); err != nil {
		return err
	}
	outboundID, err := s.outbox.Enqueue(s.ctx, outbound)
	if err != nil {
		return err
	}
	s.outboundID = outboundID
	_, err = s.channel.Send(s.ctx, outbound)
	return err
}

func TestFakeChannelControlPlaneLoop(t *testing.T) {
	channel := &fakeChannel{
		name:   "local",
		kind:   ChannelLocal,
		caps:   Capabilities{MaxTextLength: 4096, Approval: true, Commands: true, IdempotentSend: true},
		health: Health{Status: HealthHealthy, CheckedAt: time.Now().UTC()},
	}
	admission := &acceptAdmission{}
	outbox := &memoryOutbox{}
	sink := &loopSink{
		ctx:       context.Background(),
		resolver:  fixedPrincipalResolver{principal: testPrincipal()},
		bindings:  fixedBindingResolver{binding: testBinding()},
		admission: admission,
		router:    targetRouter{},
		outbox:    outbox,
		channel:   channel,
	}
	if err := channel.Start(context.Background(), sink); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := channel.sink.Deliver(context.Background(), testInbound()); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if len(admission.envelopes) != 1 {
		t.Fatalf("admitted envelopes = %d", len(admission.envelopes))
	}
	if admission.envelopes[0].Direction != DirectionInbound {
		t.Fatalf("admitted direction = %s", admission.envelopes[0].Direction)
	}
	if len(outbox.envelopes) != 1 {
		t.Fatalf("outbox envelopes = %d", len(outbox.envelopes))
	}
	if outbox.envelopes[0].Direction != DirectionOutbound {
		t.Fatalf("outbox direction = %s", outbox.envelopes[0].Direction)
	}
	if !strings.HasPrefix(sink.outboundID, "gwo_") {
		t.Fatalf("outbox id = %q", sink.outboundID)
	}
	if len(channel.sent) != 1 || channel.sent[0].Content.Text != "reply" {
		t.Fatalf("sent = %+v", channel.sent)
	}
}

func TestDeriveIdempotencyKey(t *testing.T) {
	origin := testInbound().Origin
	if got := DeriveIdempotencyKey(origin); got != "local:cli:default:turn-1" {
		t.Fatalf("plain key = %q", got)
	}
	origin.PlatformMessageID = strings.Repeat("x", maxPlatformMessageBytes)
	origin.Peer = strings.Repeat("p", maxPeerBytes)
	got := DeriveIdempotencyKey(origin)
	if !strings.HasPrefix(got, "gwk_") || len(got) > maxIdempotencyKeyBytes {
		t.Fatalf("hashed key = %q", got)
	}
	origin = testInbound().Origin
	origin.PlatformMessageID = "a:b"
	if got := DeriveIdempotencyKey(origin); !strings.HasPrefix(got, "gwk_") {
		t.Fatalf("ambiguous key = %q", got)
	}
}
