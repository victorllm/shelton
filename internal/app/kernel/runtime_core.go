package kernel

import (
	"log/slog"
	"sync"
	"time"

	"shelton/internal/config"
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
}

// NewRuntime constructs the kernel runtime core from explicit ports.
func NewRuntime(deps RuntimeDeps) *Runtime {
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Runtime{settings: deps.Settings, paths: deps.Paths, logger: logger, store: deps.Store}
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
