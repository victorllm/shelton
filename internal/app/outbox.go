package app

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"shelton/internal/gateway"
	"shelton/internal/model"
	"shelton/internal/observability"
)

const (
	// outboxStopTimeout bounds worker shutdown during serve shutdown.
	outboxStopTimeout = 10 * time.Second
)

// outboxRuntime owns the worker goroutine used by the control plane and the
// manager inbound handlers enqueue outbound envelopes into.
type outboxRuntime struct {
	cancel  context.CancelFunc
	done    chan struct{}
	manager *gateway.OutboxManager
}

// startOutbox recovers interrupted sends, launches the outbox worker, and
// exposes the manager internal origins enqueue into. The worker must start
// before cron so a live run result can be delivered without waiting for the
// next tick.
func startOutbox(ctx context.Context, runtime *Runtime, senders gateway.OutboxSenderResolver) (*outboxRuntime, error) {
	if runtime == nil {
		return nil, model.NewError(model.CodeInvalidInput, "app.outbox", "runtime is nil")
	}
	if senders == nil {
		senders = gateway.OutboxSenderResolverFunc(func(string) (gateway.OutboxSender, bool) {
			return nil, false
		})
	}
	manager, err := gateway.NewOutboxManager(gateway.OutboxManagerOptions{
		Store:    runtime.store,
		Capacity: runtime.controlPlaneLimits().OutboxCapacity,
	})
	if err != nil {
		return nil, gatewayToModelError("app.outbox", err)
	}
	recovery, err := manager.Recover(ctx)
	if err != nil {
		return nil, gatewayToModelError("app.outbox", err)
	}
	if _, err := manager.ExpireLeases(ctx); err != nil {
		return nil, gatewayToModelError("app.outbox", err)
	}
	if recovery.Unknown > 0 {
		runtime.Logger().Warn("recovered ambiguous outbox sends",
			observability.Component("app.outbox"),
			slog.Int64("unknown", recovery.Unknown))
	}
	owner := fmt.Sprintf("app-outbox-%d-%d", os.Getpid(), time.Now().UTC().UnixNano())
	worker, err := gateway.NewOutboxWorker(gateway.OutboxWorkerOptions{
		Manager: manager,
		Senders: senders,
		Owner:   owner,
		Logger:  runtime.Logger(),
	})
	if err != nil {
		return nil, gatewayToModelError("app.outbox", err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	outbox := &outboxRuntime{cancel: cancel, done: make(chan struct{}), manager: manager}
	go func() {
		defer close(outbox.done)
		if err := worker.Run(runCtx); err != nil {
			runtime.Logger().Warn("outbox worker stopped",
				observability.Component("app.outbox"),
				observability.Err(err))
		}
	}()
	runtime.Logger().Info("outbox worker started",
		observability.Component("app.outbox"))
	return outbox, nil
}

// stopOutbox cancels the worker and waits for it to record an interrupted send
// as unknown. It is safe to call more than once.
func stopOutbox(outbox *outboxRuntime) error {
	if outbox == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), outboxStopTimeout)
	defer cancel()
	select {
	case <-outbox.done:
		return nil
	default:
	}
	outbox.cancel()
	select {
	case <-outbox.done:
		return nil
	case <-ctx.Done():
		return model.WrapError(model.CodeTimeout, "app.outbox.stop", ctx.Err())
	}
}
