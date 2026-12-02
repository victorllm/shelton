package gateway

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// InternalResult is one completed result produced by a trusted internal origin
// such as cron or a subagent. The gateway, not the origin, resolves the system
// principal, the job-scoped binding and the durable outbox row.
type InternalResult struct {
	// JobID identifies the job that produced the result. It is the origin peer.
	JobID string
	// RunID identifies this execution. It is the origin platform message id and
	// part of the default idempotency key.
	RunID string
	// CompletedAt is the finishing time. Zero selects the router's clock.
	CompletedAt time.Time
	// Text is the user-visible result. It is sanitized and bounded before it is
	// placed in an Envelope.
	Text string
	// Delivery is the external or local target recorded on the job.
	Delivery DeliveryTarget
	// IdempotencyKey overrides the stable default. Recovery must pass the same
	// value as the live delivery attempt so a restart cannot duplicate a send.
	IdempotencyKey string
}

// InternalOriginRouterOptions configures the gateway-side path for internal
// origins. Channel is the internal channel name (`cron`); ExternalID is the
// stable system identity within that channel.
type InternalOriginRouterOptions struct {
	Channel      string
	ExternalID   string
	AgentProfile string
	Principals   PrincipalResolver
	Bindings     BindingResolver
	Outbox       OutboundDelivery
	Now          func() time.Time
}

// InternalOriginRouter turns a completed internal job into an outbound
// job_event Envelope and writes it to the outbox. It never sends directly:
// delivery is the outbox worker's job (design.md §26.7.2).
type InternalOriginRouter struct {
	channel      string
	externalID   string
	agentProfile string
	principals   PrincipalResolver
	bindings     BindingResolver
	outbox       OutboundDelivery
	now          func() time.Time
}

const (
	internalTextTruncatedMarker = "\n...[truncated]..."
	// internalMaxTextBytes matches the Envelope content.text limit.
	internalMaxTextBytes = 64 * 1024
)

// NewInternalOriginRouter validates options. zero AgentProfile selects
// "default".
func NewInternalOriginRouter(options InternalOriginRouterOptions) (*InternalOriginRouter, error) {
	const op = "gateway.internal_origin"
	channel := strings.TrimSpace(options.Channel)
	if !validChannelName(channel) {
		return nil, NewError(ErrorCodeInvalidEnvelope, op, "channel is invalid")
	}
	externalID := strings.TrimSpace(options.ExternalID)
	if !validMachineText(externalID, 1, maxPeerBytes) {
		return nil, NewError(ErrorCodeInvalidEnvelope, op, "external id is invalid")
	}
	if options.Principals == nil || options.Bindings == nil || options.Outbox == nil {
		return nil, NewError(ErrorCodeInternal, op, "internal origin dependencies are required")
	}
	agentProfile := strings.TrimSpace(options.AgentProfile)
	if agentProfile == "" {
		agentProfile = "default"
	}
	if !validMachineText(agentProfile, 1, maxAgentProfileBytes) {
		return nil, NewError(ErrorCodeInvalidEnvelope, op, "agent profile is invalid")
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	return &InternalOriginRouter{
		channel:      channel,
		externalID:   externalID,
		agentProfile: agentProfile,
		principals:   options.Principals,
		bindings:     options.Bindings,
		outbox:       options.Outbox,
		now:          now,
	}, nil
}

// EnqueueResult validates one completed result, resolves the system principal
// and the job-scoped binding, and persists the outbound Envelope in the
// outbox. It returns the envelope and the durable outbox id. Re-enqueuing the
// same job/run pair returns the canonical outbox row's id without scheduling a
// second send.
func (r *InternalOriginRouter) EnqueueResult(ctx context.Context, result InternalResult) (Envelope, string, error) {
	const op = "gateway.internal_origin.enqueue"
	if ctx == nil {
		return Envelope{}, "", NewError(ErrorCodeInternal, op, "context is nil")
	}
	if r == nil {
		return Envelope{}, "", NewError(ErrorCodeInternal, op, "router is nil")
	}
	if err := ctx.Err(); err != nil {
		return Envelope{}, "", WrapError(ErrorCodeInternal, op, "context canceled", err)
	}
	if !validMachineText(result.JobID, 1, maxPeerBytes) {
		return Envelope{}, "", NewError(ErrorCodeInvalidEnvelope, op, "job id is invalid")
	}
	if !validMachineText(result.RunID, 1, maxPlatformMessageBytes) {
		return Envelope{}, "", NewError(ErrorCodeInvalidEnvelope, op, "run id is invalid")
	}
	if err := result.Delivery.Validate(); err != nil {
		return Envelope{}, "", err
	}
	completed := result.CompletedAt
	if completed.IsZero() {
		completed = r.now()
	}
	completed = completed.UTC().Truncate(time.Second)

	origin := Origin{
		Channel:           r.channel,
		ChannelKind:       ChannelInternal,
		Peer:              result.JobID,
		PlatformMessageID: result.RunID,
		ReceivedAt:        completed,
	}
	principal, err := r.principals.Resolve(ctx, PrincipalClaims{
		Channel:    r.channel,
		ExternalID: r.externalID,
		AuthKind:   AuthInternal,
	}, origin)
	if err != nil {
		return Envelope{}, "", err
	}
	// Defense in depth: an internal origin must never inherit a user or service
	// principal. The system principal gets an empty scope set from the resolver
	// and therefore cannot approve high-risk actions.
	if principal.Kind != PrincipalSystem || principal.Trust != TrustService {
		return Envelope{}, "", NewError(ErrorCodeUnauthorized, op,
			"internal origin did not resolve to a system principal")
	}
	binding, err := r.bindings.Resolve(ctx, principal, origin)
	if err != nil {
		return Envelope{}, "", err
	}
	if binding.Status != BindingActive || binding.PrincipalID != principal.ID ||
		binding.Channel != r.channel {
		return Envelope{}, "", NewError(ErrorCodeUnauthorized, op,
			"internal origin binding is not usable")
	}

	idempotencyKey := strings.TrimSpace(result.IdempotencyKey)
	if idempotencyKey == "" {
		idempotencyKey = fmt.Sprintf("%s:%s:%s:delivery", r.channel, result.JobID, result.RunID)
	}
	eventID, err := NewEventID()
	if err != nil {
		return Envelope{}, "", err
	}
	envelope := Envelope{
		EventID:        eventID,
		IdempotencyKey: idempotencyKey,
		Direction:      DirectionOutbound,
		Kind:           KindJobEvent,
		Origin:         origin,
		Principal:      principal,
		Target: Target{
			BindingID:    binding.ID,
			SessionKey:   binding.SessionKey,
			AgentProfile: binding.AgentProfile,
			Delivery:     result.Delivery,
		},
		Content: Content{Text: sanitizeInternalText(result.Text, internalMaxTextBytes)},
		Capabilities: Capabilities{
			MaxTextLength: internalMaxTextBytes,
		},
	}
	if err := envelope.Validate(); err != nil {
		return Envelope{}, "", err
	}
	outboxID, err := r.outbox.Enqueue(ctx, envelope)
	if err != nil {
		return Envelope{}, "", err
	}
	return envelope, outboxID, nil
}

// sanitizeInternalText makes executor output safe for an Envelope. Content.text
// must be valid UTF-8 with no NUL or disallowed control characters, and the
// envelope limit is 64 KiB. Oversized output is truncated on a rune boundary
// and marked, never silently cut mid-rune.
func sanitizeInternalText(text string, limit int) string {
	if limit <= len(internalTextTruncatedMarker) {
		limit = len(internalTextTruncatedMarker)
	}
	text = strings.ToValidUTF8(text, "�")
	var builder strings.Builder
	if len(text) < limit {
		builder.Grow(len(text))
	} else {
		builder.Grow(limit)
	}
	truncated := false
	for _, r := range text {
		if r == 0 || r == 0x7f || (r < 0x20 && r != '\n' && r != '\t' && r != '\r') {
			continue
		}
		size := utf8.RuneLen(r)
		if size < 0 {
			size = len(string(utf8.RuneError))
		}
		if builder.Len()+size > limit {
			truncated = true
			break
		}
		builder.WriteRune(r)
	}
	if !truncated {
		return builder.String()
	}
	keep := limit - len(internalTextTruncatedMarker)
	prefix := trimToValidUTF8(builder.String(), keep)
	return prefix + internalTextTruncatedMarker
}

func trimToValidUTF8(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	value = value[:limit]
	for len(value) > 0 && !utf8.ValidString(value) {
		value = value[:len(value)-1]
	}
	return value
}
