package gateway

import (
	"context"
	"fmt"
	"strings"
	"time"

	"shelton/internal/model"
	"shelton/internal/session"
)

// SubagentNotice is one completed batch on its way back to the parent session.
// It is produced by internal/subagent after every task in the batch reached a
// terminal state; the text is already ordered by task_index and contains only
// per-task summaries.
type SubagentNotice struct {
	// BatchID identifies the completed batch. It is the origin platform
	// message id and part of the default idempotency key.
	BatchID string
	// ParentSessionID is the session segment the notice is appended to.
	ParentSessionID string
	// ParentSessionKey is the canonical gateway session key of that parent
	// session. The gateway uses it to resolve the (system-owned) binding.
	ParentSessionKey string
	// CompletedAt is the batch completion time. Zero selects the router clock.
	CompletedAt time.Time
	// Text is the user-visible batch summary.
	Text string
	// IdempotencyKey overrides the stable default. A retry after a restart must
	// use the same key so the inbox row is reused, never duplicated.
	IdempotencyKey string
}

// SubagentResult is the optional external mirror of a completed batch. A
// caller that decides to notify the parent's external route supplies the
// delivery target; the gateway resolves the binding and writes the outbox row.
type SubagentResult struct {
	BatchID          string
	ParentSessionKey string
	CompletedAt      time.Time
	Text             string
	Delivery         DeliveryTarget
	IdempotencyKey   string
}

// SubagentNoticeSink appends an admitted notice to the parent session. It must
// be idempotent per batch: after a crash the same notice is presented again
// until the batch is durably marked delivered, and a second call must not write
// the messages twice.
type SubagentNoticeSink interface {
	DeliverSubagentNotice(ctx context.Context, notice SubagentNotice) (bool, error)
}

// SubagentOriginRouterOptions configures the gateway-side path for the
// subagent internal origin. Channel is the internal channel name (`subagent`);
// ExternalID is the stable system identity within that channel. Outbox is
// optional and only needed for external result delivery.
type SubagentOriginRouterOptions struct {
	Channel      string
	ExternalID   string
	AgentProfile string
	Principals   PrincipalResolver
	Bindings     BindingResolver
	Inbox        *InboxManager
	Outbox       OutboundDelivery
	Sink         SubagentNoticeSink
	Now          func() time.Time
}

// SubagentOriginRouter takes over the two edges of a subagent batch: the
// completion notice entering the parent session and the optional result leaving
// for an external channel. It never sends directly and never runs the child
// turn: the worker pool, isolated toolsets, summaries and cancellation remain
// in internal/subagent (design.md §26.7.2).
type SubagentOriginRouter struct {
	channel      string
	externalID   string
	agentProfile string
	principals   PrincipalResolver
	bindings     BindingResolver
	inbox        *InboxManager
	outbox       OutboundDelivery
	sink         SubagentNoticeSink
	now          func() time.Time
}

// subagentInboxAdvance is the §26.8 path from any live pre-dispatch state to
// running. Unknown rows skip this path because the frozen table only allows
// unknown -> terminal; the sink itself is idempotent, so delivery can proceed
// and close the row directly as completed.
var subagentInboxAdvance = map[string][]string{
	model.GatewayInboxReceived: {
		model.GatewayInboxAdmitted, model.GatewayInboxQueued,
		model.GatewayInboxDispatched, model.GatewayInboxRunning,
	},
	model.GatewayInboxAdmitted: {
		model.GatewayInboxQueued, model.GatewayInboxDispatched,
		model.GatewayInboxRunning,
	},
	model.GatewayInboxQueued: {
		model.GatewayInboxDispatched, model.GatewayInboxRunning,
	},
	model.GatewayInboxDispatched: {model.GatewayInboxRunning},
	model.GatewayInboxRunning:    nil,
}

const (
	// subagentTransitionTimeout bounds the state write that records a failed
	// notice delivery after the caller's context may already be gone.
	subagentTransitionTimeout = 10 * time.Second
)

// NewSubagentOriginRouter validates options. A zero AgentProfile selects
// "default".
func NewSubagentOriginRouter(options SubagentOriginRouterOptions) (*SubagentOriginRouter, error) {
	const op = "gateway.subagent_origin"
	channel := strings.TrimSpace(options.Channel)
	if !validChannelName(channel) {
		return nil, NewError(ErrorCodeInvalidEnvelope, op, "channel is invalid")
	}
	externalID := strings.TrimSpace(options.ExternalID)
	if !validMachineText(externalID, 1, maxPeerBytes) {
		return nil, NewError(ErrorCodeInvalidEnvelope, op, "external id is invalid")
	}
	if options.Principals == nil || options.Bindings == nil || options.Inbox == nil || options.Sink == nil {
		return nil, NewError(ErrorCodeInternal, op, "subagent origin dependencies are required")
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
	return &SubagentOriginRouter{
		channel:      channel,
		externalID:   externalID,
		agentProfile: agentProfile,
		principals:   options.Principals,
		bindings:     options.Bindings,
		inbox:        options.Inbox,
		outbox:       options.Outbox,
		sink:         options.Sink,
		now:          now,
	}, nil
}

// DeliverNotice admits one batch notice through the durable inbox, appends it
// to the parent session, and closes the inbox row. Replaying the same batch
// reuses the inbox row (idempotency key `subagent:<batch id>:notice`) and the
// sink re-checks the batch's delivered marker, so a restart cannot duplicate
// the parent-session messages.
//
// A row left running by a crash is reconciled by InboxManager.Recover at
// startup: it becomes unknown and the next call delivers through the sink and
// closes it as completed.
func (r *SubagentOriginRouter) DeliverNotice(ctx context.Context, notice SubagentNotice) (bool, error) {
	const op = "gateway.subagent_origin.deliver"
	if ctx == nil {
		return false, NewError(ErrorCodeInternal, op, "context is nil")
	}
	if r == nil {
		return false, NewError(ErrorCodeInternal, op, "router is nil")
	}
	if err := ctx.Err(); err != nil {
		return false, WrapError(ErrorCodeInternal, op, "context canceled", err)
	}
	normalized, err := r.normalizeNotice(notice, op)
	if err != nil {
		return false, err
	}
	_, item, err := r.enqueueNotice(ctx, normalized, op)
	if err != nil {
		return false, err
	}
	return r.deliverEnqueued(ctx, item, normalized, op)
}

// EnqueueResult validates one completed batch, resolves the system principal
// and the parent session binding, and persists the outbound subagent_event in
// the outbox. Re-enqueuing the same batch returns the canonical outbox row id.
func (r *SubagentOriginRouter) EnqueueResult(ctx context.Context, result SubagentResult) (Envelope, string, error) {
	const op = "gateway.subagent_origin.enqueue_result"
	if ctx == nil {
		return Envelope{}, "", NewError(ErrorCodeInternal, op, "context is nil")
	}
	if r == nil {
		return Envelope{}, "", NewError(ErrorCodeInternal, op, "router is nil")
	}
	if err := ctx.Err(); err != nil {
		return Envelope{}, "", WrapError(ErrorCodeInternal, op, "context canceled", err)
	}
	if r.outbox == nil {
		return Envelope{}, "", NewError(ErrorCodeInternal, op, "subagent result outbox is not configured")
	}
	batchID := strings.TrimSpace(result.BatchID)
	if !validMachineText(batchID, 1, maxPeerBytes) {
		return Envelope{}, "", NewError(ErrorCodeInvalidEnvelope, op, "batch id is invalid")
	}
	parentKey := strings.TrimSpace(result.ParentSessionKey)
	if err := session.ValidateKey(parentKey); err != nil {
		return Envelope{}, "", WrapError(ErrorCodeInvalidEnvelope, op,
			"parent session key is invalid", err)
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
		Peer:              parentKey,
		PlatformMessageID: batchID,
		ReceivedAt:        completed,
	}
	principal, binding, err := r.resolveInternal(ctx, origin, parentKey, op)
	if err != nil {
		return Envelope{}, "", err
	}

	idempotencyKey := strings.TrimSpace(result.IdempotencyKey)
	if idempotencyKey == "" {
		idempotencyKey = fmt.Sprintf("%s:%s:delivery", r.channel, batchID)
	}
	eventID, err := NewEventID()
	if err != nil {
		return Envelope{}, "", err
	}
	envelope := Envelope{
		EventID:        eventID,
		IdempotencyKey: idempotencyKey,
		Direction:      DirectionOutbound,
		Kind:           KindSubagentEvent,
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

func (r *SubagentOriginRouter) normalizeNotice(notice SubagentNotice, op string) (SubagentNotice, error) {
	notice.BatchID = strings.TrimSpace(notice.BatchID)
	if !validMachineText(notice.BatchID, 1, maxPeerBytes) {
		return SubagentNotice{}, NewError(ErrorCodeInvalidEnvelope, op, "batch id is invalid")
	}
	notice.ParentSessionID = strings.TrimSpace(notice.ParentSessionID)
	if !validMachineText(notice.ParentSessionID, 1, maxPeerBytes) {
		return SubagentNotice{}, NewError(ErrorCodeInvalidEnvelope, op, "parent session id is invalid")
	}
	notice.ParentSessionKey = strings.TrimSpace(notice.ParentSessionKey)
	if err := session.ValidateKey(notice.ParentSessionKey); err != nil {
		return SubagentNotice{}, WrapError(ErrorCodeInvalidEnvelope, op,
			"parent session key is invalid", err)
	}
	// The sink writes the notice into the parent session, so it must receive the
	// same sanitized text that the persisted envelope carries.
	notice.Text = sanitizeInternalText(notice.Text, internalMaxTextBytes)
	if notice.CompletedAt.IsZero() {
		notice.CompletedAt = r.now()
	}
	notice.CompletedAt = notice.CompletedAt.UTC().Truncate(time.Second)
	return notice, nil
}

// enqueueNotice persists the internal subagent_event envelope. A replay with
// the same idempotency key returns the canonical inbox row, whatever its
// current status; the caller continues from that status.
func (r *SubagentOriginRouter) enqueueNotice(ctx context.Context, notice SubagentNotice,
	op string,
) (Envelope, model.GatewayInbox, error) {
	origin := Origin{
		Channel:           r.channel,
		ChannelKind:       ChannelInternal,
		Peer:              notice.ParentSessionKey,
		PlatformMessageID: notice.BatchID,
		ReceivedAt:        notice.CompletedAt,
	}
	principal, binding, err := r.resolveInternal(ctx, origin, notice.ParentSessionKey, op)
	if err != nil {
		return Envelope{}, model.GatewayInbox{}, err
	}
	idempotencyKey := strings.TrimSpace(notice.IdempotencyKey)
	if idempotencyKey == "" {
		idempotencyKey = fmt.Sprintf("%s:%s:notice", r.channel, notice.BatchID)
	}
	eventID, err := NewEventID()
	if err != nil {
		return Envelope{}, model.GatewayInbox{}, err
	}
	envelope := Envelope{
		EventID:        eventID,
		IdempotencyKey: idempotencyKey,
		Direction:      DirectionInternal,
		Kind:           KindSubagentEvent,
		Origin:         origin,
		Principal:      principal,
		Target: Target{
			BindingID:    binding.ID,
			SessionKey:   binding.SessionKey,
			AgentProfile: binding.AgentProfile,
			Delivery: DeliveryTarget{
				Channel: r.channel,
				Peer:    notice.ParentSessionKey,
			},
		},
		Content: Content{Text: sanitizeInternalText(notice.Text, internalMaxTextBytes)},
		Capabilities: Capabilities{
			MaxTextLength: internalMaxTextBytes,
		},
	}
	if err := envelope.Validate(); err != nil {
		return Envelope{}, model.GatewayInbox{}, err
	}
	item, _, err := r.inbox.Enqueue(ctx, envelope, InboxPriorityForKind(envelope.Kind))
	if err != nil {
		return Envelope{}, model.GatewayInbox{}, err
	}
	return envelope, item, nil
}

// resolveInternal resolves the system principal and the session binding for an
// internal origin event. The principal is re-checked here so a resolver
// regression can never turn a subagent event into a user or service event, and
// the binding must map onto the exact parent session key.
func (r *SubagentOriginRouter) resolveInternal(ctx context.Context, origin Origin,
	parentSessionKey, op string,
) (Principal, Binding, error) {
	principal, err := r.principals.Resolve(ctx, PrincipalClaims{
		Channel:    r.channel,
		ExternalID: r.externalID,
		AuthKind:   AuthInternal,
	}, origin)
	if err != nil {
		return Principal{}, Binding{}, err
	}
	// Defense in depth: internal origins must never inherit a user or service
	// principal. The system principal has empty scopes in the resolver and
	// therefore cannot approve high-risk actions.
	if principal.Kind != PrincipalSystem || principal.Trust != TrustService {
		return Principal{}, Binding{}, NewError(ErrorCodeUnauthorized, op,
			"subagent origin did not resolve to a system principal")
	}
	binding, err := r.bindings.Resolve(ctx, principal, origin)
	if err != nil {
		return Principal{}, Binding{}, err
	}
	if binding.Status != BindingActive || binding.PrincipalID != principal.ID ||
		binding.Channel != r.channel {
		return Principal{}, Binding{}, NewError(ErrorCodeUnauthorized, op,
			"subagent origin binding is not usable")
	}
	if binding.SessionKey != parentSessionKey {
		return Principal{}, Binding{}, NewError(ErrorCodeUnauthorized, op,
			"subagent origin binding does not map to the parent session")
	}
	return principal, binding, nil
}

// deliverEnqueued advances the durable row and invokes the sink. It is safe to
// call against rows restored from a previous process: completed rows are
// idempotent no-ops, unknown rows deliver once more (the sink dedupes by batch)
// and close directly as completed.
func (r *SubagentOriginRouter) deliverEnqueued(ctx context.Context, item model.GatewayInbox,
	notice SubagentNotice, op string,
) (bool, error) {
	switch item.Status {
	case model.GatewayInboxCompleted:
		return false, nil
	case model.GatewayInboxRejected, model.GatewayInboxExpired,
		model.GatewayInboxCancelled, model.GatewayInboxFailed:
		return false, NewError(ErrorCodeInvalidTransition, op,
			fmt.Sprintf("subagent notice inbox row is %s", item.Status))
	}

	unknown := item.Status == model.GatewayInboxUnknown
	if !unknown {
		advanced, err := r.advanceToRunning(ctx, item, op)
		if err != nil {
			return false, err
		}
		item = advanced
	}

	delivered, err := r.sink.DeliverSubagentNotice(ctx, notice)
	if err != nil {
		if !unknown {
			// The sink may have partially succeeded; record the ambiguous
			// outcome instead of retrying inside this call.
			r.transitionAfterFailure(ctx, item, err)
		}
		return false, err
	}
	if _, err := r.inbox.Transition(ctx, item.ID, item.Status,
		model.GatewayInboxCompleted, "", "", ""); err != nil {
		return false, err
	}
	return delivered, nil
}

func (r *SubagentOriginRouter) advanceToRunning(ctx context.Context, item model.GatewayInbox,
	op string,
) (model.GatewayInbox, error) {
	steps, ok := subagentInboxAdvance[item.Status]
	if !ok {
		return item, NewError(ErrorCodeInvalidTransition, op,
			fmt.Sprintf("unexpected subagent notice inbox status %q", item.Status))
	}
	for _, to := range steps {
		next, err := r.inbox.Transition(ctx, item.ID, item.Status, to, "", "", "")
		if err != nil {
			return item, err
		}
		item = next
	}
	return item, nil
}

// transitionAfterFailure records running -> unknown. A fresh context is used so
// a canceled turn cannot lose the ambiguous outcome.
func (r *SubagentOriginRouter) transitionAfterFailure(ctx context.Context, item model.GatewayInbox, cause error) {
	transitionCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), subagentTransitionTimeout)
	defer cancel()
	_, _ = r.inbox.Transition(transitionCtx, item.ID, item.Status,
		model.GatewayInboxUnknown, "", "sink_error", cause.Error())
}
