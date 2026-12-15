package app

import (
	"time"

	"shelton/internal/config"
)

// RuntimeSettings is an immutable snapshot of configuration and derived hot
// operational values. Readers load one snapshot per operation/turn.
type RuntimeSettings struct {
	Config    *config.Config
	Env       map[string]string
	Revision  uint64
	StartedAt time.Time
	LoadedAt  time.Time
}

func (r *Runtime) settings() *RuntimeSettings {
	if r == nil {
		return nil
	}
	if current := r.settingsPtr.Load(); current != nil {
		return current
	}
	return &RuntimeSettings{Config: r.cfg, Revision: 0, LoadedAt: time.Time{}}
}

func (r *Runtime) publishSettings(settings *RuntimeSettings) {
	if r == nil || settings == nil {
		return
	}
	r.settingsPtr.Store(settings)
}
