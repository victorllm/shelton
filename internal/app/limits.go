package app

import (
	"time"

	"shelton/internal/config"
	"shelton/internal/gateway"
)

// controlPlaneLimits is the effective form of gateway.control_plane.limits.
// Zero values in the configuration keep the v1.2 defaults, so these fields are
// always concrete by the time the runtime uses them.
type controlPlaneLimits struct {
	principalPerMinute int
	channelPerMinute   int
	limiterMaxKeys     int
	inboxCapacity      int
	outboxCapacity     int
	backlogWarn        int
	oldestPendingWarn  time.Duration
	retention          gateway.RetentionPolicy
}

// controlPlaneLimitsFrom resolves the documented defaults. It mirrors
// design.md §28.5: an absent limits block (all zero values) is byte-for-byte
// the v1.2 behavior.
func controlPlaneLimitsFrom(cfg config.ControlPlaneLimits) controlPlaneLimits {
	retention := gateway.DefaultRetentionPolicy()
	if cfg.InboxTerminalRetentionDays > 0 {
		retention.InboxTerminal = days(cfg.InboxTerminalRetentionDays)
	}
	if cfg.InboxUnknownRetentionDays > 0 {
		retention.InboxUnknown = days(cfg.InboxUnknownRetentionDays)
	}
	if cfg.OutboxSentRetentionDays > 0 {
		retention.OutboxSent = days(cfg.OutboxSentRetentionDays)
	}
	if cfg.OutboxTerminalRetentionDays > 0 {
		retention.OutboxTerminal = days(cfg.OutboxTerminalRetentionDays)
	}
	if cfg.EventRetentionDays > 0 {
		retention.EventAge = days(cfg.EventRetentionDays)
	}
	if cfg.EventMaxRows > 0 {
		retention.EventMaxRows = cfg.EventMaxRows
	}
	return controlPlaneLimits{
		principalPerMinute: valueOrDefault(cfg.PrincipalPerMinute, gateway.InboundPrincipalPerMinuteDefault),
		channelPerMinute:   valueOrDefault(cfg.ChannelPerMinute, gateway.InboundChannelPerMinuteDefault),
		limiterMaxKeys:     valueOrDefault(cfg.LimiterMaxKeys, gateway.InboundLimiterMaxKeysDefault),
		inboxCapacity:      valueOrDefault(cfg.InboxCapacity, gateway.InboxDefaultCapacity),
		outboxCapacity:     valueOrDefault(cfg.OutboxCapacity, gateway.OutboxDefaultCapacity),
		backlogWarn:        valueOrDefault(cfg.BacklogWarn, healthQueueWarn),
		oldestPendingWarn:  time.Duration(valueOrDefault(cfg.OldestPendingWarnSeconds, int(healthOldestWarn/time.Second))) * time.Second,
		retention:          retention,
	}
}

// controlPlaneLimits returns the runtime's effective limits. A runtime under
// construction in tests may not have a config yet; that resolves to defaults.
func (r *Runtime) controlPlaneLimits() controlPlaneLimits {
	if r == nil {
		return controlPlaneLimitsFrom(config.ControlPlaneLimits{})
	}
	settings := r.settings()
	if settings == nil || settings.Config == nil {
		return controlPlaneLimitsFrom(config.ControlPlaneLimits{})
	}
	return controlPlaneLimitsFrom(settings.Config.Gateway.ControlPlane.Limits)
}

// limiterOptions returns the gateway limiter options for these limits.
func (l controlPlaneLimits) limiterOptions() gateway.InboundRateLimiterOptions {
	return gateway.InboundRateLimiterOptions{
		PrincipalPerMinute: l.principalPerMinute,
		ChannelPerMinute:   l.channelPerMinute,
		MaxKeys:            l.limiterMaxKeys,
	}
}

func days(n int) time.Duration {
	return time.Duration(n) * 24 * time.Hour
}

func valueOrDefault(value, fallback int) int {
	if value > 0 {
		return value
	}
	return fallback
}
