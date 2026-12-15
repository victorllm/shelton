package ops

import (
	"time"

	"shelton/internal/config"
	"shelton/internal/gateway"
)

const (
	DefaultBacklogWarn       = 8000
	DefaultOldestPendingWarn = 5 * time.Minute
)

// ControlPlaneLimits is the effective form of gateway.control_plane.limits.
type ControlPlaneLimits struct {
	PrincipalPerMinute int
	ChannelPerMinute   int
	LimiterMaxKeys     int
	InboxCapacity      int
	OutboxCapacity     int
	BacklogWarn        int
	OldestPendingWarn  time.Duration
	Retention          gateway.RetentionPolicy
}

func LimitsFrom(cfg config.ControlPlaneLimits) ControlPlaneLimits {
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
	return ControlPlaneLimits{
		PrincipalPerMinute: valueOrDefault(cfg.PrincipalPerMinute, gateway.InboundPrincipalPerMinuteDefault),
		ChannelPerMinute:   valueOrDefault(cfg.ChannelPerMinute, gateway.InboundChannelPerMinuteDefault),
		LimiterMaxKeys:     valueOrDefault(cfg.LimiterMaxKeys, gateway.InboundLimiterMaxKeysDefault),
		InboxCapacity:      valueOrDefault(cfg.InboxCapacity, gateway.InboxDefaultCapacity),
		OutboxCapacity:     valueOrDefault(cfg.OutboxCapacity, gateway.OutboxDefaultCapacity),
		BacklogWarn:        valueOrDefault(cfg.BacklogWarn, DefaultBacklogWarn),
		OldestPendingWarn:  time.Duration(valueOrDefault(cfg.OldestPendingWarnSeconds, int(DefaultOldestPendingWarn/time.Second))) * time.Second,
		Retention:          retention,
	}
}

func (l ControlPlaneLimits) LimiterOptions() gateway.InboundRateLimiterOptions {
	return gateway.InboundRateLimiterOptions{
		PrincipalPerMinute: l.PrincipalPerMinute,
		ChannelPerMinute:   l.ChannelPerMinute,
		MaxKeys:            l.LimiterMaxKeys,
	}
}

func days(n int) time.Duration { return time.Duration(n) * 24 * time.Hour }
func valueOrDefault(value, fallback int) int {
	if value > 0 {
		return value
	}
	return fallback
}
