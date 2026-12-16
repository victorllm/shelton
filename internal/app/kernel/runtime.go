package kernel

import (
	"time"

	"shelton/internal/config"
)

const (
	// DefaultSessionCacheSize is the LRU soft cap for resident session actors.
	DefaultSessionCacheSize = 128
	// DefaultSessionIdleTimeout is the default idle eviction age.
	DefaultSessionIdleTimeout = 45 * time.Minute
)

// Options configures the resident runtime. Home, Profile and ConfigFile follow
// config.LoadAndValidate precedence.
type Options struct {
	Home               string
	Profile            string
	ConfigFile         string
	Version            string
	CuratorReviewDelay time.Duration
}

// Settings is an immutable snapshot of configuration and derived hot
// operational values. Config and Env are private and copied on construction
// and read so callers cannot mutate a published snapshot.
type Settings struct {
	cfg       *config.Config
	env       map[string]string
	Revision  uint64
	StartedAt time.Time
	LoadedAt  time.Time
}

// NewSettings deep-copies configuration and environment into an immutable
// snapshot.
func NewSettings(cfg *config.Config, env map[string]string, revision uint64,
	startedAt, loadedAt time.Time,
) *Settings {
	var cloned *config.Config
	if cfg != nil {
		cloned = cfg.Clone()
	}
	return &Settings{
		cfg: cloned, env: cloneStringMap(env), Revision: revision,
		StartedAt: startedAt, LoadedAt: loadedAt,
	}
}

// Config returns an isolated copy of the snapshot configuration.
func (s *Settings) Config() *config.Config {
	if s == nil || s.cfg == nil {
		return nil
	}
	return s.cfg.Clone()
}

// ReadConfig returns the internal read-only configuration snapshot for hot
// internal paths. Callers must never mutate the returned struct; public callers
// use Config(), which returns an isolated copy.
func (s *Settings) ReadConfig() *config.Config {
	if s == nil {
		return nil
	}
	return s.cfg
}

// Env returns an isolated copy of the resolved environment snapshot.
func (s *Settings) Env() map[string]string {
	if s == nil {
		return nil
	}
	return cloneStringMap(s.env)
}

func (s *Settings) clone() *Settings {
	if s == nil {
		return nil
	}
	return NewSettings(s.cfg, s.env, s.Revision, s.StartedAt, s.LoadedAt)
}

func cloneStringMap(source map[string]string) map[string]string {
	if source == nil {
		return nil
	}
	out := make(map[string]string, len(source))
	for key, value := range source {
		out[key] = value
	}
	return out
}

// SessionCacheStats reports resident session cache counters without keys.
type SessionCacheStats struct {
	Active    int
	Limit     int
	Evictions uint64
	OverCap   bool
}

// EffectiveSessionCacheSize applies the default cache size for non-positive input.
func EffectiveSessionCacheSize(value int) int {
	if value <= 0 {
		return DefaultSessionCacheSize
	}
	return value
}

// EffectiveSessionIdleTimeout applies the default idle timeout for non-positive input.
func EffectiveSessionIdleTimeout(seconds int) time.Duration {
	if seconds <= 0 {
		return DefaultSessionIdleTimeout
	}
	return time.Duration(seconds) * time.Second
}
