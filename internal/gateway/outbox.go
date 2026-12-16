package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"shelton/internal/model"
)

// replayKeyPrefix marks a replayed delivery attempt so an ambiguous replay is
// never replayed again, which would create an unbounded retry chain.
const replayKeyPrefix = "replay_"

// Outbox defaults from design.md §26.18.4. Callers may tighten or widen them,
// but the state machine and lease semantics cannot be disabled.
const (
	OutboxDefaultCapacity      = 10_000
	OutboxDefaultLease         = 60 * time.Second
	OutboxDefaultSendTimeout   = 30 * time.Second
	OutboxDefaultMaxAttempts   = 8
	OutboxDefaultBackoffBase   = time.Second
	OutboxDefaultBackoffCap    = 5 * time.Minute
	OutboxDefaultRetryAfterCap = 15 * time.Minute
	OutboxDefaultPollInterval  = time.Second
	OutboxDefaultRenewInterval = 20 * time.Second
)

// OutboxPriorityForKind maps an outbound envelope kind to the documented
// priority: approval/command above ordinary replies, cron/subagent bulk below
// them. Higher values are claimed first.
func OutboxPriorityForKind(kind EnvelopeKind) int {
	return InboxPriorityForKind(kind)
}

// OutboxStore is the persistence surface the outbox manager and worker need.
// It is declared on the consumer side so the gateway does not depend on a
// concrete store.
type OutboxStore interface {
	CreateGatewayOutbox(ctx context.Context, outbox model.GatewayOutbox, capacity int) (model.GatewayOutbox, bool, error)
	GatewayOutbox(ctx context.Context, id string) (model.GatewayOutbox, error)
	GatewayOutboxByIdempotencyKey(ctx context.Context, key string) (model.GatewayOutbox, error)
	GatewayOutboxDepth(ctx context.Context) (int64, error)
	GatewayOutboxCounts(ctx context.Context) (map[string]int64, error)
	ClaimGatewayOutbox(ctx context.Context, owner string, now time.Time, lease time.Duration) (model.GatewayOutbox, bool, error)
	RenewGatewayOutboxLease(ctx context.Context, id, owner string, now time.Time, lease time.Duration) error
	TransitionGatewayOutbox(ctx context.Context, id string, transition model.GatewayOutboxTransition, now time.Time) (model.GatewayOutbox, error)
	RecoverGatewayOutbox(ctx context.Context, now time.Time) (model.GatewayOutboxRecovery, error)
	ExpireGatewayOutboxLeases(ctx context.Context, now time.Time) (int64, error)
}

// OutboxManagerOptions configures durable outbound delivery. Zero values select
// the documented defaults.
type OutboxManagerOptions struct {
	Store         OutboxStore
	Capacity      int
	Lease         time.Duration
	MaxAttempts   int
	BackoffBase   time.Duration
	BackoffCap    time.Duration
	RetryAfterCap time.Duration
	Now           func() time.Time
}

// OutboxManager persists outbound envelopes before any send attempt and owns
// the guarded operations the worker needs. It implements OutboundDelivery:
// every platform send in the control plane must go through it first.
type OutboxManager struct {
	store         OutboxStore
	capacity      int
	lease         time.Duration
	maxAttempts   int
	backoffBase   time.Duration
	backoffCap    time.Duration
	retryAfterCap time.Duration
	now           func() time.Time
}

// NewOutboxManager validates options and applies defaults.
func NewOutboxManager(options OutboxManagerOptions) (*OutboxManager, error) {
	const op = "gateway.outbox_manager"
	if options.Store == nil {
		return nil, NewError(ErrorCodeInternal, op, "outbox store is required")
	}
	if options.Capacity < 0 || options.Lease < 0 || options.MaxAttempts < 0 ||
		options.MaxAttempts > 1000 || options.BackoffBase < 0 ||
		options.BackoffCap < 0 || options.RetryAfterCap < 0 {
		return nil, NewError(ErrorCodeInternal, op, "outbox options are invalid")
	}
	manager := &OutboxManager{
		store:         options.Store,
		capacity:      options.Capacity,
		lease:         options.Lease,
		maxAttempts:   options.MaxAttempts,
		backoffBase:   options.BackoffBase,
		backoffCap:    options.BackoffCap,
		retryAfterCap: options.RetryAfterCap,
		now:           options.Now,
	}
	if manager.capacity == 0 {
		manager.capacity = OutboxDefaultCapacity
	}
	if manager.lease == 0 {
		manager.lease = OutboxDefaultLease
	}
	if manager.maxAttempts == 0 {
		manager.maxAttempts = OutboxDefaultMaxAttempts
	}
	if manager.backoffBase == 0 {
		manager.backoffBase = OutboxDefaultBackoffBase
	}
	if manager.backoffCap == 0 {
		manager.backoffCap = OutboxDefaultBackoffCap
	}
	if manager.retryAfterCap == 0 {
		manager.retryAfterCap = OutboxDefaultRetryAfterCap
	}
	if manager.now == nil {
		manager.now = time.Now
	}
	return manager, nil
}

// Enqueue implements OutboundDelivery. It returns the durable outbox row id;
// replaying the same idempotency key returns the canonical row's id and never
// schedules a second send.
func (m *OutboxManager) Enqueue(ctx context.Context, envelope Envelope) (string, error) {
	record, _, err := m.EnqueueEnvelope(ctx, envelope)
	if err != nil {
		return "", err
	}
	return record.ID, nil
}

// EnqueueEnvelope persists one outbound envelope and reports whether an
// existing row already covered the same idempotency key.
func (m *OutboxManager) EnqueueEnvelope(ctx context.Context, envelope Envelope) (model.GatewayOutbox, bool, error) {
	const op = "gateway.outbox.enqueue"
	if err := envelope.Validate(); err != nil {
		return model.GatewayOutbox{}, false, err
	}
	if envelope.Direction != DirectionOutbound {
		return model.GatewayOutbox{}, false, NewError(ErrorCodeInvalidEnvelope, op,
			"outbox only accepts outbound envelopes")
	}
	payload, err := model.MarshalStable(envelope)
	if err != nil {
		return model.GatewayOutbox{}, false, WrapError(ErrorCodeInternal, op,
			"serialize envelope", err)
	}
	id, err := NewOutboxID()
	if err != nil {
		return model.GatewayOutbox{}, false, WrapError(ErrorCodeInternal, op,
			"generate outbox id", err)
	}
	now := m.now().UTC().Truncate(time.Second)
	record := model.GatewayOutbox{
		ID:             id,
		IdempotencyKey: envelope.IdempotencyKey,
		DeliveryID:     envelope.DeliveryID,
		EventID:        envelope.EventID,
		Channel:        envelope.Target.Delivery.Channel,
		AccountID:      envelope.Origin.Account,
		PeerID:         envelope.Target.Delivery.Peer,
		ThreadID:       envelope.Target.Delivery.Thread,
		BindingID:      envelope.Target.BindingID,
		SessionKey:     envelope.Target.SessionKey,
		Payload:        payload,
		Status:         model.GatewayOutboxPending,
		Priority:       OutboxPriorityForKind(envelope.Kind),
		Attempts:       0,
		MaxAttempts:    m.maxAttempts,
		Receipt:        []byte("{}"),
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	stored, duplicate, err := m.store.CreateGatewayOutbox(ctx, record, m.capacity)
	if err != nil {
		return model.GatewayOutbox{}, false, mapGatewayStoreError(op, err)
	}
	return stored, duplicate, nil
}

// Get loads one outbox row.
func (m *OutboxManager) Get(ctx context.Context, id string) (model.GatewayOutbox, error) {
	const op = "gateway.outbox.get"
	record, err := m.store.GatewayOutbox(ctx, id)
	if err != nil {
		return model.GatewayOutbox{}, mapGatewayStoreError(op, err)
	}
	return record, nil
}

// Claim leases the next ready row. ok=false means nothing is ready right now.
func (m *OutboxManager) Claim(ctx context.Context, owner string) (model.GatewayOutbox, bool, error) {
	const op = "gateway.outbox.claim"
	record, ok, err := m.store.ClaimGatewayOutbox(ctx, owner, m.now(), m.lease)
	if err != nil {
		return model.GatewayOutbox{}, false, mapGatewayStoreError(op, err)
	}
	return record, ok, nil
}

// Renew extends the lease held by owner.
func (m *OutboxManager) Renew(ctx context.Context, id, owner string) error {
	const op = "gateway.outbox.renew"
	if err := m.store.RenewGatewayOutboxLease(ctx, id, owner, m.now(), m.lease); err != nil {
		return mapGatewayStoreError(op, err)
	}
	return nil
}

// Transition applies one guarded state change. Error text is sanitized before
// persistence so control characters cannot enter the audit projection.
func (m *OutboxManager) Transition(ctx context.Context, id string, transition model.GatewayOutboxTransition) (model.GatewayOutbox, error) {
	const op = "gateway.outbox.transition"
	transition.ErrorCode = sanitizeInboxText(transition.ErrorCode, 64)
	transition.ErrorSummary = sanitizeInboxText(transition.ErrorSummary, 1024)
	record, err := m.store.TransitionGatewayOutbox(ctx, id, transition, m.now())
	if err != nil {
		return model.GatewayOutbox{}, mapGatewayStoreError(op, err)
	}
	return record, nil
}

// ResolveUnknown closes an unknown row after an operator or channel
// reconciliation decides what actually happened. Only ordinary message
// deliveries may be replayed automatically (ReplayUnknown); every other kind
// requires this explicit resolution because a second send is not safe.
func (m *OutboxManager) ResolveUnknown(ctx context.Context, id, resolution string, receipt Receipt, summary string) (model.GatewayOutbox, error) {
	const op = "gateway.outbox.resolve_unknown"
	switch resolution {
	case model.GatewayOutboxSent, model.GatewayOutboxFailed, model.GatewayOutboxDead:
	default:
		return model.GatewayOutbox{}, NewError(ErrorCodeInvalidTransition, op,
			"unknown outbox rows can only resolve to sent, failed or dead")
	}
	transition := model.GatewayOutboxTransition{
		From: model.GatewayOutboxUnknown,
		To:   resolution,
	}
	if resolution == model.GatewayOutboxSent {
		if err := receipt.Validate(); err != nil {
			return model.GatewayOutbox{}, WrapError(ErrorCodeInvalidEnvelope, op,
				"receipt is invalid", err)
		}
		raw, err := model.MarshalStable(receipt)
		if err != nil {
			return model.GatewayOutbox{}, WrapError(ErrorCodeInternal, op,
				"serialize receipt", err)
		}
		transition.Receipt = raw
	} else {
		transition.ErrorCode = "reconciled"
		if summary == "" {
			summary = "operator reconciled an unknown outbox delivery"
		}
		transition.ErrorSummary = summary
	}
	return m.Transition(ctx, id, transition)
}

// ReplayUnknown enqueues one new delivery attempt for an unknown ordinary
// message (design.md §26.18.4 permits at-least-once retry only for `message`).
// The original row stays unknown: the platform may already have accepted it.
// The replay key is derived deterministically from the original row, so repeated
// recovery passes never enqueue a second replay. The new row carries an audit
// marker (replay_duplicate_risk) and the creation event records it.
func (m *OutboxManager) ReplayUnknown(ctx context.Context, id string) (model.GatewayOutbox, bool, error) {
	const op = "gateway.outbox.replay_unknown"
	item, err := m.store.GatewayOutbox(ctx, id)
	if err != nil {
		return model.GatewayOutbox{}, false, mapGatewayStoreError(op, err)
	}
	if item.Status != model.GatewayOutboxUnknown {
		return model.GatewayOutbox{}, false, NewError(ErrorCodeInvalidTransition, op,
			"only unknown outbox rows can be replayed")
	}
	if strings.HasPrefix(item.IdempotencyKey, replayKeyPrefix) {
		return model.GatewayOutbox{}, false, NewError(ErrorCodeUnsupported, op,
			"a replayed delivery attempt is never replayed again")
	}
	envelope, err := DecodeOutboxEnvelope(item)
	if err != nil {
		return model.GatewayOutbox{}, false, WrapError(ErrorCodeInvalidEnvelope, op,
			"stored outbound envelope is invalid", err)
	}
	if envelope.Kind != KindMessage {
		return model.GatewayOutbox{}, false, NewError(ErrorCodeUnsupported, op,
			"only message deliveries may be replayed at least once")
	}
	replayID, err := NewOutboxID()
	if err != nil {
		return model.GatewayOutbox{}, false, WrapError(ErrorCodeInternal, op,
			"generate outbox id", err)
	}
	maxAttempts := item.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = m.maxAttempts
	}
	now := m.now().UTC().Truncate(time.Second)
	record := model.GatewayOutbox{
		ID:             replayID,
		IdempotencyKey: replayIdempotencyKey(item.ID),
		DeliveryID:     item.DeliveryID,
		EventID:        item.EventID,
		Channel:        item.Channel,
		AccountID:      item.AccountID,
		PeerID:         item.PeerID,
		ThreadID:       item.ThreadID,
		BindingID:      item.BindingID,
		SessionKey:     item.SessionKey,
		Payload:        item.Payload,
		Status:         model.GatewayOutboxPending,
		Priority:       item.Priority,
		MaxAttempts:    maxAttempts,
		ErrorCode:      "replay_duplicate_risk",
		ErrorSummary:   "at-least-once replay of an unknown send; duplicate delivery is possible",
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	stored, duplicate, err := m.store.CreateGatewayOutbox(ctx, record, m.capacity)
	if err != nil {
		return model.GatewayOutbox{}, false, mapGatewayStoreError(op, err)
	}
	return stored, !duplicate, nil
}

// replayIdempotencyKey is stable for one original row and fits the 256-byte
// idempotency key bound (replay_, 32 hex chars).
func replayIdempotencyKey(originalID string) string {
	sum := sha256.Sum256([]byte(originalID))
	return replayKeyPrefix + hex.EncodeToString(sum[:16])
}

// Recover reclassifies rows orphaned by a previous process. It must run before
// workers start.
func (m *OutboxManager) Recover(ctx context.Context) (model.GatewayOutboxRecovery, error) {
	const op = "gateway.outbox.recover"
	recovery, err := m.store.RecoverGatewayOutbox(ctx, m.now())
	if err != nil {
		return model.GatewayOutboxRecovery{}, mapGatewayStoreError(op, err)
	}
	return recovery, nil
}

// ExpireLeases reaps sending leases that passed their deadline without renewal.
func (m *OutboxManager) ExpireLeases(ctx context.Context) (int64, error) {
	const op = "gateway.outbox.expire_leases"
	expired, err := m.store.ExpireGatewayOutboxLeases(ctx, m.now())
	if err != nil {
		return 0, mapGatewayStoreError(op, err)
	}
	return expired, nil
}

// Depth returns the number of rows that can still be dispatched or reconciled.
func (m *OutboxManager) Depth(ctx context.Context) (int64, error) {
	const op = "gateway.outbox.depth"
	depth, err := m.store.GatewayOutboxDepth(ctx)
	if err != nil {
		return 0, mapGatewayStoreError(op, err)
	}
	return depth, nil
}

// Counts returns the per-status backlog so dead letters and unknown sends are
// observable from status surfaces.
func (m *OutboxManager) Counts(ctx context.Context) (map[string]int64, error) {
	const op = "gateway.outbox.counts"
	counts, err := m.store.GatewayOutboxCounts(ctx)
	if err != nil {
		return nil, mapGatewayStoreError(op, err)
	}
	return counts, nil
}

// RetryDelay computes the wait before the next attempt. A platform Retry-After
// wins over exponential backoff, bounded by the configured cap.
func (m *OutboxManager) RetryDelay(attempts int, retryAfter time.Duration) time.Duration {
	if retryAfter > 0 {
		if retryAfter > m.retryAfterCap {
			return m.retryAfterCap
		}
		return retryAfter
	}
	if attempts < 1 {
		attempts = 1
	}
	delay := m.backoffBase
	for i := 1; i < attempts && delay < m.backoffCap; i++ {
		delay *= 2
	}
	if delay > m.backoffCap {
		delay = m.backoffCap
	}
	return delay
}

var _ OutboundDelivery = (*OutboxManager)(nil)

// OutboxSender is the minimal send surface the worker needs. Channel satisfies
// it; tests can substitute a fake.
type OutboxSender interface {
	Send(ctx context.Context, envelope Envelope) (Receipt, error)
}

// OutboxSenderResolver maps a delivery channel name to its live sender.
type OutboxSenderResolver interface {
	SenderForChannel(channel string) (OutboxSender, bool)
}

// OutboxSenderResolverFunc adapts a function to OutboxSenderResolver.
type OutboxSenderResolverFunc func(channel string) (OutboxSender, bool)

// SenderForChannel implements OutboxSenderResolver.
func (f OutboxSenderResolverFunc) SenderForChannel(channel string) (OutboxSender, bool) {
	return f(channel)
}

// OutboxChannelHealth is the optional health surface a sender may expose. An
// unavailable channel is retried (or dead-lettered after the attempt budget)
// without calling Send.
type OutboxChannelHealth interface {
	Health() Health
}

// OutboxWorkerOptions configures the send loop.
type OutboxWorkerOptions struct {
	Manager       *OutboxManager
	Senders       OutboxSenderResolver
	Owner         string
	PollInterval  time.Duration
	RenewInterval time.Duration
	SendTimeout   time.Duration
	Logger        *slog.Logger
}

// OutboxWorker claims outbound rows, calls the target Channel exactly once per
// attempt, renews the lease while Send runs, and records the classified
// outcome. It is single-flight per instance; run multiple workers to increase
// concurrency.
type OutboxWorker struct {
	manager *OutboxManager
	senders OutboxSenderResolver
	owner   string
	poll    time.Duration
	renew   time.Duration
	timeout time.Duration
	logger  *slog.Logger
}

// NewOutboxWorker validates options.
func NewOutboxWorker(options OutboxWorkerOptions) (*OutboxWorker, error) {
	const op = "gateway.outbox_worker"
	if options.Manager == nil {
		return nil, NewError(ErrorCodeInternal, op, "outbox manager is required")
	}
	if options.Senders == nil {
		return nil, NewError(ErrorCodeInternal, op, "outbox sender resolver is required")
	}
	owner := strings.TrimSpace(options.Owner)
	if owner == "" {
		return nil, NewError(ErrorCodeInternal, op, "outbox worker owner is required")
	}
	if options.PollInterval < 0 || options.RenewInterval < 0 || options.SendTimeout < 0 {
		return nil, NewError(ErrorCodeInternal, op, "outbox worker intervals are invalid")
	}
	worker := &OutboxWorker{
		manager: options.Manager,
		senders: options.Senders,
		owner:   owner,
		poll:    options.PollInterval,
		renew:   options.RenewInterval,
		timeout: options.SendTimeout,
		logger:  options.Logger,
	}
	if worker.poll == 0 {
		worker.poll = OutboxDefaultPollInterval
	}
	if worker.renew == 0 {
		worker.renew = OutboxDefaultRenewInterval
	}
	if worker.timeout == 0 {
		worker.timeout = OutboxDefaultSendTimeout
	}
	return worker, nil
}

// Run sends ready rows until ctx is canceled. A clean shutdown returns nil;
// rows interrupted mid-send are recorded as unknown for reconciliation.
func (w *OutboxWorker) Run(ctx context.Context) error {
	if ctx == nil {
		return NewError(ErrorCodeInternal, "gateway.outbox_worker", "context is nil")
	}
	for {
		if ctx.Err() != nil {
			return nil
		}
		item, ok, err := w.manager.Claim(ctx, w.owner)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			w.logFailure("claim outbox item", err, "")
			if !sleepWithContext(ctx, w.poll) {
				return nil
			}
			continue
		}
		if !ok {
			if !sleepWithContext(ctx, w.poll) {
				return nil
			}
			continue
		}
		w.process(ctx, item)
	}
}

func (w *OutboxWorker) process(ctx context.Context, item model.GatewayOutbox) {
	envelope, err := DecodeOutboxEnvelope(item)
	if err != nil {
		w.finish(ctx, item, model.GatewayOutboxFailed, "invalid_payload",
			"stored outbound envelope is invalid", nil)
		return
	}
	sender, ok := w.senders.SenderForChannel(item.Channel)
	if !ok {
		w.retryOrDead(ctx, item, "channel_unavailable",
			"no channel is registered for the delivery target", 0)
		return
	}
	if probe, ok := sender.(OutboxChannelHealth); ok {
		health := probe.Health()
		if health.Status == HealthUnavailable {
			summary := health.Detail
			if summary == "" {
				summary = "channel reports itself unavailable"
			}
			w.retryOrDead(ctx, item, "channel_unavailable", summary, health.RetryAfter)
			return
		}
	}

	sendCtx, cancelSend := context.WithTimeout(ctx, w.timeout)
	renewDone := make(chan struct{})
	go func() {
		defer close(renewDone)
		ticker := time.NewTicker(w.renew)
		defer ticker.Stop()
		for {
			select {
			case <-sendCtx.Done():
				return
			case <-ticker.C:
				renewCtx, cancel := context.WithTimeout(
					context.WithoutCancel(ctx), 10*time.Second)
				err := w.manager.Renew(renewCtx, item.ID, w.owner)
				cancel()
				if err != nil {
					if !IsCode(err, ErrorCodeLeaseLost) {
						w.logFailure("renew outbox lease", err, item.ID)
					}
					// The lease moved to another recovery path; stop the send
					// before it can perform further effects.
					cancelSend()
					return
				}
			}
		}
	}()

	receipt, sendErr := sender.Send(sendCtx, envelope)
	parentErr := ctx.Err()
	cancelSend()
	<-renewDone

	if sendErr == nil {
		if err := receipt.Validate(); err != nil {
			// The message may already be visible, so a malformed receipt is
			// ambiguous rather than a failed send; never persist it.
			w.finish(ctx, item, model.GatewayOutboxUnknown, "invalid_receipt",
				"send succeeded but the channel returned an invalid receipt", nil)
			return
		}
		raw, err := model.MarshalStable(receipt)
		if err != nil {
			w.finish(ctx, item, model.GatewayOutboxUnknown, "receipt_error",
				"send succeeded but the receipt could not be recorded", nil)
			return
		}
		w.finish(ctx, item, model.GatewayOutboxSent, "", "", raw)
		return
	}
	if parentErr != nil {
		w.finish(ctx, item, model.GatewayOutboxUnknown, "worker_stopped",
			"worker stopped before the send result was recorded", nil)
		return
	}
	if errors.Is(sendErr, context.DeadlineExceeded) {
		w.finish(ctx, item, model.GatewayOutboxUnknown, "send_timeout",
			"send timed out; the platform may have delivered the message", nil)
		return
	}
	var channelErr *ChannelError
	if errors.As(sendErr, &channelErr) {
		switch channelErr.Kind {
		case ChannelErrorRateLimited:
			w.retryOrDead(ctx, item, "rate_limited", channelErr.Message,
				channelErr.RetryAfterDelay)
		case ChannelErrorRetryable:
			w.retryOrDead(ctx, item, "retryable", channelErr.Message, 0)
		case ChannelErrorPermanent:
			w.finish(ctx, item, model.GatewayOutboxFailed, "permanent",
				channelErr.Message, nil)
		case ChannelErrorUnsupported:
			w.finish(ctx, item, model.GatewayOutboxFailed, "unsupported",
				channelErr.Message, nil)
		default:
			w.finish(ctx, item, model.GatewayOutboxUnknown, "send_unknown",
				channelErr.Message, nil)
		}
		return
	}
	// Unclassified failures are ambiguous: the message may already be visible,
	// so retrying without reconciliation could duplicate it.
	w.finish(ctx, item, model.GatewayOutboxUnknown, "send_unknown",
		"send failed without a safe retry classification", nil)
}

// retryOrDead schedules another attempt, or dead-letters the row once the
// attempt budget is exhausted.
func (w *OutboxWorker) retryOrDead(ctx context.Context, item model.GatewayOutbox,
	code, summary string, retryAfter time.Duration,
) {
	if item.Attempts >= item.MaxAttempts {
		w.deadLetter(ctx, item)
		return
	}
	delay := w.manager.RetryDelay(item.Attempts, retryAfter)
	w.finish(ctx, item, model.GatewayOutboxRetryWait, code, summary, nil,
		nextOutboxAttempt(w.manager.now(), delay))
}

// deadLetter abandons a row after its attempt budget is exhausted. The frozen
// design.md §26.9 table only allows dead to be reached from unknown, so the
// worker records the exhausted attempt as unknown first and then closes it as
// dead. A crash between the two steps leaves an unknown row, which is safe: it
// is never resent automatically.
func (w *OutboxWorker) deadLetter(ctx context.Context, item model.GatewayOutbox) {
	unknown, err := w.transition(ctx, item, model.GatewayOutboxTransition{
		From:         model.GatewayOutboxSending,
		To:           model.GatewayOutboxUnknown,
		LeaseOwner:   w.owner,
		ErrorCode:    "max_attempts",
		ErrorSummary: "outbox delivery exhausted its attempts",
	})
	if err != nil {
		return
	}
	finalCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if _, err := w.manager.Transition(finalCtx, unknown.ID, model.GatewayOutboxTransition{
		From:         model.GatewayOutboxUnknown,
		To:           model.GatewayOutboxDead,
		ErrorCode:    "max_attempts",
		ErrorSummary: "outbox delivery exhausted its attempts and was dead-lettered",
	}); err != nil {
		if !IsCode(err, ErrorCodeLeaseLost) {
			w.logFailure("dead-letter outbox item", err, unknown.ID)
		}
	}
}

// transition applies one state change with a fresh bounded context so a worker
// shutdown does not lose the outcome.
func (w *OutboxWorker) transition(ctx context.Context, item model.GatewayOutbox,
	transition model.GatewayOutboxTransition,
) (model.GatewayOutbox, error) {
	finalCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	record, err := w.manager.Transition(finalCtx, item.ID, transition)
	if err != nil {
		if !IsCode(err, ErrorCodeLeaseLost) {
			w.logFailure("transition outbox item", err, item.ID)
		}
		return model.GatewayOutbox{}, err
	}
	return record, nil
}

// nextOutboxAttempt rounds a scheduled retry up to the store's second
// granularity so a Retry-After or backoff is never shortened by truncation.
func nextOutboxAttempt(now time.Time, delay time.Duration) time.Time {
	next := now.UTC().Add(delay)
	truncated := next.Truncate(time.Second)
	if truncated.Before(next) {
		truncated = truncated.Add(time.Second)
	}
	return truncated
}

// finish writes the terminal or retry state using a fresh bounded context so a
// canceled worker does not lose the outcome.
func (w *OutboxWorker) finish(ctx context.Context, item model.GatewayOutbox,
	to, code, summary string, receipt []byte, nextAttemptAt ...time.Time,
) {
	transition := model.GatewayOutboxTransition{
		From:         model.GatewayOutboxSending,
		To:           to,
		LeaseOwner:   w.owner,
		ErrorCode:    code,
		ErrorSummary: summary,
	}
	if len(nextAttemptAt) > 0 {
		transition.NextAttemptAt = nextAttemptAt[0]
	}
	if receipt != nil {
		transition.Receipt = receipt
	}
	finalCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if _, err := w.manager.Transition(finalCtx, item.ID, transition); err != nil {
		if !IsCode(err, ErrorCodeLeaseLost) {
			w.logFailure("finish outbox item", err, item.ID)
		}
	}
}

// DecodeOutboxEnvelope validates a persisted outbound envelope. Recovery and
// the worker both use it; a corrupt payload is a terminal failure, never a send.
func DecodeOutboxEnvelope(item model.GatewayOutbox) (Envelope, error) {
	const op = "gateway.outbox_envelope"
	var envelope Envelope
	if err := json.Unmarshal(item.Payload, &envelope); err != nil {
		return Envelope{}, WrapError(ErrorCodeInvalidEnvelope, op,
			"stored envelope is not valid JSON", err)
	}
	if envelope.Direction != DirectionOutbound {
		return Envelope{}, NewError(ErrorCodeInvalidEnvelope, op,
			"stored envelope is not outbound")
	}
	if err := envelope.Validate(); err != nil {
		return Envelope{}, WrapError(ErrorCodeInvalidEnvelope, op,
			"stored envelope is invalid", err)
	}
	return envelope, nil
}

func (w *OutboxWorker) logFailure(message string, err error, outboxID string) {
	if w.logger == nil {
		return
	}
	attrs := []any{slog.String("component", "gateway.outbox_worker")}
	if outboxID != "" {
		attrs = append(attrs, slog.String("outbox_id", outboxID))
	}
	w.logger.Warn(message, append(attrs, slog.String("error", err.Error()))...)
}
