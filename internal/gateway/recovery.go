package gateway

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"shelton/internal/model"
)

// Recovery defaults mirror design.md §26.18.4. Retention cannot be disabled by
// zero values here; negative values are rejected.
const (
	RecoveryDefaultUnknownLimit            = 500
	RecoveryDefaultInboxTerminalRetention  = 7 * 24 * time.Hour
	RecoveryDefaultUnknownRetention        = 30 * 24 * time.Hour
	RecoveryDefaultOutboxSentRetention     = 7 * 24 * time.Hour
	RecoveryDefaultOutboxTerminalRetention = 30 * 24 * time.Hour
	RecoveryDefaultEventRetention          = 7 * 24 * time.Hour
	RecoveryDefaultEventMaxRows            = 100_000
)

// RetentionPolicy groups the bounded lifetimes of inbox, outbox and event rows.
type RetentionPolicy struct {
	InboxTerminal  time.Duration
	InboxUnknown   time.Duration
	OutboxSent     time.Duration
	OutboxTerminal time.Duration
	EventAge       time.Duration
	EventMaxRows   int
}

// DefaultRetentionPolicy returns the documented defaults.
func DefaultRetentionPolicy() RetentionPolicy {
	return RetentionPolicy{
		InboxTerminal:  RecoveryDefaultInboxTerminalRetention,
		InboxUnknown:   RecoveryDefaultUnknownRetention,
		OutboxSent:     RecoveryDefaultOutboxSentRetention,
		OutboxTerminal: RecoveryDefaultOutboxTerminalRetention,
		EventAge:       RecoveryDefaultEventRetention,
		EventMaxRows:   RecoveryDefaultEventMaxRows,
	}
}

// RecoveryStore is the durable state surface the coordinator needs. It is
// declared on the consumer side so recovery does not depend on a concrete store.
type RecoveryStore interface {
	RecoverGatewayInbox(ctx context.Context, now time.Time, queueTimeout time.Duration) (model.GatewayInboxRecovery, error)
	RecoverGatewayOutbox(ctx context.Context, now time.Time) (model.GatewayOutboxRecovery, error)
	ExpireGatewayInboxLeases(ctx context.Context, now time.Time) (int64, error)
	ExpireGatewayOutboxLeases(ctx context.Context, now time.Time) (int64, error)
	GatewayInboxUnknown(ctx context.Context, limit int) ([]model.GatewayInbox, error)
	GatewayOutboxUnknown(ctx context.Context, limit int) ([]model.GatewayOutbox, error)
	PruneGatewayInbox(ctx context.Context, terminalBefore, unknownBefore time.Time) (int64, error)
	PruneGatewayOutbox(ctx context.Context, sentBefore, terminalBefore time.Time) (int64, error)
	PruneGatewayEvents(ctx context.Context, before time.Time, maxRows int) (int64, error)
}

// InboxTransitioner performs the guarded unknown -> terminal transition applied
// after a reconciler proves the handler finished.
type InboxTransitioner interface {
	Transition(ctx context.Context, id, from, to, owner, code, summary string) (model.GatewayInbox, error)
}

// InboxReconciler inspects an unknown inbox row and may prove, from durable
// side-effect records, that the handler already finished. It must never retry a
// non-idempotent action and must be safe to call repeatedly.
type InboxReconciler interface {
	ReconcileUnknownInbox(ctx context.Context, item model.GatewayInbox) (InboxReconciliation, error)
}

// InboxReconciliation is the reconciler's decision for one unknown row.
type InboxReconciliation struct {
	Resolved bool
	Status   string
	Code     string
	Summary  string
}

// OutboxReplayer enqueues a new at-least-once attempt for an unknown delivery
// whose kind is safe to resend. OutboxManager implements it.
type OutboxReplayer interface {
	ReplayUnknown(ctx context.Context, id string) (model.GatewayOutbox, bool, error)
}

// RecoveryOptions configures the startup/reaper coordinator.
type RecoveryOptions struct {
	Store           RecoveryStore
	Inbox           InboxTransitioner
	InboxReconciler InboxReconciler
	OutboxReplayer  OutboxReplayer
	QueueTimeout    time.Duration
	UnknownLimit    int
	Retention       RetentionPolicy
	Logger          *slog.Logger
	Now             func() time.Time
}

// RecoveryReport summarizes one startup, reap or prune pass.
type RecoveryReport struct {
	InboxUnknown        int64
	InboxExpired        int64
	OutboxUnknown       int64
	InboxLeasesExpired  int64
	OutboxLeasesExpired int64
	InboxReconciled     int
	InboxManual         int
	OutboxReplayed      int
	OutboxManual        int
	InboxPruned         int64
	OutboxPruned        int64
	EventsPruned        int64
	Errors              int
}

// RecoveryCoordinator owns the crash-recovery sequence: reclassify orphaned
// rows, reap expired leases, reconcile ambiguous outcomes against durable
// side-effect records, and prune bounded retention. Channels must not receive
// and workers must not run until Startup returns.
type RecoveryCoordinator struct {
	store           RecoveryStore
	inbox           InboxTransitioner
	inboxReconciler InboxReconciler
	outboxReplayer  OutboxReplayer
	queueTimeout    time.Duration
	unknownLimit    int
	retention       RetentionPolicy
	logger          *slog.Logger
	now             func() time.Time
}

// NewRecoveryCoordinator validates options and applies documented defaults.
func NewRecoveryCoordinator(options RecoveryOptions) (*RecoveryCoordinator, error) {
	const op = "gateway.recovery"
	if options.Store == nil {
		return nil, NewError(ErrorCodeInternal, op, "recovery store is required")
	}
	if options.QueueTimeout < 0 || options.UnknownLimit < 0 {
		return nil, NewError(ErrorCodeInternal, op, "recovery options are invalid")
	}
	retention := options.Retention
	if retention.InboxTerminal < 0 || retention.InboxUnknown < 0 ||
		retention.OutboxSent < 0 || retention.OutboxTerminal < 0 ||
		retention.EventAge < 0 || retention.EventMaxRows < 0 {
		return nil, NewError(ErrorCodeInternal, op, "recovery retention is invalid")
	}
	defaults := DefaultRetentionPolicy()
	if retention.InboxTerminal == 0 {
		retention.InboxTerminal = defaults.InboxTerminal
	}
	if retention.InboxUnknown == 0 {
		retention.InboxUnknown = defaults.InboxUnknown
	}
	if retention.OutboxSent == 0 {
		retention.OutboxSent = defaults.OutboxSent
	}
	if retention.OutboxTerminal == 0 {
		retention.OutboxTerminal = defaults.OutboxTerminal
	}
	if retention.EventAge == 0 {
		retention.EventAge = defaults.EventAge
	}
	if retention.EventMaxRows == 0 {
		retention.EventMaxRows = defaults.EventMaxRows
	}
	coordinator := &RecoveryCoordinator{
		store:           options.Store,
		inbox:           options.Inbox,
		inboxReconciler: options.InboxReconciler,
		outboxReplayer:  options.OutboxReplayer,
		queueTimeout:    options.QueueTimeout,
		unknownLimit:    options.UnknownLimit,
		retention:       retention,
		logger:          options.Logger,
		now:             options.Now,
	}
	if coordinator.queueTimeout == 0 {
		coordinator.queueTimeout = InboxDefaultQueueTimeout
	}
	if coordinator.unknownLimit == 0 {
		coordinator.unknownLimit = RecoveryDefaultUnknownLimit
	}
	if coordinator.unknownLimit > 5000 {
		coordinator.unknownLimit = 5000
	}
	if coordinator.now == nil {
		coordinator.now = time.Now
	}
	return coordinator, nil
}

// Startup runs the full recovery sequence. Reclassification failures are fatal
// (the caller must not start channels) because the state of in-flight work would
// be misrepresented; per-row reconciliation and retention failures are recorded
// and logged but do not abort startup.
func (c *RecoveryCoordinator) Startup(ctx context.Context) (RecoveryReport, error) {
	const op = "gateway.recovery.startup"
	var report RecoveryReport
	if err := c.checkContext(ctx, op); err != nil {
		return report, err
	}
	now := c.now()
	inboxRecovery, err := c.store.RecoverGatewayInbox(ctx, now, c.queueTimeout)
	if err != nil {
		return report, mapGatewayStoreError(op, err)
	}
	report.InboxUnknown = inboxRecovery.Unknown
	report.InboxExpired = inboxRecovery.Expired
	outboxRecovery, err := c.store.RecoverGatewayOutbox(ctx, now)
	if err != nil {
		return report, mapGatewayStoreError(op, err)
	}
	report.OutboxUnknown = outboxRecovery.Unknown
	report.InboxLeasesExpired, err = c.expireInboxLeases(ctx, now)
	if err != nil {
		return report, err
	}
	report.OutboxLeasesExpired, err = c.expireOutboxLeases(ctx, now)
	if err != nil {
		return report, err
	}
	c.reconcileInbox(ctx, &report)
	c.reconcileOutbox(ctx, &report)
	if err := c.prune(ctx, now, &report); err != nil {
		// Retention cleanup is best-effort; the next scheduled pass retries.
		c.logWarn("prune gateway retention", err)
	}
	return report, nil
}

// Reap expires overdue leases and re-runs reconciliation. It is safe to call
// while workers and turns are live: guarded transitions either succeed or lose
// the race without duplicating a side effect.
func (c *RecoveryCoordinator) Reap(ctx context.Context) (RecoveryReport, error) {
	const op = "gateway.recovery.reap"
	var report RecoveryReport
	if err := c.checkContext(ctx, op); err != nil {
		return report, err
	}
	now := c.now()
	var err error
	report.InboxLeasesExpired, err = c.expireInboxLeases(ctx, now)
	if err != nil {
		return report, err
	}
	report.OutboxLeasesExpired, err = c.expireOutboxLeases(ctx, now)
	if err != nil {
		return report, err
	}
	c.reconcileInbox(ctx, &report)
	c.reconcileOutbox(ctx, &report)
	return report, nil
}

// Prune applies retention to inbox, outbox and event rows. It is normally run
// at startup and every six hours.
func (c *RecoveryCoordinator) Prune(ctx context.Context) (RecoveryReport, error) {
	const op = "gateway.recovery.prune"
	var report RecoveryReport
	if err := c.checkContext(ctx, op); err != nil {
		return report, err
	}
	if err := c.prune(ctx, c.now(), &report); err != nil {
		return report, err
	}
	return report, nil
}

func (c *RecoveryCoordinator) checkContext(ctx context.Context, op string) error {
	if c == nil || c.store == nil {
		return NewError(ErrorCodeInternal, op, "recovery coordinator is not initialized")
	}
	if ctx == nil {
		return NewError(ErrorCodeInternal, op, "context is nil")
	}
	return nil
}

func (c *RecoveryCoordinator) expireInboxLeases(ctx context.Context, now time.Time) (int64, error) {
	const op = "gateway.recovery.expire_inbox_leases"
	expired, err := c.store.ExpireGatewayInboxLeases(ctx, now)
	if err != nil {
		return 0, mapGatewayStoreError(op, err)
	}
	return expired, nil
}

func (c *RecoveryCoordinator) expireOutboxLeases(ctx context.Context, now time.Time) (int64, error) {
	const op = "gateway.recovery.expire_outbox_leases"
	expired, err := c.store.ExpireGatewayOutboxLeases(ctx, now)
	if err != nil {
		return 0, mapGatewayStoreError(op, err)
	}
	return expired, nil
}

func (c *RecoveryCoordinator) reconcileInbox(ctx context.Context, report *RecoveryReport) {
	const op = "gateway.recovery.reconcile_inbox"
	items, err := c.store.GatewayInboxUnknown(ctx, c.unknownLimit)
	if err != nil {
		report.Errors++
		c.logWarn("list unknown inbox rows", mapGatewayStoreError(op, err))
		return
	}
	for _, item := range items {
		if c.inbox == nil || c.inboxReconciler == nil {
			report.InboxManual++
			continue
		}
		decision, err := c.inboxReconciler.ReconcileUnknownInbox(ctx, item)
		if err != nil {
			report.Errors++
			c.logWarn("reconcile unknown inbox row", err,
				slog.String("inbox_id", item.ID),
				slog.String("kind", item.Kind))
			continue
		}
		if !decision.Resolved {
			report.InboxManual++
			continue
		}
		switch decision.Status {
		case model.GatewayInboxCompleted, model.GatewayInboxFailed,
			model.GatewayInboxCancelled:
		default:
			report.Errors++
			c.logWarnMsg("reconciler returned an invalid terminal status",
				slog.String("inbox_id", item.ID),
				slog.String("status", decision.Status))
			continue
		}
		code := decision.Code
		if code == "" {
			code = "reconciled"
		}
		if _, err := c.inbox.Transition(ctx, item.ID, model.GatewayInboxUnknown,
			decision.Status, "", code, decision.Summary); err != nil {
			if IsCode(err, ErrorCodeInvalidTransition) || IsCode(err, ErrorCodeLeaseLost) {
				// Another delivery path won the race; its transition is canonical.
				report.InboxManual++
				continue
			}
			report.Errors++
			c.logWarn("close reconciled inbox row", err,
				slog.String("inbox_id", item.ID))
			continue
		}
		report.InboxReconciled++
	}
}

func (c *RecoveryCoordinator) reconcileOutbox(ctx context.Context, report *RecoveryReport) {
	const op = "gateway.recovery.reconcile_outbox"
	items, err := c.store.GatewayOutboxUnknown(ctx, c.unknownLimit)
	if err != nil {
		report.Errors++
		c.logWarn("list unknown outbox rows", mapGatewayStoreError(op, err))
		return
	}
	for _, item := range items {
		if c.outboxReplayer == nil ||
			strings.HasPrefix(item.IdempotencyKey, replayKeyPrefix) {
			report.OutboxManual++
			continue
		}
		envelope, err := DecodeOutboxEnvelope(item)
		if err != nil {
			// A corrupt or non-message payload cannot be retried safely.
			report.OutboxManual++
			continue
		}
		if envelope.Kind != KindMessage {
			report.OutboxManual++
			continue
		}
		_, created, err := c.outboxReplayer.ReplayUnknown(ctx, item.ID)
		if err != nil {
			if IsCode(err, ErrorCodeUnsupported) || IsCode(err, ErrorCodeInvalidTransition) ||
				IsCode(err, ErrorCodeNotFound) || IsCode(err, ErrorCodeInvalidEnvelope) {
				report.OutboxManual++
				continue
			}
			report.Errors++
			c.logWarn("replay unknown outbox row", err,
				slog.String("outbox_id", item.ID))
			continue
		}
		if created {
			report.OutboxReplayed++
		} else {
			// The deterministic replay key already exists.
			report.OutboxManual++
		}
	}
}

func (c *RecoveryCoordinator) prune(ctx context.Context, now time.Time, report *RecoveryReport) error {
	now = now.UTC()
	var firstErr error
	pruneInbox, err := c.store.PruneGatewayInbox(ctx,
		now.Add(-c.retention.InboxTerminal), now.Add(-c.retention.InboxUnknown))
	if err != nil {
		report.Errors++
		c.logWarn("prune gateway inbox", err)
		firstErr = err
	} else {
		report.InboxPruned = pruneInbox
	}
	pruneOutbox, err := c.store.PruneGatewayOutbox(ctx,
		now.Add(-c.retention.OutboxSent), now.Add(-c.retention.OutboxTerminal))
	if err != nil {
		report.Errors++
		c.logWarn("prune gateway outbox", err)
		if firstErr == nil {
			firstErr = err
		}
	} else {
		report.OutboxPruned = pruneOutbox
	}
	pruneEvents, err := c.store.PruneGatewayEvents(ctx,
		now.Add(-c.retention.EventAge), c.retention.EventMaxRows)
	if err != nil {
		report.Errors++
		c.logWarn("prune gateway events", err)
		if firstErr == nil {
			firstErr = err
		}
	} else {
		report.EventsPruned = pruneEvents
	}
	return firstErr
}

func (c *RecoveryCoordinator) logWarn(message string, err error, attrs ...any) {
	if c.logger == nil {
		return
	}
	args := make([]any, 0, len(attrs)+2)
	args = append(args, slog.String("component", "gateway.recovery"))
	args = append(args, attrs...)
	if err != nil {
		args = append(args, slog.String("error", err.Error()))
	}
	c.logger.Warn(message, args...)
}

func (c *RecoveryCoordinator) logWarnMsg(message string, attrs ...any) {
	if c.logger == nil {
		return
	}
	args := make([]any, 0, len(attrs)+1)
	args = append(args, slog.String("component", "gateway.recovery"))
	args = append(args, attrs...)
	c.logger.Warn(message, args...)
}
