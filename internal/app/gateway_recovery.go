package app

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"shelton/internal/gateway"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/store/sqlite"
)

const (
	// gatewayRecoveryStartupTimeout bounds the pre-channel recovery pass.
	gatewayRecoveryStartupTimeout = 30 * time.Second
	// gatewayRecoveryPassTimeout bounds one periodic reap or prune pass.
	gatewayRecoveryPassTimeout = 30 * time.Second
	// gatewayRecoveryReapInterval is how often expired leases are reaped and
	// ambiguous rows are reconciled while the runtime is live.
	gatewayRecoveryReapInterval = time.Minute
	// gatewayRecoveryPruneInterval matches the design retention cadence.
	gatewayRecoveryPruneInterval = 6 * time.Hour
	// gatewayRecoveryStopTimeout bounds reaper shutdown.
	gatewayRecoveryStopTimeout = 10 * time.Second
)

// gatewayRecoveryRuntime owns the periodic recovery goroutine.
type gatewayRecoveryRuntime struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// startGatewayRecovery runs the authoritative startup recovery pass and then
// reaps expired leases/reconciles ambiguous rows every minute. It must be called
// after the Runtime is open but before channels receive and before workers run.
func startGatewayRecovery(ctx context.Context, runtime *Runtime) (*gatewayRecoveryRuntime, error) {
	const op = "app.gateway_recovery"
	if runtime == nil || runtime.store == nil {
		return nil, model.NewError(model.CodeInvalidInput, op, "runtime is not open")
	}
	coordinator, err := newGatewayRecoveryCoordinator(
		runtime.store, runtime.controlPlaneLimits().retention, runtime.Logger())
	if err != nil {
		return nil, err
	}

	startupCtx, cancelStartup := context.WithTimeout(ctx, gatewayRecoveryStartupTimeout)
	report, err := coordinator.Startup(startupCtx)
	cancelStartup()
	if err != nil {
		return nil, gatewayToModelError(op, err)
	}
	logGatewayRecoveryReport(runtime.Logger(), "gateway recovery completed", report)

	runCtx, cancel := context.WithCancel(ctx)
	recovery := &gatewayRecoveryRuntime{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(recovery.done)
		reap := time.NewTicker(gatewayRecoveryReapInterval)
		defer reap.Stop()
		prune := time.NewTicker(gatewayRecoveryPruneInterval)
		defer prune.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-reap.C:
				passCtx, cancelPass := context.WithTimeout(
					runCtx, gatewayRecoveryPassTimeout)
				report, err := coordinator.Reap(passCtx)
				cancelPass()
				if err != nil {
					// The next tick retries; a transient database failure must not
					// take down the runtime.
					runtime.Logger().Warn("gateway recovery reap failed",
						observability.Component("app.gateway_recovery"),
						observability.Err(err))
					continue
				}
				if report.InboxLeasesExpired > 0 || report.OutboxLeasesExpired > 0 ||
					report.InboxReconciled > 0 || report.OutboxReplayed > 0 ||
					report.Errors > 0 {
					logGatewayRecoveryReport(runtime.Logger(), "gateway recovery reaped", report)
				}
			case <-prune.C:
				passCtx, cancelPass := context.WithTimeout(
					runCtx, gatewayRecoveryPassTimeout)
				report, err := coordinator.Prune(passCtx)
				cancelPass()
				if err != nil {
					runtime.Logger().Warn("gateway retention prune failed",
						observability.Component("app.gateway_recovery"),
						observability.Err(err))
					continue
				}
				if report.InboxPruned > 0 || report.OutboxPruned > 0 ||
					report.EventsPruned > 0 {
					logGatewayRecoveryReport(runtime.Logger(), "gateway retention pruned", report)
				}
			}
		}
	}()
	return recovery, nil
}

// stopGatewayRecovery cancels the periodic reaper and waits for it to exit.
// Safe to call more than once.
func stopGatewayRecovery(recovery *gatewayRecoveryRuntime) error {
	if recovery == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), gatewayRecoveryStopTimeout)
	defer cancel()
	select {
	case <-recovery.done:
		return nil
	default:
	}
	recovery.cancel()
	select {
	case <-recovery.done:
		return nil
	case <-ctx.Done():
		return model.WrapError(model.CodeTimeout, "app.gateway_recovery.stop", ctx.Err())
	}
}

// newGatewayRecoveryCoordinator assembles the store, managers and reconcilers.
// The subagent notice reconciler is the only automatic inbox reconciliation:
// other unknown rows cannot be proven finished without re-executing a turn.
func newGatewayRecoveryCoordinator(store *sqlite.Store, retention gateway.RetentionPolicy,
	logger *slog.Logger,
) (*gateway.RecoveryCoordinator, error) {
	const op = "app.gateway_recovery"
	if store == nil {
		return nil, model.NewError(model.CodeInvalidInput, op, "store is nil")
	}
	if logger == nil {
		logger = slog.Default()
	}
	inbox, err := gateway.NewInboxManager(gateway.InboxManagerOptions{Store: store})
	if err != nil {
		return nil, gatewayToModelError(op, err)
	}
	outbox, err := gateway.NewOutboxManager(gateway.OutboxManagerOptions{Store: store})
	if err != nil {
		return nil, gatewayToModelError(op, err)
	}
	coordinator, err := gateway.NewRecoveryCoordinator(gateway.RecoveryOptions{
		Store:           store,
		Inbox:           inbox,
		InboxReconciler: subagentNoticeReconciler{store: store},
		OutboxReplayer:  outbox,
		Retention:       retention,
		Logger:          logger,
	})
	if err != nil {
		return nil, gatewayToModelError(op, err)
	}
	return coordinator, nil
}

// subagentNoticeReconciler closes an unknown subagent notice inbox row only
// when the durable subagent batch records prove every job was delivered. The
// delivered_at stamp is written in the same transaction as the parent-session
// messages, so this check never re-appends a notice.
type subagentNoticeReconciler struct {
	store *sqlite.Store
}

// ReconcileUnknownInbox implements gateway.InboxReconciler.
func (r subagentNoticeReconciler) ReconcileUnknownInbox(ctx context.Context, item model.GatewayInbox) (gateway.InboxReconciliation, error) {
	if r.store == nil {
		return gateway.InboxReconciliation{}, model.NewError(model.CodeInternal,
			"app.gateway_recovery.reconcile", "store is nil")
	}
	envelope, err := gateway.DecodeInboxEnvelope(item)
	if err != nil {
		// A corrupt payload cannot be matched to a durable side effect.
		return gateway.InboxReconciliation{}, nil
	}
	if envelope.Kind != gateway.KindSubagentEvent ||
		envelope.Origin.Channel != subagentInternalChannel {
		return gateway.InboxReconciliation{}, nil
	}
	batchID := strings.TrimSpace(envelope.Origin.PlatformMessageID)
	if batchID == "" {
		return gateway.InboxReconciliation{}, nil
	}
	jobs, err := r.store.SubagentBatchJobs(ctx, batchID)
	if err != nil {
		return gateway.InboxReconciliation{}, err
	}
	if len(jobs) == 0 {
		return gateway.InboxReconciliation{}, nil
	}
	for _, job := range jobs {
		if job.DeliveredAt == nil {
			// The next parent turn still owns delivery; never rerun the sink from
			// recovery.
			return gateway.InboxReconciliation{}, nil
		}
	}
	return gateway.InboxReconciliation{
		Resolved: true,
		Status:   model.GatewayInboxCompleted,
		Code:     "reconciled_delivered",
		Summary:  fmt.Sprintf("subagent batch %s was already delivered", batchID),
	}, nil
}

func logGatewayRecoveryReport(logger *slog.Logger, message string, report gateway.RecoveryReport) {
	if logger == nil {
		return
	}
	logger.Info(message,
		observability.Component("app.gateway_recovery"),
		slog.Int64("inbox_unknown", report.InboxUnknown),
		slog.Int64("inbox_expired", report.InboxExpired),
		slog.Int64("outbox_unknown", report.OutboxUnknown),
		slog.Int64("inbox_leases_expired", report.InboxLeasesExpired),
		slog.Int64("outbox_leases_expired", report.OutboxLeasesExpired),
		slog.Int("inbox_reconciled", report.InboxReconciled),
		slog.Int("inbox_manual", report.InboxManual),
		slog.Int("outbox_replayed", report.OutboxReplayed),
		slog.Int("outbox_manual", report.OutboxManual),
		slog.Int64("inbox_pruned", report.InboxPruned),
		slog.Int64("outbox_pruned", report.OutboxPruned),
		slog.Int64("events_pruned", report.EventsPruned),
		slog.Int("errors", report.Errors))
}

var _ gateway.InboxReconciler = subagentNoticeReconciler{}
