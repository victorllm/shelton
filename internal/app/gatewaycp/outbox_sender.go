package gatewaycp

import (
	"context"
	"fmt"
	"strings"

	"shelton/internal/gateway"
	"shelton/internal/model"
)

// deliveryOutboxSender adapts the legacy gateway.Delivery to the outbox
// sender surface. It keeps text splitting and Markdown fallback identical to
// the old cron path while the outbox worker owns retries and leases.
type DeliveryOutboxSender struct {
	channel  string
	delivery *gateway.Delivery
}

func NewDeliveryOutboxSender(channel string, delivery *gateway.Delivery) *DeliveryOutboxSender {
	return &DeliveryOutboxSender{channel: channel, delivery: delivery}
}

// Send implements gateway.OutboxSender. It does not start or stop the
// adapter: the legacy router owns that lifecycle until the M5-12 cutover.
func (s *DeliveryOutboxSender) Send(ctx context.Context, envelope gateway.Envelope) (gateway.Receipt, error) {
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
		return gateway.Receipt{}, ClassifyOutboxSendError(err)
	}
	return gateway.Receipt{}, nil
}

// ClassifyOutboxSendError maps an adapter/Delivery failure to the channel
// classification the outbox worker uses. Unclassified errors stay unknown so
// an ambiguous send is never retried automatically.
func ClassifyOutboxSendError(err error) error {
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

var _ gateway.OutboxSender = (*DeliveryOutboxSender)(nil)
