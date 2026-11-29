package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"shelton/internal/model"
	"shelton/internal/observability"
)

const (
	defaultSendAttempts = 3
	defaultSendBackoff  = 500 * time.Millisecond
	defaultTextLimit    = 4000
)

// Delivery splits text, applies Markdown fallback, and retries transient send
// failures with backoff. It never retries forever and never logs message text.
type Delivery struct {
	adapter PlatformAdapter
	logger  *slog.Logger
	// Attempts includes the initial try. Non-positive selects 3.
	Attempts int
	// Backoff is the initial retry delay. Non-positive selects 500ms.
	Backoff time.Duration
	// Sleep is injectable for tests.
	Sleep func(ctx context.Context, delay time.Duration) error
}

// NewDelivery creates a Delivery for adapter.
func NewDelivery(adapter PlatformAdapter, logger *slog.Logger) *Delivery {
	if logger == nil {
		logger = slog.Default()
	}
	return &Delivery{adapter: adapter, logger: logger}
}

// Send sends one outbound message, splitting text and attachments into
// platform-sized sends. The first text chunk carries the reply/thread context;
// attachments are sent as separate follow-up messages.
func (d *Delivery) Send(ctx context.Context, message OutboundMessage) error {
	if d == nil || d.adapter == nil {
		return model.NewError(model.CodeInternal, "gateway.delivery", "delivery has no adapter")
	}
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "gateway.delivery", "context is nil")
	}
	capabilities := d.adapter.Capabilities()
	limit := capabilities.MaxTextLength
	if limit <= 0 {
		limit = defaultTextLimit
	}
	parts := SplitText(message.Text, limit)
	first := true
	for _, part := range parts {
		chunk := message
		chunk.Text = part
		chunk.Attachments = nil
		chunk.Markdown = message.Markdown && capabilities.Markdown
		if !first {
			chunk.ReplyTo = ""
		}
		if err := d.sendWithRetry(ctx, chunk); err != nil {
			return err
		}
		first = false
	}
	for _, attachment := range message.Attachments {
		if !capabilities.Media {
			return model.NewError(model.CodeUnavailable, "gateway.delivery",
				fmt.Sprintf("%s does not support media", d.adapter.Name()))
		}
		chunk := message
		chunk.Text = ""
		chunk.Markdown = false
		chunk.Attachments = []OutboundAttachment{attachment}
		chunk.ReplyTo = ""
		if first {
			// No text was sent, so the attachment is the reply anchor.
			chunk.ReplyTo = message.ReplyTo
			first = false
		}
		if err := d.sendWithRetry(ctx, chunk); err != nil {
			return err
		}
	}
	if first {
		return model.NewError(model.CodeInvalidInput, "gateway.delivery", "outbound message is empty")
	}
	return nil
}

// SendText is a convenience wrapper for command and error replies.
func (d *Delivery) SendText(ctx context.Context, chatID, threadID, replyTo, text string) error {
	return d.Send(ctx, OutboundMessage{
		ChatID:   chatID,
		ThreadID: threadID,
		ReplyTo:  replyTo,
		Text:     text,
		Markdown: true,
	})
}

func (d *Delivery) sendWithRetry(ctx context.Context, message OutboundMessage) error {
	err := d.sendAttempts(ctx, message)
	if err == nil || !message.Markdown {
		return err
	}
	// Markdown conversion is platform-specific; when the formatted message is
	// rejected, degrade to plain text before giving up (design.md §13.6).
	plain := message
	plain.Markdown = false
	plainErr := d.sendAttempts(ctx, plain)
	if plainErr == nil {
		d.logger.Warn("gateway message fell back to plain text",
			observability.Component("gateway.delivery"),
			slog.String("platform", d.adapter.Name()),
			slog.String("chat_id", message.ChatID),
			observability.Err(err))
		return nil
	}
	return plainErr
}

func (d *Delivery) sendAttempts(ctx context.Context, message OutboundMessage) error {
	attempts := d.Attempts
	if attempts <= 0 {
		attempts = defaultSendAttempts
	}
	backoff := d.Backoff
	if backoff <= 0 {
		backoff = defaultSendBackoff
	}
	for attempt := 1; ; attempt++ {
		receipt, err := d.adapter.Send(ctx, message)
		if err == nil {
			_ = receipt
			return nil
		}
		if ctx.Err() != nil {
			return model.WrapError(model.CodeCanceled, "gateway.delivery", ctx.Err())
		}
		retryAfter, retryable := IsRetryable(err)
		if !retryable || attempt >= attempts {
			return err
		}
		delay := backoff
		for i := 1; i < attempt; i++ {
			delay *= 2
		}
		if retryAfter > delay {
			delay = retryAfter
		}
		d.logger.Warn("gateway send failed; retrying",
			observability.Component("gateway.delivery"),
			slog.String("platform", d.adapter.Name()),
			slog.String("chat_id", message.ChatID),
			slog.Int("attempt", attempt),
			slog.Duration("delay", delay),
			observability.Err(err))
		if err := d.sleep(ctx, delay); err != nil {
			return err
		}
	}
}

func (d *Delivery) sleep(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return nil
	}
	if d.Sleep != nil {
		return d.Sleep(ctx, delay)
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return model.WrapError(model.CodeCanceled, "gateway.delivery", ctx.Err())
	case <-timer.C:
		return nil
	}
}
