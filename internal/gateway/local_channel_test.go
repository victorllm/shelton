package gateway

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

var testLocalNow = time.Date(2026, 12, 2, 14, 30, 0, 0, time.UTC)

func newTestLocalChannel(t *testing.T) *LocalChannel {
	t.Helper()
	channel, err := NewLocalChannel(LocalChannelOptions{
		Now: func() time.Time { return testLocalNow },
	})
	if err != nil {
		t.Fatalf("NewLocalChannel: %v", err)
	}
	return channel
}

func TestLocalChannelIdentityIsTransportFixed(t *testing.T) {
	channel := newTestLocalChannel(t)
	inbound, err := channel.Inbound(LocalInbound{
		SessionKey: "cli:local:default",
		Text:       "hello",
	})
	if err != nil {
		t.Fatalf("Inbound: %v", err)
	}
	if channel.Name() != LocalChannelName || channel.Kind() != ChannelLocal {
		t.Fatalf("name=%q kind=%q", channel.Name(), channel.Kind())
	}
	if inbound.Claims.AuthKind != AuthLocalToken || inbound.Claims.Channel != LocalChannelName {
		t.Fatalf("claims = %+v", inbound.Claims)
	}
	if inbound.Claims.ExternalID != localChannelIdentity {
		t.Fatalf("external id = %q, want transport identity", inbound.Claims.ExternalID)
	}
	if inbound.Origin.Channel != LocalChannelName || inbound.Origin.ChannelKind != ChannelLocal {
		t.Fatalf("origin = %+v", inbound.Origin)
	}
	// The requested local session key is the route peer, so binding resolution
	// can preserve it explicitly.
	if inbound.Origin.Peer != "cli:local:default" {
		t.Fatalf("peer = %q", inbound.Origin.Peer)
	}
	if inbound.Origin.ReceivedAt != testLocalNow {
		t.Fatalf("received at = %v", inbound.Origin.ReceivedAt)
	}
	if !strings.HasPrefix(inbound.Origin.PlatformMessageID, "loc_") {
		t.Fatalf("platform message id = %q", inbound.Origin.PlatformMessageID)
	}
	if inbound.Kind != KindMessage || inbound.Content.Text != "hello" {
		t.Fatalf("inbound = %+v", inbound)
	}
	capabilities := channel.Capabilities()
	if !capabilities.Commands || !capabilities.Approval || !capabilities.Streaming ||
		capabilities.Media || capabilities.MaxTextLength != maxTextBytes {
		t.Fatalf("capabilities = %+v", capabilities)
	}
}

func TestLocalChannelValidatesInbound(t *testing.T) {
	channel := newTestLocalChannel(t)
	tests := []struct {
		name    string
		request LocalInbound
	}{
		{"missing key", LocalInbound{Text: "hi"}},
		{"invalid key", LocalInbound{SessionKey: "bad key", Text: "hi"}},
		{"invalid kind", LocalInbound{SessionKey: "cli:local:default",
			Text: "hi", Kind: EnvelopeKind("bogus")}},
		{"oversized text", LocalInbound{SessionKey: "cli:local:default",
			Text: strings.Repeat("x", maxTextBytes+1)}},
		{"control chars", LocalInbound{SessionKey: "cli:local:default",
			Text: "hi\x00there"}},
	}
	for _, test := range tests {
		if _, err := channel.Inbound(test.request); err == nil {
			t.Errorf("%s: expected error", test.name)
		}
	}
}

func TestLocalChannelIdempotencyKeyUsesStableMessageID(t *testing.T) {
	channel := newTestLocalChannel(t)
	request := LocalInbound{
		SessionKey:        "cli:local:default",
		Text:              "hi",
		PlatformMessageID: "client-message-1",
	}
	first, err := channel.Inbound(request)
	if err != nil {
		t.Fatalf("Inbound: %v", err)
	}
	second, err := channel.Inbound(request)
	if err != nil {
		t.Fatalf("Inbound: %v", err)
	}
	if DeriveIdempotencyKey(first.Origin) != DeriveIdempotencyKey(second.Origin) {
		t.Fatalf("idempotency keys differ: %q vs %q",
			DeriveIdempotencyKey(first.Origin), DeriveIdempotencyKey(second.Origin))
	}
	explicit, err := channel.Inbound(LocalInbound{
		SessionKey:     "cli:local:default",
		Text:           "hi",
		IdempotencyKey: "provided-key",
	})
	if err != nil {
		t.Fatalf("Inbound explicit: %v", err)
	}
	if explicit.IdempotencyKey != "provided-key" {
		t.Fatalf("idempotency key = %q", explicit.IdempotencyKey)
	}
}

func TestLocalChannelDeliverLifecycle(t *testing.T) {
	channel := newTestLocalChannel(t)
	if channel.Health().Status != HealthUnavailable {
		t.Fatalf("health before start = %+v", channel.Health())
	}
	inbound, err := channel.Inbound(LocalInbound{SessionKey: "cli:local:default", Text: "hi"})
	if err != nil {
		t.Fatalf("Inbound: %v", err)
	}
	if err := channel.Deliver(context.Background(), inbound); !IsCode(err, ErrorCodeChannelUnavailable) {
		t.Fatalf("deliver before start = %v", err)
	}

	var delivered []Inbound
	if err := channel.Start(context.Background(), InboundEventSinkFunc(
		func(_ context.Context, got Inbound) error {
			delivered = append(delivered, got)
			return nil
		})); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if channel.Health().Status != HealthHealthy {
		t.Fatalf("health after start = %+v", channel.Health())
	}
	if err := channel.Deliver(context.Background(), inbound); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if len(delivered) != 1 || delivered[0].Claims.AuthKind != AuthLocalToken {
		t.Fatalf("delivered = %+v", delivered)
	}
	if err := channel.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := channel.Deliver(context.Background(), inbound); !IsCode(err, ErrorCodeChannelUnavailable) {
		t.Fatalf("deliver after stop = %v", err)
	}
}

func TestLocalChannelSend(t *testing.T) {
	channel := newTestLocalChannel(t)
	envelope := testInboxEnvelope(t)
	outbound := envelope
	outbound.Direction = DirectionOutbound
	outbound.IdempotencyKey = "out-1"
	if err := outbound.Validate(); err != nil {
		t.Fatalf("outbound fixture: %v", err)
	}
	_, err := channel.Send(context.Background(), outbound)
	var channelErr *ChannelError
	if !errors.As(err, &channelErr) || channelErr.Kind != ChannelErrorUnsupported {
		t.Fatalf("Send without transport = %v, want unsupported", err)
	}
	if _, err := channel.Send(context.Background(), envelope); !IsCode(err, ErrorCodeInvalidEnvelope) {
		t.Fatalf("Send inbound = %v, want invalid envelope", err)
	}

	receiptChannel, err := NewLocalChannel(LocalChannelOptions{
		Now: func() time.Time { return testLocalNow },
		Outbound: func(_ context.Context, got Envelope) (Receipt, error) {
			return Receipt{MessageIDs: []string{got.EventID}}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewLocalChannel: %v", err)
	}
	receipt, err := receiptChannel.Send(context.Background(), outbound)
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if len(receipt.MessageIDs) != 1 || receipt.MessageIDs[0] != outbound.EventID {
		t.Fatalf("receipt = %+v", receipt)
	}
}
