package gateway

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ChannelKind classifies a control-plane event source (design.md §26.7).
type ChannelKind string

const (
	ChannelExternal ChannelKind = "external"
	ChannelLocal    ChannelKind = "local"
	ChannelInternal ChannelKind = "internal"
)

// Valid reports whether the kind is one the control plane understands.
func (k ChannelKind) Valid() bool {
	switch k {
	case ChannelExternal, ChannelLocal, ChannelInternal:
		return true
	default:
		return false
	}
}

// Inbound is an event as observed by a Channel, before the gateway has
// verified the principal and resolved a binding. Claims are evidence, not
// identity: only a PrincipalResolver may turn them into a Principal.
type Inbound struct {
	IdempotencyKey string          `json:"idempotency_key,omitempty"`
	Kind           EnvelopeKind    `json:"kind"`
	Origin         Origin          `json:"origin"`
	Claims         PrincipalClaims `json:"claims"`
	Content        Content         `json:"content"`
	Capabilities   Capabilities    `json:"capabilities"`
	Trace          Trace           `json:"trace,omitempty"`
	RawRef         string          `json:"raw_ref,omitempty"`
}

// InboundEventSink receives a normalized inbound event. Deliver must return an
// error when the event was not durably accepted so the channel can withhold its
// platform acknowledgement.
type InboundEventSink interface {
	Deliver(ctx context.Context, inbound Inbound) error
}

// InboundEventSinkFunc adapts a function to InboundEventSink.
type InboundEventSinkFunc func(ctx context.Context, inbound Inbound) error

// Deliver implements InboundEventSink.
func (f InboundEventSinkFunc) Deliver(ctx context.Context, inbound Inbound) error {
	return f(ctx, inbound)
}

// EventSource is the lifecycle contract shared by external/local channels and
// internal origins. Implementations must not write the Store, call the runtime
// or parse business commands.
type EventSource interface {
	Name() string
	Kind() ChannelKind
	Start(ctx context.Context, sink InboundEventSink) error
	Stop(ctx context.Context) error
}

// InternalOrigin is cron/subagent/system. It produces inbound events but never
// sends messages; delivery is resolved by the gateway and written to the
// outbox.
type InternalOrigin interface {
	EventSource
}

// Channel is an external or local event source that can also deliver outbound
// envelopes. Start returns once the channel is receiving; Stop stops new
// inbound events and leaves queued outbox rows for the next start.
type Channel interface {
	EventSource
	Capabilities() Capabilities
	Send(ctx context.Context, envelope Envelope) (Receipt, error)
	Health() Health
}

// HealthStatus is a channel's current ability to receive and send.
type HealthStatus string

const (
	HealthHealthy     HealthStatus = "healthy"
	HealthDegraded    HealthStatus = "degraded"
	HealthUnavailable HealthStatus = "unavailable"
)

// Valid reports whether the status is known.
func (s HealthStatus) Valid() bool {
	switch s {
	case HealthHealthy, HealthDegraded, HealthUnavailable:
		return true
	default:
		return false
	}
}

// Health is a channel's connection, authentication and rate-limit health.
type Health struct {
	Status HealthStatus `json:"status"`
	Detail string       `json:"detail,omitempty"`
	// RetryAfter is advisory and is not serialized.
	RetryAfter time.Duration `json:"-"`
	CheckedAt  time.Time     `json:"checked_at,omitempty"`
}

// Healthy reports whether the channel can currently send.
func (h Health) Healthy() bool {
	return h.Status == HealthHealthy
}

// Validate checks the health snapshot. An empty status is invalid.
func (h Health) Validate() error {
	if !h.Status.Valid() {
		return NewError(ErrorCodeInternal, "gateway.channel", fmt.Sprintf("invalid health status %q", h.Status))
	}
	if h.RetryAfter < 0 {
		return NewError(ErrorCodeInternal, "gateway.channel", "negative health retry delay")
	}
	if !h.CheckedAt.IsZero() {
		if _, offset := h.CheckedAt.Zone(); offset != 0 {
			return NewError(ErrorCodeInternal, "gateway.channel", "health timestamp must be UTC")
		}
	}
	return nil
}

// ChannelErrorKind classifies a Send failure so the outbox can choose retry,
// dead-letter or reconciliation without knowing platform error types.
type ChannelErrorKind string

const (
	ChannelErrorRetryable   ChannelErrorKind = "retryable"
	ChannelErrorPermanent   ChannelErrorKind = "permanent"
	ChannelErrorRateLimited ChannelErrorKind = "rate_limited"
	ChannelErrorUnsupported ChannelErrorKind = "unsupported"
	ChannelErrorUnknown     ChannelErrorKind = "unknown"
)

// Valid reports whether the classification is known.
func (k ChannelErrorKind) Valid() bool {
	switch k {
	case ChannelErrorRetryable, ChannelErrorPermanent, ChannelErrorRateLimited,
		ChannelErrorUnsupported, ChannelErrorUnknown:
		return true
	default:
		return false
	}
}

// ChannelError is a classified channel failure. Cause is preserved for
// inspection but is deliberately omitted from Error() because platform errors
// can contain credentials. Message must be safe to log.
type ChannelError struct {
	Kind            ChannelErrorKind
	Message         string
	RetryAfterDelay time.Duration
	Cause           error
}

// Error implements error without rendering the underlying cause.
func (e *ChannelError) Error() string {
	if e == nil {
		return ""
	}
	message := e.Message
	if message == "" {
		message = "channel operation failed"
	}
	return string(e.Kind) + ": " + message
}

// Unwrap exposes the cause for errors.Is/As classification only.
func (e *ChannelError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// Retryable implements the existing delivery retry classifier.
func (e *ChannelError) Retryable() bool {
	if e == nil {
		return false
	}
	return e.Kind == ChannelErrorRetryable || e.Kind == ChannelErrorRateLimited
}

// RetryAfter returns the server-provided delay, if any.
func (e *ChannelError) RetryAfter() time.Duration {
	if e == nil {
		return 0
	}
	return e.RetryAfterDelay
}

// ErrorCode maps the channel classification to a gateway control-plane code.
func (e *ChannelError) ErrorCode() ErrorCode {
	if e == nil {
		return ErrorCodeInternal
	}
	switch e.Kind {
	case ChannelErrorRetryable:
		return ErrorCodeChannelUnavailable
	case ChannelErrorPermanent:
		return ErrorCodeDeliveryFailed
	case ChannelErrorRateLimited:
		return ErrorCodeRateLimited
	case ChannelErrorUnsupported:
		return ErrorCodeUnsupported
	case ChannelErrorUnknown:
		return ErrorCodeDeliveryUnknown
	default:
		return ErrorCodeInternal
	}
}

// NewChannelError constructs a classified channel error.
func NewChannelError(kind ChannelErrorKind, message string, cause error) error {
	return &ChannelError{Kind: kind, Message: message, Cause: cause}
}

// ChannelErrorCode returns the gateway code for a channel failure, defaulting to
// GATEWAY_INTERNAL for unclassified errors.
func ChannelErrorCode(err error) ErrorCode {
	var channelErr *ChannelError
	if errors.As(err, &channelErr) {
		return channelErr.ErrorCode()
	}
	if err == nil {
		return ""
	}
	return ErrorCodeInternal
}
