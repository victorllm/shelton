package app

import (
	"context"
	"log/slog"
	"shelton/internal/curator"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/session"
	"time"
)

// startCuratorReviewer starts the debounced idle-review loop. It is a no-op
// when no curator service was assembled.
func (r *Runtime) startCuratorReviewer() {
	if r.curator == nil || r.curatorWake == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.curatorCancel = cancel
	go r.curatorLoop(ctx)
}

// noteCuratorActivity remembers the latest active session and resets the idle
// review timer. It never blocks the session watch loop.
func (r *Runtime) noteCuratorActivity(sessionID string) {
	if r.curator == nil || r.curatorWake == nil {
		return
	}
	if sessionID != "" {
		r.curatorMu.Lock()
		r.curatorSession = sessionID
		r.curatorMu.Unlock()
	}
	select {
	case r.curatorWake <- struct{}{}:
	default:
	}
}

func (r *Runtime) curatorLoop(ctx context.Context) {
	defer close(r.curatorDone)
	delay := r.curatorReviewDelay
	if delay <= 0 {
		delay = curator.DefaultReviewDelay
	}
	var timer *time.Timer
	var fire <-chan time.Time
	reset := func() {
		if timer == nil {
			timer = time.NewTimer(delay)
			fire = timer.C
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(delay)
	}
	for {
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case <-r.curatorWake:
			reset()
		case <-fire:
			timer = nil
			fire = nil
			r.runCuratorReview(ctx)
		}
	}
}

func (r *Runtime) runCuratorReview(parent context.Context) {
	if r.curator == nil {
		return
	}
	r.curatorMu.Lock()
	sessionID := r.curatorSession
	r.curatorMu.Unlock()

	ctx, cancel := context.WithTimeout(parent, runtimeCuratorTimeout)
	defer cancel()
	result, err := r.curator.Review(ctx, sessionID)
	if err != nil {
		if parent.Err() == nil && !model.IsCode(err, model.CodeCanceled) {
			r.logger.Warn("curator review failed",
				observability.Component("app.runtime"),
				observability.Err(err))
		}
		return
	}
	if len(result.Suggestions) == 0 {
		return
	}
	r.logger.Info("curator review added suggestions",
		observability.Component("app.runtime"),
		slog.Int("suggestions", len(result.Suggestions)),
		slog.Int("auto_applied", result.AutoApplied),
		slog.Bool("model_used", result.ModelUsed))
}

// scheduleBackgroundCompact starts at most one detached post-turn compaction
// for a gateway session. It never blocks the actor outcome loop.
func (r *Runtime) scheduleBackgroundCompact(managed *runtimeSession) {
	if managed == nil || r.config() == nil || r.config().Context.GatewayThreshold <= 0 ||
		r.config().Context.GatewayThreshold >= 1 {
		return
	}
	if !managed.backgroundCompacting.CompareAndSwap(false, true) {
		return
	}
	r.backgroundMu.Lock()
	if r.backgroundClosed || r.backgroundCtx == nil {
		r.backgroundMu.Unlock()
		managed.backgroundCompacting.Store(false)
		return
	}
	r.backgroundWG.Add(1)
	r.backgroundMu.Unlock()
	go func() {
		defer managed.backgroundCompacting.Store(false)
		defer r.backgroundWG.Done()
		ctx, cancel := context.WithTimeout(r.backgroundCtx, backgroundCompactionTimeout)
		defer cancel()
		r.backgroundCompact(ctx, managed)
	}()
}

// backgroundCompact compacts a gateway session after a completed turn when
// the estimate reaches context.gateway_threshold and the actor is still idle.
// It is best-effort: a new turn wins, and failures are logged but not surfaced
// to the conversation.
func (r *Runtime) backgroundCompact(ctx context.Context, managed *runtimeSession) {
	if managed.isClosed() || r.lookupSession(managed.key) != managed {
		return
	}
	sessionID := managed.currentSessionID()
	if sessionID == "" {
		return
	}
	if managed.switching.Load() {
		return
	}
	managed.lifecycle.RLock()
	defer managed.lifecycle.RUnlock()
	if managed.isClosed() || r.lookupSession(managed.key) != managed {
		return
	}
	// The actor publishes the turn outcome just before its run loop flips back
	// to idle. Give that hand-off a short bounded window; a new turn keeps the
	// actor busy and wins.
	idleDeadline := time.Now().Add(time.Second)
	for managed.actor.State() != session.StateIdle || managed.actor.Pending() > 0 {
		if time.Now().After(idleDeadline) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
	should, estimate, err := managed.runner.ShouldCompactAt(ctx, sessionID, r.config().Context.GatewayThreshold)
	if err != nil {
		r.logger.Warn("background compaction estimate failed",
			observability.Component("app.runtime"),
			observability.SessionID(sessionID),
			observability.Err(err))
		return
	}
	if !should {
		return
	}
	result, err := managed.actor.CompactWithReason(ctx, "background")
	if err != nil {
		if !model.IsCode(err, model.CodeConflict) && !model.IsCode(err, model.CodeCanceled) {
			r.logger.Warn("background compaction failed",
				observability.Component("app.runtime"),
				observability.SessionID(sessionID),
				observability.Err(err))
		}
		return
	}
	if result.PreviousSessionID != "" && result.PreviousSessionID != result.SessionID {
		r.approvals.ClearSession(result.PreviousSessionID)
	}
	if result.Compressed && result.SessionID != "" {
		managed.adopt(result.SessionID, true)
	}
	r.logger.Info("background compaction completed",
		observability.Component("app.runtime"),
		observability.SessionID(result.SessionID),
		slog.Int("estimated_tokens", estimate.EstimatedTokens),
		slog.Bool("compressed", result.Compressed))
}
