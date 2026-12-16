package gatewaycp

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"shelton/internal/gateway"
	"shelton/internal/model"
	"shelton/internal/observability"
	storeport "shelton/internal/store"
)

const (
	RecoveryStartupTimeout = 30 * time.Second
	RecoveryPassTimeout    = 30 * time.Second
	RecoveryReapInterval   = time.Minute
	RecoveryPruneInterval  = 6 * time.Hour
	RecoveryStopTimeout    = 10 * time.Second
	OutboxStopTimeout      = 10 * time.Second
)

type RecoveryRuntime struct {
	cancel context.CancelFunc
	Done   chan struct{}
}

func StartRecoveryWithHost(ctx context.Context, host Host) (*RecoveryRuntime, error) {
	if storeport.IsNil(host.Store) {
		return nil, model.NewError(model.CodeInvalidInput, "app.gateway_recovery", "runtime is not open")
	}
	retention := gateway.DefaultRetentionPolicy()
	if host.Limits != nil {
		retention = host.Limits().Retention
	}
	logger := host.Logger
	if logger == nil {
		logger = slog.Default()
	}
	coordinator, err := NewRecoveryCoordinator(host.Store, retention, logger)
	if err != nil {
		return nil, err
	}
	startupCtx, cancelStartup := context.WithTimeout(ctx, RecoveryStartupTimeout)
	report, err := coordinator.Startup(startupCtx)
	cancelStartup()
	if err != nil {
		return nil, GatewayToModelError("app.gateway_recovery", err)
	}
	LogRecoveryReport(logger, "gateway recovery completed", report)
	runCtx, cancel := context.WithCancel(ctx)
	runtime := &RecoveryRuntime{cancel: cancel, Done: make(chan struct{})}
	go func() {
		defer close(runtime.Done)
		reap := time.NewTicker(RecoveryReapInterval)
		defer reap.Stop()
		prune := time.NewTicker(RecoveryPruneInterval)
		defer prune.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-reap.C:
				passCtx, cancelPass := context.WithTimeout(runCtx, RecoveryPassTimeout)
				report, err := coordinator.Reap(passCtx)
				cancelPass()
				if err != nil {
					logger.Warn("gateway recovery reap failed", observability.Component("app.gateway_recovery"), observability.Err(err))
					continue
				}
				if report.InboxLeasesExpired > 0 || report.OutboxLeasesExpired > 0 || report.InboxReconciled > 0 || report.OutboxReplayed > 0 || report.Errors > 0 {
					LogRecoveryReport(logger, "gateway recovery reaped", report)
				}
			case <-prune.C:
				passCtx, cancelPass := context.WithTimeout(runCtx, RecoveryPassTimeout)
				report, err := coordinator.Prune(passCtx)
				cancelPass()
				if err != nil {
					logger.Warn("gateway retention prune failed", observability.Component("app.gateway_recovery"), observability.Err(err))
					continue
				}
				if report.InboxPruned > 0 || report.OutboxPruned > 0 || report.EventsPruned > 0 {
					LogRecoveryReport(logger, "gateway retention pruned", report)
				}
			}
		}
	}()
	return runtime, nil
}

func (r *RecoveryRuntime) Stop() error {
	if r == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), RecoveryStopTimeout)
	defer cancel()
	select {
	case <-r.Done:
		return nil
	default:
	}
	r.cancel()
	select {
	case <-r.Done:
		return nil
	case <-ctx.Done():
		return model.WrapError(model.CodeTimeout, "app.gateway_recovery.stop", ctx.Err())
	}
}

type OutboxRuntime struct {
	cancel     context.CancelFunc
	Done       chan struct{}
	Manager    *gateway.OutboxManager
	ManagerRef string
}

func StartOutbox(ctx context.Context, host Host, senders gateway.OutboxSenderResolver) (*OutboxRuntime, error) {
	if host.Store == nil {
		return nil, model.NewError(model.CodeInvalidInput, "app.outbox", "runtime is nil")
	}
	if senders == nil {
		senders = gateway.OutboxSenderResolverFunc(func(string) (gateway.OutboxSender, bool) { return nil, false })
	}
	capacity := 0
	if host.Limits != nil {
		capacity = host.Limits().OutboxCapacity
	}
	manager, err := gateway.NewOutboxManager(gateway.OutboxManagerOptions{Store: host.Store, Capacity: capacity})
	if err != nil {
		return nil, GatewayToModelError("app.outbox", err)
	}
	recovery, err := manager.Recover(ctx)
	if err != nil {
		return nil, GatewayToModelError("app.outbox", err)
	}
	if _, err := manager.ExpireLeases(ctx); err != nil {
		return nil, GatewayToModelError("app.outbox", err)
	}
	logger := host.Logger
	if logger == nil {
		logger = slog.Default()
	}
	if recovery.Unknown > 0 {
		logger.Warn("recovered ambiguous outbox sends", observability.Component("app.outbox"), slog.Int64("unknown", recovery.Unknown))
	}
	owner := fmt.Sprintf("app-outbox-%d-%d", os.Getpid(), time.Now().UTC().UnixNano())
	worker, err := gateway.NewOutboxWorker(gateway.OutboxWorkerOptions{Manager: manager, Senders: senders, Owner: owner, Logger: logger})
	if err != nil {
		return nil, GatewayToModelError("app.outbox", err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	outbox := &OutboxRuntime{cancel: cancel, Done: make(chan struct{}), Manager: manager}
	go func() {
		defer close(outbox.Done)
		if err := worker.Run(runCtx); err != nil {
			logger.Warn("outbox worker stopped", observability.Component("app.outbox"), observability.Err(err))
		}
	}()
	logger.Info("outbox worker started", observability.Component("app.outbox"))
	return outbox, nil
}

func (o *OutboxRuntime) Stop() error {
	if o == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), OutboxStopTimeout)
	defer cancel()
	select {
	case <-o.Done:
		return nil
	default:
	}
	o.cancel()
	select {
	case <-o.Done:
		return nil
	case <-ctx.Done():
		return model.WrapError(model.CodeTimeout, "app.outbox.stop", ctx.Err())
	}
}
