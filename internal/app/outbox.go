package app

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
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
		Capacity: runtime.controlPlaneLimits().outboxCapacity,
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

// deliveryOutboxSender adapts the legacy gateway.Delivery to the outbox
// sender surface. It keeps text splitting and Markdown fallback identical to
// the old cron path while the outbox worker owns retries and leases.
type deliveryOutboxSender struct {
	channel  string
	delivery *gateway.Delivery
}

func newDeliveryOutboxSender(channel string, delivery *gateway.Delivery) *deliveryOutboxSender {
	return &deliveryOutboxSender{channel: channel, delivery: delivery}
}

// Send implements gateway.OutboxSender. It does not start or stop the
// adapter: the legacy router owns that lifecycle until the M5-12 cutover.
func (s *deliveryOutboxSender) Send(ctx context.Context, envelope gateway.Envelope) (gateway.Receipt, error) {
	if s == nil || s.delivery == nil {
		return gateway.Receipt{}, gateway.NewChannelError(gateway.ChannelErrorPermanent,
			"outbox sender has no delivery adapter", nil)
	}
	target := envelope.Target.Delivery
	if s.channel == "" || !strings.EqualFold(strings.TrimSpace(target.Channel), s.channel) {
		return gateway.Receipt{}, gateway.NewChannelError(gateway.ChannelErrorPermanent,
			"delivery target channel does not match this sender", nil)
	}
	if len(envelope.Content.Attachments) > 0 {
		return gateway.Receipt{}, gateway.NewChannelError(gateway.ChannelErrorUnsupported,
			"cron/internal outbox delivery does not support attachments", nil)
	}
	if strings.TrimSpace(envelope.Content.Text) == "" {
		return gateway.Receipt{}, gateway.NewChannelError(gateway.ChannelErrorPermanent,
			"outbound message is empty", nil)
	}
	err := s.delivery.SendText(ctx, target.Peer, target.Thread, envelope.Content.ReplyTo,
		envelope.Content.Text)
	if err != nil {
		return gateway.Receipt{}, classifyOutboxSendError(err)
	}
	return gateway.Receipt{}, nil
}

// classifyOutboxSendError maps an adapter/Delivery failure to the channel
// classification the outbox worker uses. Unclassified errors stay unknown so
// an ambiguous send is never retried automatically.
func classifyOutboxSendError(err error) error {
	if err == nil {
		return nil
	}
	if retryAfter, retryable := gateway.IsRetryable(err); retryable {
		kind := gateway.ChannelErrorRetryable
		if retryAfter > 0 {
			kind = gateway.ChannelErrorRateLimited
		}
		return &gateway.ChannelError{
			Kind:            kind,
			Message:         "channel send failed",
			RetryAfterDelay: retryAfter,
		}
	}
	switch {
	case model.IsCode(err, model.CodeUnavailable):
		return &gateway.ChannelError{Kind: gateway.ChannelErrorRetryable,
			Message: "channel is unavailable"}
	case model.IsCode(err, model.CodeUnauthorized), model.IsCode(err, model.CodeForbidden),
		model.IsCode(err, model.CodeNotFound), model.IsCode(err, model.CodeInvalidInput):
		return &gateway.ChannelError{Kind: gateway.ChannelErrorPermanent,
			Message: fmt.Sprintf("channel rejected the message (%s)", model.CodeOf(err))}
	default:
		return &gateway.ChannelError{Kind: gateway.ChannelErrorUnknown,
			Message: "channel send failed without a safe retry classification",
			Cause:   err}
	}
}

var _ gateway.OutboxSender = (*deliveryOutboxSender)(nil)
var _ gateway.OutboxSenderResolver = (*gatewayRunner)(nil)
