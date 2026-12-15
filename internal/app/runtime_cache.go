package app

import (
	"context"
	"log/slog"
	"shelton/internal/observability"
	"shelton/internal/session"
	"sort"
	"time"
)

type sessionCacheStats struct {
	Active    int
	Limit     int
	Evictions uint64
	OverCap   bool
}

func effectiveSessionCacheSize(value int) int {
	if value <= 0 {
		return defaultSessionCacheSize
	}
	return value
}

func effectiveSessionIdleTimeout(seconds int) time.Duration {
	if seconds <= 0 {
		return defaultSessionIdleTimeout
	}
	return time.Duration(seconds) * time.Second
}

func (r *Runtime) sessionLimitLocked() int {
	if r.sessionCacheSize <= 0 {
		return defaultSessionCacheSize
	}
	return r.sessionCacheSize
}

func (r *Runtime) sessionIdleLocked() time.Duration {
	if r.sessionIdleTimeout <= 0 {
		return defaultSessionIdleTimeout
	}
	return r.sessionIdleTimeout
}

// startSessionReaper runs the idle scan once a minute. Capacity enforcement is
// synchronous in session(); the reaper only handles time-based eviction.
func (r *Runtime) startSessionReaper() {
	if r.sessionIdleTimeout <= 0 {
		return
	}
	r.reaperStop = make(chan struct{})
	r.reaperDone = make(chan struct{})
	go func() {
		defer close(r.reaperDone)
		ticker := time.NewTicker(sessionReapInterval)
		defer ticker.Stop()
		for {
			select {
			case <-r.reaperStop:
				return
			case now := <-ticker.C:
				r.evictIdleSessions(now.UTC())
			}
		}
	}()
}

func (r *Runtime) stopSessionReaper() {
	if r.reaperStop == nil {
		return
	}
	r.reaperOnce.Do(func() {
		close(r.reaperStop)
		if r.reaperDone != nil {
			<-r.reaperDone
		}
	})
}

// sessionStats returns cache counters for /healthz. It never exposes keys.
func (r *Runtime) sessionStats() sessionCacheStats {
	if r == nil {
		return sessionCacheStats{Limit: defaultSessionCacheSize}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	limit := r.sessionLimitLocked()
	active := len(r.sessions)
	return sessionCacheStats{
		Active:    active,
		Limit:     limit,
		Evictions: r.sessionEvictions,
		OverCap:   active > limit,
	}
}

// touchLocked refreshes a resident session's LRU position. Caller holds r.mu.
func (r *Runtime) touchLocked(managed *runtimeSession) {
	if managed != nil {
		managed.lastUsed = time.Now()
	}
}

// enforceSessionCap evicts the oldest unprotected idle sessions until the
// cache is at or below its soft cap. It never blocks a new session: if every
// older session is protected the excess is retained and reported.
func (r *Runtime) enforceSessionCap() {
	r.enforceSessionCapExcept("")
}

// enforceSessionCapExcept is enforceSessionCap for a caller that is about to
// use one session. That session is never evicted by its own acquire: otherwise
// a create at capacity could close the actor before handing it to the caller.
func (r *Runtime) enforceSessionCapExcept(key string) {
	r.mu.Lock()
	limit := r.sessionLimitLocked()
	if r.closed || r.sessions == nil || len(r.sessions) <= limit {
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	r.evictSessions(time.Now().UTC(), false, key)
}

func (r *Runtime) evictIdleSessions(now time.Time) int {
	return r.evictSessions(now, true, "")
}

type sessionCandidate struct {
	key      string
	managed  *runtimeSession
	lastUsed time.Time
}

// evictSessions scans candidates, removes eligible entries and begins closing
// them under r.mu, then performs the actual close outside the lock. A session
// is eligible only when it is idle, has no queued messages, no live event
// subscriber, no pending approval and no unfinished subagent batch.
func (r *Runtime) evictSessions(now time.Time, idleOnly bool, excludeKey string) int {
	var closing []*runtimeSession
	var warn bool
	var active, limit int
	var evictions uint64

	r.mu.Lock()
	if r.closed || r.sessions == nil {
		r.mu.Unlock()
		return 0
	}
	limit = r.sessionLimitLocked()
	timeout := r.sessionIdleLocked()
	candidates := make([]sessionCandidate, 0, len(r.sessions))
	for key, managed := range r.sessions {
		candidates = append(candidates, sessionCandidate{key: key, managed: managed, lastUsed: managed.lastUsed})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].lastUsed.Equal(candidates[j].lastUsed) {
			return candidates[i].key < candidates[j].key
		}
		return candidates[i].lastUsed.Before(candidates[j].lastUsed)
	})
	pending := r.pendingApprovalSessionIDsLocked()
	for _, candidate := range candidates {
		if candidate.key == excludeKey {
			continue
		}
		if idleOnly && now.Sub(candidate.lastUsed) < timeout {
			continue
		}
		if !r.evictableLocked(candidate.managed, pending) {
			continue
		}
		if r.sessions[candidate.key] != candidate.managed {
			continue
		}
		delete(r.sessions, candidate.key)
		candidate.managed.beginClose()
		r.sessionEvictions++
		closing = append(closing, candidate.managed)
		if !idleOnly && len(r.sessions) <= limit {
			break
		}
	}
	active = len(r.sessions)
	evictions = r.sessionEvictions
	over := active > limit
	if over && !r.sessionOverCapWarned {
		warn = true
		r.sessionOverCapWarned = true
	}
	if !over {
		r.sessionOverCapWarned = false
	}
	r.mu.Unlock()

	if len(closing) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), runtimeShutdownTimeout)
		defer cancel()
		for _, managed := range closing {
			if err := managed.close(ctx); err != nil {
				r.logger.Warn("close evicted session",
					observability.Component("app.runtime"),
					observability.SessionID(managed.currentSessionID()),
					observability.Err(err))
			}
		}
	}
	if warn {
		r.logger.Warn("session cache is over its soft cap",
			observability.Component("app.runtime"),
			slog.Int("active_sessions", active),
			slog.Int("session_cache_size", limit),
			slog.Uint64("evictions", evictions))
	}
	return len(closing)
}

// pendingApprovalSessionIDsLocked snapshots the session segments with an
// unresolved approval. Caller holds r.mu.
func (r *Runtime) pendingApprovalSessionIDsLocked() map[string]struct{} {
	if r.approvals == nil {
		return nil
	}
	pending := r.approvals.Pending()
	if len(pending) == 0 {
		return nil
	}
	ids := make(map[string]struct{}, len(pending))
	for _, request := range pending {
		if request.SessionID != "" {
			ids[request.SessionID] = struct{}{}
		}
	}
	return ids
}

// evictableLocked applies the protection rules from design.md §27.6. Caller
// holds r.mu.
func (r *Runtime) evictableLocked(managed *runtimeSession, pending map[string]struct{}) bool {
	if managed == nil || managed.actor == nil {
		return false
	}
	if managed.actor.State() != session.StateIdle || managed.actor.Pending() != 0 {
		return false
	}
	if managed.events != nil && managed.events.SubscriberCount() != 0 {
		return false
	}
	if managed.hasAnySessionID(pending) {
		return false
	}
	if r.subagents != nil && r.subagents.HasUnfinishedForParent(managed.conversationID) {
		return false
	}
	return true
}

// touchApprovalSession keeps the owner of a pending approval resident while a
// frontend resolves it. ResolveApproval only receives the approval id, so the
// session segment is recovered from the broker's pending snapshot.
func (r *Runtime) touchApprovalSession(id string) {
	if r == nil || r.approvals == nil || id == "" {
		return
	}
	var sessionID string
	for _, request := range r.approvals.Pending() {
		if request.ID == id {
			sessionID = request.SessionID
			break
		}
	}
	if sessionID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, managed := range r.sessions {
		if managed.hasSessionID(sessionID) {
			r.touchLocked(managed)
			return
		}
	}
}
