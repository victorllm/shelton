package app

import (
	"context"
	"log/slog"
	"time"

	"shelton/internal/agent"
	"shelton/internal/app/agentops"
	"shelton/internal/app/kernel"
	"shelton/internal/app/toolruntime"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/session"
	"shelton/internal/store/sqlite"
	"shelton/internal/tool"
)

// session_deps_adapter.go is the app composition adapter for kernel session
// runtime ownership. It supplies Runtime callbacks and delegates state/cache
// operations to kernel.SessionRuntimeState and kernel.Runtime core.

// startSessionReaper runs the cache's periodic idle scan.
func (r *Runtime) sessionCache() *kernel.SessionCache[*runtimeSession] {
	if r == nil || r.core == nil {
		return nil
	}
	return r.core.SessionCache()
}

func (r *Runtime) sessionCacheSupervisor() *kernel.SessionCacheSupervisor[*runtimeSession] {
	if r == nil || r.core == nil {
		return nil
	}
	return r.core.SessionSupervisor()
}

func (r *Runtime) startSessionReaper() {
	if r.sessionCache() == nil {
		return
	}
	r.sessionCacheSupervisor().StartReaper(sessionReapInterval,
		func(managed *runtimeSession) bool {
			return r.evictableLocked(managed, r.pendingApprovalSessionIDsLocked())
		},
		func(closing []*runtimeSession) {
			r.closeEvictedSessions(closing)
		},
		func(stats kernel.SessionRegistryStats) {
			r.logger.Warn("session cache is over its soft cap",
				observability.Component("app.runtime"),
				slog.Int("active_sessions", stats.Active),
				slog.Int("session_cache_size", stats.Limit),
				slog.Uint64("evictions", stats.Evictions))
		})
}

func (r *Runtime) stopSessionReaper() {
	r.sessionCacheSupervisor().StopReaper()
}

// sessionStats returns cache counters for /healthz. It never exposes keys.
func (r *Runtime) sessionStats() kernel.SessionCacheStats {
	if r == nil || r.sessionCache() == nil {
		return kernel.SessionCacheStats{Limit: kernel.DefaultSessionCacheSize}
	}
	stats, ok := r.sessionCacheSupervisor().Stats()
	if !ok {
		return kernel.SessionCacheStats{Limit: kernel.DefaultSessionCacheSize}
	}
	return kernel.SessionCacheStats{
		Active: stats.Active, Limit: stats.Limit,
		Evictions: stats.Evictions, OverCap: stats.OverCap,
	}
}

// touchLocked refreshes a resident session's LRU position.
func (r *Runtime) touchLocked(managed *runtimeSession) {
	if managed != nil && r.sessionCache() != nil {
		r.sessionCache().Touch(managed.Key())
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
	if r.sessionCache() == nil || r.sessionCache().Closed() || r.sessionCache().Len() <= r.sessionCache().Limit() {
		return
	}
	r.evictSessions(time.Now().UTC(), false, key)
}

func (r *Runtime) evictIdleSessions(now time.Time) int {
	return r.evictSessions(now, true, "")
}

// evictSessions delegates candidate selection to the registry and closes the
// selected actors outside the cache lock.
func (r *Runtime) evictSessions(now time.Time, idleOnly bool, excludeKey string) int {
	if r.sessionCache() == nil {
		return 0
	}
	pending := r.pendingApprovalSessionIDsLocked()
	closing, _, warn := r.sessionCacheSupervisor().Evict(now, idleOnly, excludeKey,
		func(managed *runtimeSession) bool { return r.evictableLocked(managed, pending) })
	for _, managed := range closing {
		managed.BeginClose()
	}
	if len(closing) > 0 {
		r.closeEvictedSessions(closing)
	}
	if warn {
		stats := r.sessionStats()
		r.logger.Warn("session cache is over its soft cap",
			observability.Component("app.runtime"),
			slog.Int("active_sessions", stats.Active),
			slog.Int("session_cache_size", stats.Limit),
			slog.Uint64("evictions", stats.Evictions))
	}
	return len(closing)
}

func (r *Runtime) closeEvictedSessions(closing []*runtimeSession) {
	if len(closing) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), runtimeShutdownTimeout)
	defer cancel()
	for _, managed := range closing {
		if err := r.closeManagedSession(ctx, managed); err != nil {
			r.logger.Warn("close evicted session",
				observability.Component("app.runtime"),
				observability.SessionID(managed.CurrentSessionID()),
				observability.Err(err))
		}
	}
}

// pendingApprovalSessionIDsLocked snapshots the session segments with an
// unresolved approval.
func (r *Runtime) pendingApprovalSessionIDsLocked() map[string]struct{} {
	if r.approvals == nil {
		return nil
	}
	return kernel.PendingApprovalSessionIDs(r.approvals.Pending())
}

// evictableLocked applies the protection rules from design.md §27.6.
func (r *Runtime) evictableLocked(managed *runtimeSession, pending map[string]struct{}) bool {
	if managed == nil || managed.Actor() == nil {
		return false
	}
	subscribers := 0
	if managed.Events() != nil {
		subscribers = managed.Events().SubscriberCount()
	}
	return kernel.SessionEvictable(
		managed.Actor().State() == session.StateIdle, managed.Actor().Pending(), subscribers,
		managed.HasAnySessionID(pending),
		r.subagents != nil && r.subagents.HasUnfinishedForParent(managed.ConversationID()),
	)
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
	for _, managed := range r.sessionCache().Values() {
		if managed.HasSessionID(sessionID) {
			r.touchLocked(managed)
			return
		}
	}
}

// openManagedSession resolves the key's persisted binding or creates a new
// conversation in the default workspace. Caller must hold createMu.
func (r *Runtime) openManagedSession(ctx context.Context, key string) (*runtimeSession, error) {
	return r.openManagedSessionFor(ctx, key, "")
}

// openManagedSessionFor plans the open via kernel and constructs the app-side session handle.
func (r *Runtime) openManagedSessionFor(ctx context.Context, key, requestedWorkspace string) (*runtimeSession, error) {
	plan, err := kernel.PlanOpenSession(ctx, key, requestedWorkspace, kernel.OpenPlanSpec{
		Binding: func(ctx context.Context, key string) (kernel.Binding, error) {
			binding, err := r.store.Binding(ctx, key)
			if err != nil {
				return kernel.Binding{}, err
			}
			return toKernelBinding(binding), nil
		},
		GetConversation: r.store.GetConversation,
		CreateConversation: func(ctx context.Context, modelSpec string, now time.Time, parent, workspace string) (string, string, error) {
			return r.createConversation(ctx, modelSpec, now, parent, workspace)
		},
		ResolveActiveSegment: func(ctx context.Context, binding kernel.Binding) (model.Session, error) {
			return r.resolveActiveSegment(ctx, fromKernelBinding(binding))
		},
		WorkspaceForConversation: r.workspaceForConversation,
		BindSession: func(ctx context.Context, binding kernel.Binding) error {
			return r.store.BindSession(ctx, fromKernelBinding(binding))
		},
		DefaultWorkspace: r.defaultWorkspace,
		DefaultModel:     func() string { return r.config().Model.Default },
		SameWorkspace:    agentops.SameWorkspace,
		Now:              func() time.Time { return time.Now().UTC() },
	})
	if err != nil {
		return nil, err
	}
	return r.newRuntimeSession(ctx, plan.Key, plan.ConversationID, plan.SessionID, plan.ModelSpec, plan.Workspace)
}

// resolveActiveSegment follows compression rebinding through the kernel helper.
func (r *Runtime) resolveActiveSegment(ctx context.Context, binding sqlite.Binding) (model.Session, error) {
	return kernel.ResolveActiveSegment(ctx, toKernelBinding(binding), kernel.ResolveActiveSegmentSpec{
		GetSession:        r.store.GetSession,
		ReactivateSession: r.store.ReactivateSession,
		ActiveSession:     r.store.ActiveSession,
		BindSession: func(ctx context.Context, b kernel.Binding) error {
			return r.store.BindSession(ctx, fromKernelBinding(b))
		},
		CreateSession:       r.store.CreateSession,
		AuditSessionStarted: func(session model.Session) { r.audit.SessionStarted(session) },
		NewID:               kernel.NewID,
		DefaultModel:        func() string { return r.config().Model.Default },
		Logger:              r.logger,
	})
}

// createConversation creates a conversation through the kernel helper.
func (r *Runtime) createConversation(ctx context.Context, modelSpec string, now time.Time, parentSessionID, workspace string) (string, string, error) {
	return kernel.CreateConversation(ctx, modelSpec, now, parentSessionID, workspace, kernel.CreateConversationSpec{
		NewID:               kernel.NewID,
		CreateConversation:  r.store.CreateConversation,
		CreateSession:       r.store.CreateSession,
		AuditSessionStarted: func(session model.Session) { r.audit.SessionStarted(session) },
	})
}

// newRuntimeSession builds the per-session runner, event bus and actor. The
// session's tools are rooted at workspace; the workspace stack is acquired for
// the lifetime of the session and released by close.
func (r *Runtime) newRuntimeSession(ctx context.Context, key, conversationID, sessionID, modelSpec, workspace string) (*runtimeSession, error) {
	return kernel.ConstructSession(ctx, kernel.SessionDeps{
		Key: key, ConversationID: conversationID, SessionID: sessionID,
		ModelSpec: modelSpec, Workspace: workspace,
		QueueWhenRunning: r.config().Agent.InterruptBehavior == "queue",
		AcquireStack: func(ctx context.Context, workspace string) (kernel.ToolStackHandle, error) {
			return r.acquireWorkspaceStack(ctx, workspace)
		},
		ReleaseStack: func(stack kernel.ToolStackHandle) {
			if concrete, ok := stack.(*toolruntime.Stack); ok {
				r.releaseWorkspaceStack(concrete)
			}
		},
		BuildRunner: r.buildRunner,
		Stamp:       r.stampStableEventID,
		ObserveSession: func(state *kernel.SessionRuntimeState, id string) {
			r.observeManagedSessionEvent(state, id)
		},
		TurnStore: r.store, Logger: r.logger, Turns: r.turnCounters,
		SnapshotVersion: func(workspace string) uint64 {
			if snapshot := r.ToolSnapshot(workspace); snapshot != nil {
				return snapshot.Version
			}
			return 0
		},
		ApprovalRegister: r.approvalEvents.Register,
		QueueStore: func(key, conversationID string) session.QueueStore {
			return session.QueueStore(newRuntimeQueueStore(r.store, key, conversationID, r.metrics))
		},
		ListQueued: func(ctx context.Context, key string) ([]session.QueuedSubmission, error) {
			queued, err := r.store.ListQueuedSessionMessages(ctx, key, 16)
			if err != nil {
				return nil, err
			}
			restored := make([]session.QueuedSubmission, 0, len(queued))
			for _, message := range queued {
				restored = append(restored, session.QueuedSubmission{
					ID: message.ID, Text: message.Text, Attachments: message.Attachments,
				})
			}
			return restored, nil
		},
		Adopt: func(state *kernel.SessionRuntimeState, id string, rebind bool) {
			r.adoptManagedSession(state, id, rebind)
		},
		NoteCurator: r.noteCuratorActivity,
		Titles:      r.titles,
		EmitTitle: func(state *kernel.SessionRuntimeState, event model.Event) {
			r.emitManagedTitleEvent(state, event)
		},
		ScheduleCompact: func(state *kernel.SessionRuntimeState) {
			r.scheduleBackgroundCompact(state)
		},
	})
}

// currentModel returns the model the session's runner is configured with.
// newManagedSessionRunner builds a replacement runner through the kernel helper.
func (r *Runtime) newManagedSessionRunner(s *runtimeSession, modelSpec string) (*agent.Runner, error) {
	var toolSet *tool.Set
	if stack := s.Stack(); stack != nil {
		toolSet = stack.ToolSet()
	}
	return kernel.BuildSessionRunner(kernel.RunnerBuildSpec{
		ModelSpec: modelSpec, Bus: s.Events(), Workspace: s.Workspace(), ToolSet: toolSet,
		Stamp: r.stampStableEventID, Observe: func(id string) { r.observeManagedSessionEvent(s, id) },
		OnTurn: s.ObserveTurnEvent, TurnStore: r.store, Logger: r.logger, Turns: r.turnCounters,
		Build: r.buildRunner,
	})
}

func (r *Runtime) watchManagedSession(s *runtimeSession) {
	kernel.WatchSession(kernel.WatchSpec{
		Actor: s.Actor(), State: s, ConversationID: s.ConversationID(),
		WatchDone:           s.WatchDoneChan(),
		Adopt:               func(id string, rebind bool) { r.adoptManagedSession(s, id, rebind) },
		NoteCuratorActivity: r.noteCuratorActivity,
		Titles:              r.titles, EmitTitleEvent: func(e model.Event) { r.emitManagedTitleEvent(s, e) },
		ScheduleBackgroundCompact: func() { r.scheduleBackgroundCompact(s) },
		Logger:                    r.logger,
	})
}

func (r *Runtime) emitManagedTitleEvent(s *runtimeSession, event model.Event) {
	kernel.EmitTitleEvent(event, kernel.TitleEventSpec{
		Bus: s.Events(), Stamp: r.stampStableEventID,
		Observe: func(id string) { r.observeManagedSessionEvent(s, id) }, Audit: r.audit,
	})
}

// observeManagedSessionEvent registers a segment id seen in an event.
func (r *Runtime) observeManagedSessionEvent(s *runtimeSession, sessionID string) {
	if sessionID == "" {
		return
	}
	if s.ObserveSessionID(sessionID) {
		r.approvalEvents.Register(sessionID, s.Events())
	}
}

// adoptManagedSession records a completed turn's active segment.
func (r *Runtime) adoptManagedSession(s *runtimeSession, sessionID string, rebind bool) {
	kernel.AdoptSession(context.Background(), kernel.AdoptSpec{
		State: s, Key: s.Key(), ConversationID: s.ConversationID(), SessionID: sessionID,
		Rebind: rebind, Observe: func(id string) { r.observeManagedSessionEvent(s, id) },
		IsCurrent: func() bool { return r.isManagedSessionCurrent(s) },
		BindSession: func(ctx context.Context, key, conversationID, sessionID string) error {
			return r.store.BindSession(ctx, sqlite.Binding{
				SessionKey: key, ConversationID: conversationID, ActiveSessionID: sessionID,
				UpdatedAt: time.Now().UTC(),
			})
		},
		Logger: r.logger,
	})
}

func (r *Runtime) isManagedSessionCurrent(s *runtimeSession) bool {
	if r == nil || r.sessionCache() == nil || r.sessionCache().Closed() {
		return false
	}
	current, ok := r.sessionCache().Get(s.Key())
	return ok && current == s
}

func (r *Runtime) closeManagedSession(ctx context.Context, s *runtimeSession) error {
	stack := s.Stack()
	return kernel.CloseSession(ctx, kernel.CloseSpec{
		State: s, Actor: s.Actor(), Events: s.Events(), WatchDone: s.WatchDoneChan(),
		ApprovalEvents: r.approvalEvents, EventStableIDs: r.core.EventStableIDs(),
		Key: s.Key(), ConversationID: s.ConversationID(),
		CloseProcesses: func(ctx context.Context, ids []string) error {
			if stack != nil {
				return stack.CloseProcesses(ctx, ids)
			}
			return nil
		},
		ReleaseStack: func() {
			if concrete, ok := stack.(*toolruntime.Stack); ok {
				r.releaseWorkspaceStack(concrete)
			}
			s.SetStack(nil)
		},
		Logger: r.logger,
	})
}
