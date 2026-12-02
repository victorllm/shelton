package provider

import (
	"context"
	"sync"
	"time"

	"shelton/internal/model"
)

const (
	// DefaultBreakerThreshold is the number of consecutive fallbackable
	// failures that opens a target's circuit breaker.
	DefaultBreakerThreshold = 3
	// DefaultBreakerCooldown is how long a broken target is skipped.
	DefaultBreakerCooldown = 60 * time.Second
)

// FallbackOptions configures a fallback provider chain. Zero values select the
// package defaults. Breakers may be shared between chains so repeated
// Resolve calls for the same target observe the same circuit state.
type FallbackOptions struct {
	Breakers *BreakerRegistry
}

// BreakerRegistry tracks per-target circuit breakers. It is safe for
// concurrent use.
type BreakerRegistry struct {
	mu        sync.Mutex
	states    map[string]*breakerState
	threshold int
	cooldown  time.Duration
	now       func() time.Time
}

type breakerState struct {
	consecutive int
	openUntil   time.Time
}

// NewBreakerRegistry returns an empty registry. threshold <= 0 selects
// DefaultBreakerThreshold; cooldown <= 0 selects DefaultBreakerCooldown.
func NewBreakerRegistry(threshold int, cooldown time.Duration) *BreakerRegistry {
	if threshold <= 0 {
		threshold = DefaultBreakerThreshold
	}
	if cooldown <= 0 {
		cooldown = DefaultBreakerCooldown
	}
	return &BreakerRegistry{
		states:    make(map[string]*breakerState),
		threshold: threshold,
		cooldown:  cooldown,
		now:       time.Now,
	}
}

func (r *BreakerRegistry) state(key string) *breakerState {
	state := r.states[key]
	if state == nil {
		state = &breakerState{}
		r.states[key] = state
	}
	return state
}

// Allow reports whether a target may be attempted now.
func (r *BreakerRegistry) Allow(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.state(key)
	return state.openUntil.IsZero() || !r.now().Before(state.openUntil)
}

// RecordSuccess closes a target's breaker and resets its failure count.
func (r *BreakerRegistry) RecordSuccess(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.state(key)
	state.consecutive = 0
	state.openUntil = time.Time{}
}

// RecordFailure counts one fallbackable failure and opens the breaker once the
// threshold is reached. A failure after the cooldown re-opens it immediately
// because the consecutive count is retained until a success.
func (r *BreakerRegistry) RecordFailure(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.state(key)
	state.consecutive++
	if state.consecutive >= r.threshold {
		state.openUntil = r.now().Add(r.cooldown)
	}
}

// Open reports whether a target is currently circuit-broken. It is intended
// for diagnostics and tests.
func (r *BreakerRegistry) Open(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.state(key)
	return !state.openUntil.IsZero() && r.now().Before(state.openUntil)
}

// fallbackProvider tries an ordered list of targets. It replaces the request
// model for each attempt and only falls through when the failed attempt did not
// emit any visible output, so a partially streamed answer is never duplicated.
type fallbackProvider struct {
	primary  Target
	targets  []Target
	breakers *BreakerRegistry
}

// NewFallbackProvider wraps primary with an ordered fallback chain. The
// returned provider reports the primary name and preserves primary/model
// metadata on the Target; events from a fallback attempt carry the target that
// actually served the request.
func NewFallbackProvider(primary Target, fallbacks []Target, options FallbackOptions) (Provider, error) {
	primary = normalizeTarget(primary)
	if primary.Provider == nil {
		return nil, model.NewError(model.CodeInvalidInput, "provider.fallback", "primary provider is nil")
	}
	if primary.Model == "" {
		return nil, model.NewError(model.CodeInvalidInput, "provider.fallback", "primary model is empty")
	}
	breakers := options.Breakers
	if breakers == nil {
		breakers = NewBreakerRegistry(0, 0)
	}

	targets := []Target{primary}
	seen := map[string]bool{targetKey(primary): true}
	for _, fallback := range fallbacks {
		fallback = normalizeTarget(fallback)
		if fallback.Provider == nil || fallback.Model == "" {
			continue
		}
		key := targetKey(fallback)
		if seen[key] {
			continue
		}
		seen[key] = true
		targets = append(targets, fallback)
	}
	return &fallbackProvider{primary: primary, targets: targets, breakers: breakers}, nil
}

func (f *fallbackProvider) Name() string { return f.primary.ProviderName }

// Stream executes the first eligible target and falls through on a
// fallbackable failure. All errors are delivered as EventError so the caller
// sees a uniform result whether the failure happened before or inside a
// stream.
func (f *fallbackProvider) Stream(ctx context.Context, request Request) (<-chan Event, error) {
	if ctx == nil {
		return nil, model.NewError(model.CodeInvalidInput, "provider.fallback", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, model.WrapError(model.CodeCanceled, "provider.fallback", err)
	}
	events := make(chan Event, 64)
	go func() {
		defer close(events)
		f.run(ctx, request, events)
	}()
	return events, nil
}

func (f *fallbackProvider) run(ctx context.Context, request Request, events chan<- Event) {
	eligible := make([]Target, 0, len(f.targets))
	for _, target := range f.targets {
		if f.breakers.Allow(targetKey(target)) {
			eligible = append(eligible, target)
		}
	}
	if len(eligible) == 0 {
		sendFallbackEvent(ctx, events, Event{
			Type: EventError,
			Err: model.NewError(model.CodeUnavailable, "provider.fallback",
				"all providers are temporarily unavailable"),
		})
		return
	}

	var lastErr error
	for index, target := range eligible {
		if err := ctx.Err(); err != nil {
			sendFallbackEvent(ctx, events, Event{
				Type: EventError,
				Err:  model.WrapError(model.CodeCanceled, "provider.fallback", err),
			})
			return
		}

		attempt := request
		attempt.Model = target.Model
		if target.Info.MaxOutputTokens > 0 &&
			(attempt.MaxTokens <= 0 || attempt.MaxTokens > target.Info.MaxOutputTokens) {
			attempt.MaxTokens = target.Info.MaxOutputTokens
		}

		stream, err := target.Provider.Stream(ctx, attempt)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil || !fallbackable(err) {
				sendFallbackError(ctx, events, err)
				return
			}
			// Only infrastructure failures open a breaker; a malformed request
			// would fail identically on every target and must not poison it.
			f.breakers.RecordFailure(targetKey(target))
			continue
		}

		result, visible, consumeErr := f.consume(ctx, stream, events)
		if consumeErr == nil {
			f.breakers.RecordSuccess(targetKey(target))
			f.emitResult(ctx, events, target, result)
			return
		}
		lastErr = consumeErr
		if ctx.Err() != nil {
			sendFallbackEvent(ctx, events, Event{
				Type: EventError,
				Err:  model.WrapError(model.CodeCanceled, "provider.fallback", ctx.Err()),
			})
			return
		}
		if !fallbackable(consumeErr) {
			sendFallbackError(ctx, events, consumeErr)
			return
		}
		f.breakers.RecordFailure(targetKey(target))
		if !visible && index < len(eligible)-1 {
			continue
		}
		sendFallbackError(ctx, events, consumeErr)
		return
	}

	if lastErr == nil {
		lastErr = model.NewError(model.CodeUnavailable, "provider.fallback",
			"all providers are temporarily unavailable")
	}
	sendFallbackError(ctx, events, lastErr)
}

type attemptResult struct {
	usage        *model.Usage
	message      *model.Message
	finishReason string
}

// consume forwards deltas from one attempt and buffers its final result. It
// returns visible=true once any text, reasoning or tool call was observed.
func (f *fallbackProvider) consume(ctx context.Context, stream <-chan Event, events chan<- Event) (attemptResult, bool, error) {
	var (
		result      attemptResult
		visible     bool
		completed   bool
		streamError error
	)
	for event := range stream {
		switch event.Type {
		case EventStarted:
			if !sendFallbackEvent(ctx, events, event) {
				return result, visible, ctx.Err()
			}
		case EventTextDelta, EventReasoningDelta:
			if event.Text != "" {
				visible = true
			}
			if !sendFallbackEvent(ctx, events, event) {
				return result, visible, ctx.Err()
			}
		case EventToolCall:
			if event.ToolCall != nil {
				visible = true
			}
		case EventUsage:
			if event.Usage != nil {
				usage := *event.Usage
				result.usage = &usage
			}
		case EventCompleted:
			if event.Message == nil {
				streamError = model.NewError(model.CodeProvider, "provider.fallback",
					"completed event has no message")
				continue
			}
			message := *event.Message
			result.message = &message
			result.finishReason = event.FinishReason
			completed = true
		case EventError:
			streamError = event.Err
			if streamError == nil {
				streamError = model.NewError(model.CodeProvider, "provider.fallback",
					"error event has no error")
			}
		}
	}
	if streamError != nil {
		return result, visible, streamError
	}
	if !completed || result.message == nil {
		return result, visible, model.NewError(model.CodeProvider, "provider.fallback",
			"provider stream ended without a completed event")
	}
	return result, visible, nil
}

func (f *fallbackProvider) emitResult(ctx context.Context, events chan<- Event, target Target, result attemptResult) {
	if result.message == nil {
		return
	}
	for _, call := range result.message.ToolCalls {
		callCopy := call
		event := Event{Type: EventToolCall, ToolCall: &callCopy}
		annotateTarget(&event, target)
		if !sendFallbackEvent(ctx, events, event) {
			return
		}
	}
	if result.usage != nil {
		usage := *result.usage
		event := Event{Type: EventUsage, Usage: &usage}
		annotateTarget(&event, target)
		if !sendFallbackEvent(ctx, events, event) {
			return
		}
	}
	message := *result.message
	event := Event{Type: EventCompleted, Message: &message, FinishReason: result.finishReason}
	annotateTarget(&event, target)
	sendFallbackEvent(ctx, events, event)
}

func annotateTarget(event *Event, target Target) {
	event.ProviderName = target.ProviderName
	event.Model = target.Model
	info := target.Info
	event.Info = &info
}

func normalizeTarget(target Target) Target {
	if target.ProviderName == "" && target.Provider != nil {
		target.ProviderName = target.Provider.Name()
	}
	if target.Model != "" && target.Info.ID == "" {
		target.Info = ConservativeModelInfo(target.Model)
		target.Info.Provider = target.ProviderName
	}
	return target
}

func targetKey(target Target) string {
	return target.ProviderName + "/" + target.Model
}

// fallbackable reports whether another provider may satisfy the request.
// Caller cancellation and malformed requests are never retried on a fallback.
func fallbackable(err error) bool {
	switch model.CodeOf(err) {
	case model.CodeUnauthorized, model.CodeForbidden, model.CodeRateLimited,
		model.CodeTimeout, model.CodeUnavailable:
		return true
	case model.CodeProvider:
		return model.IsRetryable(err)
	default:
		return false
	}
}

func sendFallbackError(ctx context.Context, events chan<- Event, err error) {
	sendFallbackEvent(ctx, events, Event{Type: EventError, Err: err})
}

func sendFallbackEvent(ctx context.Context, events chan<- Event, event Event) bool {
	select {
	case events <- event:
		return true
	case <-ctx.Done():
		return false
	}
}
