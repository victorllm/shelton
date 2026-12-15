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
// operational values. Readers load one snapshot per operation/turn.
type Settings struct {
	Config    *config.Config
	Env       map[string]string
	Revision  uint64
	StartedAt time.Time
	LoadedAt  time.Time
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
