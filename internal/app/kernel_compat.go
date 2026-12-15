package app

import (
	"time"

	"shelton/internal/app/kernel"
)

type RuntimeOptions = kernel.Options
type RuntimeSettings = kernel.Settings
type sessionCacheStats = kernel.SessionCacheStats

const (
	defaultSessionCacheSize   = kernel.DefaultSessionCacheSize
	defaultSessionIdleTimeout = kernel.DefaultSessionIdleTimeout
)

func effectiveSessionCacheSize(value int) int { return kernel.EffectiveSessionCacheSize(value) }
func effectiveSessionIdleTimeout(seconds int) time.Duration {
	return kernel.EffectiveSessionIdleTimeout(seconds)
}

type turnCounters = kernel.TurnCounters
type turnStatusCounts = kernel.TurnStatusCounts
