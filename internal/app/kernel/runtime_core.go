package kernel

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"shelton/internal/config"
	"shelton/internal/model"
)

// Runtime is the kernel-owned resident runtime core skeleton. Session actor,
// submit and lifecycle ownership are migrated here by the following tasks.
type Runtime struct {
	settings *SettingsStore
	paths    config.Paths
	logger   *slog.Logger
	store    RuntimeStore

	sessionsMu        sync.Mutex
	sessions          *SessionCache[*SessionRuntimeState]
	sessionSupervisor *SessionCacheSupervisor[*SessionRuntimeState]
	sessionCreateMu   sync.Mutex
	eventStableIDs    *BoundedIDCache
}

// NewRuntime constructs the kernel runtime core from explicit ports.
func NewRuntime(deps RuntimeDeps) *Runtime {
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Runtime{settings: deps.Settings, paths: deps.Paths, logger: logger, store: deps.Store, eventStableIDs: NewBoundedIDCache(4096)}
}

func (r *Runtime) Settings() *Settings {
	if r == nil || r.settings == nil {
		return nil
	}
	return r.settings.Current()
}

func (r *Runtime) Config() *config.Config {
	if r == nil || r.settings == nil {
		return nil
	}
	settings := r.settings.Current()
	if settings == nil {
		return nil
	}
	return settings.Config()
}

func (r *Runtime) PublishSettings(settings *Settings) {
	if r == nil || r.settings == nil {
		return
	}
	r.settings.Publish(settings)
}

func (r *Runtime) Paths() config.Paths {
	if r == nil {
		return config.Paths{}
	}
	return r.paths
}

func (r *Runtime) Logger() *slog.Logger {
	if r == nil {
		return slog.Default()
	}
	return r.logger
}

// SessionDeleteCloseTimeout bounds actor teardown while a delete holds the
// session lifecycle write lock.
const SessionDeleteCloseTimeout = 30 * time.Second

// SessionReapInterval is how often the idle session cache reaper scans.
const SessionReapInterval = time.Minute

// InitSessionCache creates the kernel-owned resident session cache.
func (r *Runtime) InitSessionCache(limit int, idleTimeout time.Duration) {
	if r == nil {
		return
	}
	r.sessionsMu.Lock()
	defer r.sessionsMu.Unlock()
	r.sessions = NewSessionCache[*SessionRuntimeState](limit, idleTimeout)
	r.sessionSupervisor = NewSessionCacheSupervisor(r.sessions)
}

// SetSessionCache installs an explicit cache (used by tests/composition).
func (r *Runtime) SetSessionCache(cache *SessionCache[*SessionRuntimeState]) {
	if r == nil {
		return
	}
	r.sessionsMu.Lock()
	defer r.sessionsMu.Unlock()
	r.sessions = cache
	r.sessionSupervisor = NewSessionCacheSupervisor(cache)
}

func (r *Runtime) SessionCache() *SessionCache[*SessionRuntimeState] {
	if r == nil {
		return nil
	}
	r.sessionsMu.Lock()
	defer r.sessionsMu.Unlock()
	return r.sessions
}

func (r *Runtime) SessionSupervisor() *SessionCacheSupervisor[*SessionRuntimeState] {
	if r == nil {
		return nil
	}
	r.sessionsMu.Lock()
	defer r.sessionsMu.Unlock()
	if r.sessions != nil && r.sessionSupervisor == nil {
		r.sessionSupervisor = NewSessionCacheSupervisor(r.sessions)
	}
	return r.sessionSupervisor
}

// LookupSession returns an already-resident session without creating it and
// refreshes its LRU position.
func (r *Runtime) LookupSession(key string) *SessionRuntimeState {
	if r == nil {
		return nil
	}
	cache := r.SessionCache()
	if cache == nil {
		return nil
	}
	managed, _ := cache.GetTouch(key)
	return managed
}

// ResolveOrCreateSession returns a resident session or creates one through the
// supplied callback while holding the kernel session create lock.
func (r *Runtime) ResolveOrCreateSession(ctx context.Context, key string,
	create func(ctx context.Context, key string) (*SessionRuntimeState, error),
) (*SessionRuntimeState, error) {
	if r == nil {
		return nil, model.NewError(model.CodeInternal, "kernel.session", "runtime is nil")
	}
	cache := r.SessionCache()
	if cache == nil || cache.Closed() {
		return nil, model.NewError(model.CodeConflict, "app.runtime.session", "runtime is shutting down")
	}
	if cache.IsDeleting(key) {
		return nil, SessionDeletingError()
	}
	if managed, ok := cache.GetTouch(key); ok {
		return managed, nil
	}
	r.sessionCreateMu.Lock()
	defer r.sessionCreateMu.Unlock()
	if cache.Closed() {
		return nil, model.NewError(model.CodeConflict, "app.runtime.session", "runtime is shutting down")
	}
	if cache.IsDeleting(key) {
		return nil, SessionDeletingError()
	}
	if managed, ok := cache.GetTouch(key); ok {
		return managed, nil
	}
	if create == nil {
		return nil, model.NewError(model.CodeInternal, "kernel.session", "create callback is nil")
	}
	managed, err := create(ctx, key)
	if err != nil {
		return nil, err
	}
	cache.Put(key, managed)
	return managed, nil
}

func (r *Runtime) EventStableIDs() *BoundedIDCache {
	if r == nil {
		return nil
	}
	return r.eventStableIDs
}

// StampStableEventID resolves and memoizes the stable session identity for an
// internal event before it is published.
func (r *Runtime) StampStableEventID(event *model.Event,
	resolve func(ctx context.Context, sessionID, conversationID string) (string, error),
) {
	if r == nil || event == nil || (event.SessionID == "" && event.ConversationID == "") || event.StableSessionID != "" {
		return
	}
	key := event.SessionID + "\x00" + event.ConversationID
	if value, ok := r.eventStableIDs.Get(key); ok {
		event.StableSessionID = value
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	id, err := resolve(ctx, event.SessionID, event.ConversationID)
	if err != nil || id == "" {
		return
	}
	r.eventStableIDs.Set(key, id)
	event.StableSessionID = id
}
