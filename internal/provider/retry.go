package provider

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"

	"shelton/internal/model"
)

const (
	defaultRetryInitialBackoff = 500 * time.Millisecond
	defaultRetryMaxBackoff     = 5 * time.Second
	maxRetryAttempts           = 5
)

// RetryOptions configures bounded retries for one provider target. Retries
// only happen before any visible text, reasoning or tool call has been
// emitted; a partially streamed answer is never replayed.
type RetryOptions struct {
	MaxAttempts    int
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
}

// NewRetryProvider wraps inner with bounded retries. MaxAttempts <= 1 returns
// inner unchanged.
func NewRetryProvider(inner Provider, options RetryOptions) (Provider, error) {
	if inner == nil {
		return nil, model.NewError(model.CodeInvalidInput, "provider.retry", "provider is nil")
	}
	attempts := options.MaxAttempts
	if attempts <= 1 {
		return inner, nil
	}
	if attempts > maxRetryAttempts {
		return nil, model.NewError(model.CodeInvalidInput, "provider.retry",
			"max attempts must be between 1 and 5")
	}
	initial := options.InitialBackoff
	if initial <= 0 {
		initial = defaultRetryInitialBackoff
	}
	maxBackoff := options.MaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = defaultRetryMaxBackoff
	}
	if maxBackoff < initial {
		return nil, model.NewError(model.CodeInvalidInput, "provider.retry",
			"max backoff must not be less than the initial backoff")
	}
	return &retryProvider{inner: inner, attempts: attempts, initial: initial, maxBackoff: maxBackoff}, nil
}

type retryProvider struct {
	inner      Provider
	attempts   int
	initial    time.Duration
	maxBackoff time.Duration
}

func (p *retryProvider) Name() string { return p.inner.Name() }

func (p *retryProvider) Stream(ctx context.Context, request Request) (<-chan Event, error) {
	if ctx == nil {
		return nil, model.NewError(model.CodeInvalidInput, "provider.retry", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, model.WrapError(model.CodeCanceled, "provider.retry", err)
	}
	events := make(chan Event, 64)
	go func() {
		defer close(events)
		p.run(ctx, request, events)
	}()
	return events, nil
}

func (p *retryProvider) run(ctx context.Context, request Request, events chan<- Event) {
	var lastErr error
	for attempt := 1; attempt <= p.attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			sendFallbackEvent(ctx, events, Event{
				Type: EventError,
				Err:  model.WrapError(model.CodeCanceled, "provider.retry", err),
			})
			return
		}
		stream, err := p.inner.Stream(ctx, request)
		if err != nil {
			lastErr = err
			if retryableSameTarget(err) && attempt < p.attempts {
				if !p.wait(ctx, attempt, err, events) {
					return
				}
				continue
			}
			sendFallbackError(ctx, events, err)
			return
		}

		buffered := make([]Event, 0, 4)
		visible := false
		completed := false
		var streamErr error
		for event := range stream {
			switch event.Type {
			case EventTextDelta, EventReasoningDelta:
				if event.Text != "" {
					visible = true
				}
				if visible {
					if !flushEvents(ctx, events, buffered) {
						return
					}
					buffered = buffered[:0]
					if !sendFallbackEvent(ctx, events, event) {
						return
					}
				} else {
					buffered = append(buffered, event)
				}
			case EventToolCall:
				if event.ToolCall != nil {
					visible = true
				}
				if visible {
					if !flushEvents(ctx, events, buffered) {
						return
					}
					buffered = buffered[:0]
					if !sendFallbackEvent(ctx, events, event) {
						return
					}
				} else {
					buffered = append(buffered, event)
				}
			case EventError:
				streamErr = event.Err
				if streamErr == nil {
					streamErr = model.NewError(model.CodeProvider, "provider.retry",
						"error event has no error")
				}
			case EventCompleted:
				if visible {
					if !sendFallbackEvent(ctx, events, event) {
						return
					}
				} else {
					if !flushEvents(ctx, events, buffered) {
						return
					}
					if !sendFallbackEvent(ctx, events, event) {
						return
					}
				}
				completed = true
			default:
				if visible {
					if !sendFallbackEvent(ctx, events, event) {
						return
					}
				} else {
					buffered = append(buffered, event)
				}
			}
			if visible && len(buffered) > 0 {
				if !flushEvents(ctx, events, buffered) {
					return
				}
				buffered = buffered[:0]
			}
			if streamErr != nil {
				break
			}
			if completed {
				return
			}
		}
		if completed {
			return
		}
		if streamErr == nil {
			streamErr = model.NewError(model.CodeProvider, "provider.retry",
				"provider stream ended without a completed event")
		}
		lastErr = streamErr
		if ctx.Err() != nil {
			sendFallbackEvent(ctx, events, Event{
				Type: EventError,
				Err:  model.WrapError(model.CodeCanceled, "provider.retry", ctx.Err()),
			})
			return
		}
		if !visible && retryableSameTarget(streamErr) && attempt < p.attempts {
			if !p.wait(ctx, attempt, streamErr, events) {
				return
			}
			continue
		}
		sendFallbackError(ctx, events, streamErr)
		return
	}
	if lastErr == nil {
		lastErr = model.NewError(model.CodeUnavailable, "provider.retry",
			"provider retries exhausted")
	}
	sendFallbackError(ctx, events, lastErr)
}

func (p *retryProvider) wait(ctx context.Context, attempt int, err error, events chan<- Event) bool {
	delay := p.initial
	for i := 1; i < attempt; i++ {
		if delay >= p.maxBackoff/2 {
			delay = p.maxBackoff
			break
		}
		delay *= 2
	}
	if delay > p.maxBackoff {
		delay = p.maxBackoff
	}
	var modelErr *model.Error
	if errors.As(err, &modelErr) && modelErr.RetryAfter > 0 {
		delay = modelErr.RetryAfter
		if delay > p.maxBackoff {
			delay = p.maxBackoff
		}
	}
	if jitter := delay / 4; jitter > 0 {
		delay = delay - jitter + time.Duration(rand.Int64N(int64(2*jitter)+1))
	}
	if delay > p.maxBackoff {
		delay = p.maxBackoff
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		sendFallbackEvent(ctx, events, Event{
			Type: EventError,
			Err:  model.WrapError(model.CodeCanceled, "provider.retry", ctx.Err()),
		})
		return false
	}
}

func retryableSameTarget(err error) bool {
	switch model.CodeOf(err) {
	case model.CodeRateLimited, model.CodeTimeout, model.CodeUnavailable:
		return true
	case model.CodeProvider:
		return model.IsRetryable(err)
	default:
		return false
	}
}

func flushEvents(ctx context.Context, events chan<- Event, buffered []Event) bool {
	for _, event := range buffered {
		if !sendFallbackEvent(ctx, events, event) {
			return false
		}
	}
	return true
}
