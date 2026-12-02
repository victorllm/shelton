package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
	"sync"
	"time"

	"shelton/internal/session"
)

// LocalChannelName is the stable channel name for the Local API transport.
const LocalChannelName = "local"

// localChannelIdentity is the channel-verified external identity for a local
// token. The principal resolver maps AuthLocalToken to the canonical
// local_owner regardless of this value, so payload-supplied identities can
// never influence the resulting principal.
const localChannelIdentity = "local_transport"

// LocalInbound is one transport-authenticated Local API submission. It has no
// identity fields by design: the transport credential (Unix socket ownership or
// loopback bearer token) is the only authentication evidence.
type LocalInbound struct {
	// SessionKey selects the local route. It becomes the binding peer so each
	// requested key keeps a stable session key.
	SessionKey string
	Text       string
	// Kind defaults to message. Commands set command so the envelope records
	// the caller's intent; the command service still parses the text.
	Kind EnvelopeKind
	// PlatformMessageID is optional. A stable id lets a retried request reuse
	// the same idempotency key.
	PlatformMessageID string
	IdempotencyKey    string
	// ReceivedAt defaults to the channel clock; non-zero values must be UTC.
	ReceivedAt time.Time
}

// LocalChannelOptions configures the local transport adapter.
type LocalChannelOptions struct {
	// Name overrides the channel name; it defaults to LocalChannelName.
	Name string
	// Now overrides the clock in tests.
	Now func() time.Time
	// Outbound, when set, delivers outbound envelopes to connected local
	// clients. Without it, Send fails closed with a structured unsupported
	// error: the pre-outbox Local API renders replies as SSE events instead.
	Outbound func(ctx context.Context, envelope Envelope) (Receipt, error)
}

// LocalChannel adapts the Local API transport to the gateway Channel contract.
// It performs no authorization and executes no commands: it only records the
// transport proof (AuthLocalToken) and normalizes the platform identifiers.
type LocalChannel struct {
	name     string
	now      func() time.Time
	outbound func(ctx context.Context, envelope Envelope) (Receipt, error)

	mu      sync.RWMutex
	sink    InboundEventSink
	started bool
}

// NewLocalChannel validates options.
func NewLocalChannel(options LocalChannelOptions) (*LocalChannel, error) {
	name := strings.TrimSpace(options.Name)
	if name == "" {
		name = LocalChannelName
	}
	if !validChannelName(name) {
		return nil, NewError(ErrorCodeInternal, "gateway.local_channel",
			"local channel name is invalid")
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	return &LocalChannel{
		name:     name,
		now:      now,
		outbound: options.Outbound,
	}, nil
}

// Name implements Channel.
func (c *LocalChannel) Name() string { return c.name }

// Kind implements Channel.
func (c *LocalChannel) Kind() ChannelKind { return ChannelLocal }

// Start implements Channel. The Local API listener itself is owned by the HTTP
// server; Start only enables inbound delivery to the sink.
func (c *LocalChannel) Start(ctx context.Context, sink InboundEventSink) error {
	if ctx == nil {
		return NewError(ErrorCodeInternal, "gateway.local_channel", "context is nil")
	}
	if sink == nil {
		return NewError(ErrorCodeInternal, "gateway.local_channel", "inbound sink is required")
	}
	c.mu.Lock()
	c.sink = sink
	c.started = true
	c.mu.Unlock()
	return nil
}

// Stop implements Channel. It stops accepting new inbound events; already
// queued work belongs to the consumer, not the channel.
func (c *LocalChannel) Stop(ctx context.Context) error {
	if ctx == nil {
		return NewError(ErrorCodeInternal, "gateway.local_channel", "context is nil")
	}
	c.mu.Lock()
	c.started = false
	c.sink = nil
	c.mu.Unlock()
	return nil
}

// Capabilities implements Channel. Local clients support text, markdown,
// streaming and interactive approvals; they have no media or edit surface.
func (c *LocalChannel) Capabilities() Capabilities {
	return Capabilities{
		MaxTextLength:  maxTextBytes,
		Markdown:       true,
		Approval:       true,
		Streaming:      true,
		Commands:       true,
		IdempotentSend: true,
	}
}

// Health implements Channel.
func (c *LocalChannel) Health() Health {
	c.mu.RLock()
	started := c.started
	c.mu.RUnlock()
	status := HealthUnavailable
	detail := "local channel is not started"
	if started {
		status = HealthHealthy
		detail = ""
	}
	return Health{Status: status, Detail: detail, CheckedAt: c.now().UTC()}
}

// Inbound normalizes one Local API submission into an inbound event carrying
// only channel-verified evidence. It never accepts a principal, binding or
// auth kind from the request payload.
func (c *LocalChannel) Inbound(request LocalInbound) (Inbound, error) {
	key := strings.TrimSpace(request.SessionKey)
	if err := session.ValidateKey(key); err != nil {
		return Inbound{}, invalidEnvelope("session key is invalid")
	}
	kind := request.Kind
	if kind == "" {
		kind = KindMessage
	}
	receivedAt := request.ReceivedAt
	if receivedAt.IsZero() {
		receivedAt = c.now()
	}
	receivedAt = receivedAt.UTC().Truncate(time.Second)
	messageID := strings.TrimSpace(request.PlatformMessageID)
	if messageID == "" {
		generated, err := newLocalMessageID()
		if err != nil {
			return Inbound{}, WrapError(ErrorCodeInternal, "gateway.local_channel",
				"generate local message id", err)
		}
		messageID = generated
	}
	inbound := Inbound{
		IdempotencyKey: strings.TrimSpace(request.IdempotencyKey),
		Kind:           kind,
		Origin: Origin{
			Channel:           c.name,
			ChannelKind:       ChannelLocal,
			Peer:              key,
			PlatformMessageID: messageID,
			ReceivedAt:        receivedAt,
		},
		Claims: PrincipalClaims{
			Channel:    c.name,
			ExternalID: localChannelIdentity,
			AuthKind:   AuthLocalToken,
		},
		Content:      Content{Text: request.Text},
		Capabilities: c.Capabilities(),
	}
	if err := inbound.Validate(); err != nil {
		return Inbound{}, err
	}
	return inbound, nil
}

// Deliver hands one already-normalized inbound event to the registered sink.
// It is the asynchronous Channel path used by a future inbox worker; the
// synchronous HTTP path uses Inbound plus the command service and still passes
// through this adapter's normalization.
func (c *LocalChannel) Deliver(ctx context.Context, inbound Inbound) error {
	if ctx == nil {
		return NewError(ErrorCodeInternal, "gateway.local_channel", "context is nil")
	}
	c.mu.RLock()
	sink := c.sink
	started := c.started
	c.mu.RUnlock()
	if !started || sink == nil {
		return NewError(ErrorCodeChannelUnavailable, "gateway.local_channel",
			"local channel is not started")
	}
	if err := inbound.Validate(); err != nil {
		return err
	}
	return sink.Deliver(ctx, inbound)
}

// Send implements Channel. Local replies are streamed over the existing Local
// API SSE connection until M5-07 moves delivery to the outbox, so an
// unconfigured outbound transport fails closed instead of silently dropping.
func (c *LocalChannel) Send(ctx context.Context, envelope Envelope) (Receipt, error) {
	if ctx == nil {
		return Receipt{}, NewError(ErrorCodeInternal, "gateway.local_channel", "context is nil")
	}
	if err := envelope.Validate(); err != nil {
		return Receipt{}, err
	}
	if envelope.Direction != DirectionOutbound {
		return Receipt{}, NewError(ErrorCodeInvalidEnvelope, "gateway.local_channel",
			"only outbound envelopes can be sent")
	}
	if c.outbound == nil {
		return Receipt{}, &ChannelError{
			Kind:    ChannelErrorUnsupported,
			Message: "local outbound delivery is served by the Local API event stream",
		}
	}
	receipt, err := c.outbound(ctx, envelope)
	if err != nil {
		return Receipt{}, err
	}
	if len(receipt.MessageIDs) == 0 {
		receipt.MessageIDs = []string{envelope.EventID}
	}
	return receipt, nil
}

func newLocalMessageID() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return "loc_" + hex.EncodeToString(buf[:]), nil
}
