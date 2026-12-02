package gateway

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"shelton/internal/model"
	"shelton/internal/observability"
)

// Inbox priorities implement design.md §26.8: approval and stop are highest,
// read-only status next, other commands and interactive messages after that,
// cron/subagent bulk lowest. Higher values are claimed first.
const (
	InboxPriorityApproval = 100
	InboxPriorityStatus   = 90
	InboxPriorityCommand  = 80
	InboxPriorityMessage  = 50
	InboxPriorityBulk     = 10
)

// Default inbox parameters from design.md §26.18.4. They are configurable per
// manager but the state machine itself cannot be disabled.
const (
	InboxDefaultCapacity     = 10_000
	InboxDefaultQueueTimeout = 24 * time.Hour
	InboxDefaultLease        = 60 * time.Second
	InboxDefaultMaxAttempts  = 8
)

// InboxStore is the persistence surface the inbox manager and worker need. It
// is declared on the consumer side so the gateway does not depend on a concrete
// store.
type InboxStore interface {
	CreateGatewayInbox(ctx context.Context, inbox model.GatewayInbox, capacity int) (model.GatewayInbox, bool, error)
	GatewayInbox(ctx context.Context, id string) (model.GatewayInbox, error)
	GatewayInboxByIdempotencyKey(ctx context.Context, key string) (model.GatewayInbox, error)
	GatewayInboxDepth(ctx context.Context) (int64, error)
	TransitionGatewayInbox(ctx context.Context, id string, transition model.GatewayInboxTransition, now time.Time) (model.GatewayInbox, error)
	ClaimGatewayInbox(ctx context.Context, owner string, now time.Time, lease time.Duration) (model.GatewayInbox, bool, error)
	RenewGatewayInboxLease(ctx context.Context, id, owner string, now time.Time, lease time.Duration) error
	RecoverGatewayInbox(ctx context.Context, now time.Time, queueTimeout time.Duration) (model.GatewayInboxRecovery, error)
	ExpireGatewayInboxLeases(ctx context.Context, now time.Time) (int64, error)
}

// InboxManagerOptions configures durable inbox persistence. Zero values select
// the documented defaults.
type InboxManagerOptions struct {
	Store        InboxStore
	Capacity     int
	QueueTimeout time.Duration
	Lease        time.Duration
	MaxAttempts  int
	Now          func() time.Time
}

// InboxManager writes immutable envelopes into the durable inbox and exposes
// the guarded operations a consumer needs. It never executes handlers itself.
type InboxManager struct {
	store        InboxStore
	capacity     int
	queueTimeout time.Duration
	lease        time.Duration
	maxAttempts  int
	now          func() time.Time
}

// NewInboxManager validates options and applies defaults.
func NewInboxManager(options InboxManagerOptions) (*InboxManager, error) {
	const op = "gateway.inbox_manager"
	if options.Store == nil {
		return nil, NewError(ErrorCodeInternal, op, "inbox store is required")
	}
	if options.Capacity < 0 || options.QueueTimeout < 0 || options.Lease < 0 ||
		options.MaxAttempts < 0 || options.MaxAttempts > 1000 {
		return nil, NewError(ErrorCodeInternal, op, "inbox options are invalid")
	}
	manager := &InboxManager{
		store:        options.Store,
		capacity:     options.Capacity,
		queueTimeout: options.QueueTimeout,
		lease:        options.Lease,
		maxAttempts:  options.MaxAttempts,
		now:          options.Now,
	}
	if manager.capacity == 0 {
		manager.capacity = InboxDefaultCapacity
	}
	if manager.queueTimeout == 0 {
		manager.queueTimeout = InboxDefaultQueueTimeout
	}
	if manager.lease == 0 {
		manager.lease = InboxDefaultLease
	}
	if manager.maxAttempts == 0 {
		manager.maxAttempts = InboxDefaultMaxAttempts
	}
	if manager.now == nil {
		manager.now = time.Now
	}
	return manager, nil
}

// InboxPriorityForKind maps an envelope kind to its documented queue priority.
func InboxPriorityForKind(kind EnvelopeKind) int {
	switch kind {
	case KindApprovalRequest, KindApprovalDecision:
		return InboxPriorityApproval
	case KindCommand:
		return InboxPriorityCommand
	case KindJobEvent, KindSubagentEvent:
		return InboxPriorityBulk
	default:
		return InboxPriorityMessage
	}
}

// Enqueue persists an immutable inbound/internal envelope. A replay with the
// same idempotency key returns the existing row with duplicate=true and is not
// enqueued again. Outbound traffic belongs in the outbox, not the inbox.
func (m *InboxManager) Enqueue(ctx context.Context, envelope Envelope, priority int) (model.GatewayInbox, bool, error) {
	const op = "gateway.inbox.enqueue"
	if err := envelope.Validate(); err != nil {
		return model.GatewayInbox{}, false, err
	}
	if envelope.Direction == DirectionOutbound {
		return model.GatewayInbox{}, false, NewError(ErrorCodeInvalidEnvelope, op,
			"outbound envelopes use the outbox")
	}
	raw, err := model.MarshalStable(envelope)
	if err != nil {
		return model.GatewayInbox{}, false, WrapError(ErrorCodeInternal, op,
			"serialize envelope", err)
	}
	id, err := NewInboxID()
	if err != nil {
		return model.GatewayInbox{}, false, WrapError(ErrorCodeInternal, op,
			"generate inbox id", err)
	}
	now := m.now().UTC().Truncate(time.Second)
	record := model.GatewayInbox{
		ID:             id,
		EventID:        envelope.EventID,
		IdempotencyKey: envelope.IdempotencyKey,
		Direction:      string(envelope.Direction),
		Kind:           string(envelope.Kind),
		Channel:        envelope.Origin.Channel,
		PrincipalID:    envelope.Principal.ID,
		BindingID:      envelope.Target.BindingID,
		SessionKey:     envelope.Target.SessionKey,
		Envelope:       raw,
		Status:         model.GatewayInboxReceived,
		Priority:       priority,
		Attempts:       0,
		MaxAttempts:    m.maxAttempts,
		ReceivedAt:     now,
		UpdatedAt:      now,
	}
	stored, duplicate, err := m.store.CreateGatewayInbox(ctx, record, m.capacity)
	if err != nil {
		return model.GatewayInbox{}, false, mapGatewayStoreError(op, err)
	}
	return stored, duplicate, nil
}

// DecodeInboxEnvelope validates a persisted inbound envelope. Recovery
// reconcilers use it to identify the durable side effect a handler would have
// performed; a corrupt payload is never re-executed.
func DecodeInboxEnvelope(item model.GatewayInbox) (Envelope, error) {
	const op = "gateway.inbox_envelope"
	var envelope Envelope
	if err := json.Unmarshal(item.Envelope, &envelope); err != nil {
		return Envelope{}, WrapError(ErrorCodeInvalidEnvelope, op,
			"stored envelope is not valid JSON", err)
	}
	if envelope.Direction == DirectionOutbound {
		return Envelope{}, NewError(ErrorCodeInvalidEnvelope, op,
			"stored inbox envelope is outbound")
	}
	if err := envelope.Validate(); err != nil {
		return Envelope{}, WrapError(ErrorCodeInvalidEnvelope, op,
			"stored envelope is invalid", err)
	}
	return envelope, nil
}

// Claim leases the next queued item. ok=false means the queue is currently
// empty.
func (m *InboxManager) Claim(ctx context.Context, owner string) (model.GatewayInbox, bool, error) {
	const op = "gateway.inbox.claim"
	item, ok, err := m.store.ClaimGatewayInbox(ctx, owner, m.now(), m.lease)
	if err != nil {
		return model.GatewayInbox{}, false, mapGatewayStoreError(op, err)
	}
	return item, ok, nil
}

// Renew extends the lease held by owner.
func (m *InboxManager) Renew(ctx context.Context, id, owner string) error {
	const op = "gateway.inbox.renew"
	if err := m.store.RenewGatewayInboxLease(ctx, id, owner, m.now(), m.lease); err != nil {
		return mapGatewayStoreError(op, err)
	}
	return nil
}

// Transition applies one guarded state change. Error summaries are sanitized
// before persistence so control characters cannot enter the audit projection.
func (m *InboxManager) Transition(ctx context.Context, id, from, to, owner, code, summary string) (model.GatewayInbox, error) {
	const op = "gateway.inbox.transition"
	transition := model.GatewayInboxTransition{
		From:         from,
		To:           to,
		LeaseOwner:   owner,
		ErrorCode:    sanitizeInboxText(code, 64),
		ErrorSummary: sanitizeInboxText(summary, 1024),
	}
	item, err := m.store.TransitionGatewayInbox(ctx, id, transition, m.now())
	if err != nil {
		return model.GatewayInbox{}, mapGatewayStoreError(op, err)
	}
	return item, nil
}

// Recover reclassifies rows orphaned by a previous process. It must run before
// consumers start.
func (m *InboxManager) Recover(ctx context.Context) (model.GatewayInboxRecovery, error) {
	const op = "gateway.inbox.recover"
	recovery, err := m.store.RecoverGatewayInbox(ctx, m.now(), m.queueTimeout)
	if err != nil {
		return model.GatewayInboxRecovery{}, mapGatewayStoreError(op, err)
	}
	return recovery, nil
}

// ExpireLeases reaps leases that passed their deadline without renewal.
func (m *InboxManager) ExpireLeases(ctx context.Context) (int64, error) {
	const op = "gateway.inbox.expire_leases"
	expired, err := m.store.ExpireGatewayInboxLeases(ctx, m.now())
	if err != nil {
		return 0, mapGatewayStoreError(op, err)
	}
	return expired, nil
}

// Depth returns the number of non-terminal inbox rows.
func (m *InboxManager) Depth(ctx context.Context) (int64, error) {
	const op = "gateway.inbox.depth"
	depth, err := m.store.GatewayInboxDepth(ctx)
	if err != nil {
		return 0, mapGatewayStoreError(op, err)
	}
	return depth, nil
}

// InboxHandler executes one claimed inbox item. It must honor ctx cancellation;
// an item whose handler does not finish is recovered as unknown, never replayed
// automatically.
type InboxHandler interface {
	Handle(ctx context.Context, item model.GatewayInbox) error
}

// InboxHandlerFunc adapts a function to InboxHandler.
type InboxHandlerFunc func(ctx context.Context, item model.GatewayInbox) error

// Handle implements InboxHandler.
func (f InboxHandlerFunc) Handle(ctx context.Context, item model.GatewayInbox) error {
	return f(ctx, item)
}

// InboxWorkerOptions configures the lease/consumer loop.
type InboxWorkerOptions struct {
	Manager       *InboxManager
	Handler       InboxHandler
	Owner         string
	PollInterval  time.Duration
	RenewInterval time.Duration
	Logger        *slog.Logger
}

// InboxWorker claims queued items, renews their leases while the handler runs,
// and records the terminal state. It is single-flight per instance; run multiple
// workers to increase concurrency.
type InboxWorker struct {
	manager *InboxManager
	handler InboxHandler
	owner   string
	poll    time.Duration
	renew   time.Duration
	logger  *slog.Logger
}

// NewInboxWorker validates options.
func NewInboxWorker(options InboxWorkerOptions) (*InboxWorker, error) {
	const op = "gateway.inbox_worker"
	if options.Manager == nil {
		return nil, NewError(ErrorCodeInternal, op, "inbox manager is required")
	}
	if options.Handler == nil {
		return nil, NewError(ErrorCodeInternal, op, "inbox handler is required")
	}
	owner := strings.TrimSpace(options.Owner)
	if owner == "" {
		return nil, NewError(ErrorCodeInternal, op, "inbox worker owner is required")
	}
	if options.PollInterval < 0 || options.RenewInterval < 0 {
		return nil, NewError(ErrorCodeInternal, op, "inbox worker intervals are invalid")
	}
	worker := &InboxWorker{
		manager: options.Manager,
		handler: options.Handler,
		owner:   owner,
		poll:    options.PollInterval,
		renew:   options.RenewInterval,
		logger:  options.Logger,
	}
	if worker.poll == 0 {
		worker.poll = time.Second
	}
	if worker.renew == 0 {
		worker.renew = 20 * time.Second
	}
	return worker, nil
}

// Run consumes items until ctx is canceled. A clean shutdown returns nil; items
// interrupted mid-handler are recorded as unknown for manual reconciliation.
func (w *InboxWorker) Run(ctx context.Context) error {
	if ctx == nil {
		return NewError(ErrorCodeInternal, "gateway.inbox_worker", "context is nil")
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
			w.logFailure("claim inbox item", err, "")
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

func (w *InboxWorker) process(ctx context.Context, item model.GatewayInbox) {
	if _, err := w.manager.Transition(ctx, item.ID,
		model.GatewayInboxDispatched, model.GatewayInboxRunning,
		w.owner, "", ""); err != nil {
		w.logFailure("start inbox item", err, item.ID)
		return
	}

	handlerCtx, cancelHandler := context.WithCancel(ctx)
	renewDone := make(chan struct{})
	go func() {
		defer close(renewDone)
		ticker := time.NewTicker(w.renew)
		defer ticker.Stop()
		for {
			select {
			case <-handlerCtx.Done():
				return
			case <-ticker.C:
				renewCtx, cancel := context.WithTimeout(
					context.WithoutCancel(ctx), 10*time.Second)
				err := w.manager.Renew(renewCtx, item.ID, w.owner)
				cancel()
				if err != nil {
					if !IsCode(err, ErrorCodeLeaseLost) {
						w.logFailure("renew inbox lease", err, item.ID)
					}
					// Losing the lease means another recovery path owns the
					// row; stop the handler before it performs more effects.
					cancelHandler()
					return
				}
			}
		}
	}()

	handlerErr := w.handler.Handle(handlerCtx, item)
	cancelHandler()
	<-renewDone

	target := model.GatewayInboxCompleted
	code, summary := "", ""
	if handlerErr != nil {
		if ctx.Err() != nil {
			target = model.GatewayInboxUnknown
			code = "worker_stopped"
			summary = "worker stopped before the handler completed"
		} else {
			target = model.GatewayInboxFailed
			code = "handler_error"
			summary = handlerErr.Error()
		}
	}
	finalCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if _, err := w.manager.Transition(finalCtx, item.ID,
		model.GatewayInboxRunning, target, w.owner, code, summary); err != nil {
		if !IsCode(err, ErrorCodeLeaseLost) {
			w.logFailure("finish inbox item", err, item.ID)
		}
	}
}

func (w *InboxWorker) logFailure(message string, err error, inboxID string) {
	if w.logger == nil {
		return
	}
	attrs := []any{slog.String("component", "gateway.inbox_worker")}
	if inboxID != "" {
		attrs = append(attrs, slog.String("inbox_id", inboxID))
	}
	w.logger.Warn(message, append(attrs, slog.String("error", err.Error()))...)
}

func sleepWithContext(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// sanitizeInboxText bounds error summaries before they enter the durable
// queue/event projection. Common secret patterns are redacted so a channel or
// provider error cannot persist credentials in inbox/outbox rows.
func sanitizeInboxText(text string, limit int) string {
	if text == "" || limit <= 0 {
		return ""
	}
	text = observability.RedactString(text)
	text = strings.ToValidUTF8(text, "?")
	text = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, text)
	if len(text) > limit {
		text = text[:limit]
		for len(text) > 0 && !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
	}
	return text
}
