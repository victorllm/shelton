package app

import (
	"context"
	"log/slog"
	"time"

	"shelton/internal/app/gatewaycp"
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
	coordinator, err := gatewaycp.NewRecoveryCoordinator(
		runtime.store, runtime.controlPlaneLimits().Retention, runtime.Logger())
	if err != nil {
		return nil, err
	}

	startupCtx, cancelStartup := context.WithTimeout(ctx, gatewayRecoveryStartupTimeout)
	report, err := coordinator.Startup(startupCtx)
	cancelStartup()
	if err != nil {
		return nil, gatewayToModelError(op, err)
	}
	gatewaycp.LogRecoveryReport(runtime.Logger(), "gateway recovery completed", report)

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
					gatewaycp.LogRecoveryReport(runtime.Logger(), "gateway recovery reaped", report)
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
					gatewaycp.LogRecoveryReport(runtime.Logger(), "gateway retention pruned", report)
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

func newGatewayRecoveryCoordinator(store *sqlite.Store, retention gateway.RetentionPolicy, logger *slog.Logger) (*gateway.RecoveryCoordinator, error) {
	return gatewaycp.NewRecoveryCoordinator(store, retention, logger)
}

type subagentNoticeReconciler struct{ store *sqlite.Store }

func (r subagentNoticeReconciler) ReconcileUnknownInbox(ctx context.Context, item model.GatewayInbox) (gateway.InboxReconciliation, error) {
	return gatewaycp.SubagentNoticeReconciler{Store: r.store}.ReconcileUnknownInbox(ctx, item)
}
