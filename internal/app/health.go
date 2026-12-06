package app

import (
	"context"
	"fmt"
	"runtime"
	"sort"
	"strings"
	"time"

	"shelton/internal/cron"
	"shelton/internal/gateway"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

// healthTimeout bounds /healthz work so a stalled database cannot hang a
// supervisor probe.
const healthTimeout = 3 * time.Second

// Queue backlog thresholds mirror design.md §26.18.4's capacity of 10,000.
// A backlog alone never makes health fail: restarting the process neither
// drains the queue nor resolves ambiguous rows.
const (
	healthQueueCapacity = 10_000
	healthQueueWarn     = 8_000
	healthOldestWarn    = 5 * time.Minute
)

// inboundLimiterStats is the read-only surface the limiter exposes to health.
type inboundLimiterStats interface {
	Stats() gateway.InboundRateLimiterStats
}

// healthReporter composes the resident runtime, messaging adapters and cron
// scheduler into the unauthenticated /healthz response. It deliberately does
// not expose profile paths or credentials.
type healthReporter struct {
	runtime   *Runtime
	gateway   *gatewayRunner
	scheduler *cron.Engine

	// controlPlane enables the durable queue checks. It is false while the v1.1
	// gateway flag is off, so the legacy /healthz response is unchanged.
	controlPlane bool
	// controlPlaneLive reports the external channels owned by the durable
	// control plane. It is nil when the flag is off or no adapter is enabled.
	controlPlaneLive *gatewayControlPlane
	outbox           *outboxRuntime
	recovery         *gatewayRecoveryRuntime
	limiter          inboundLimiterStats
	// Queue thresholds come from gateway.control_plane.limits. Zero values
	// keep the v1.2 defaults, so a reporter built by tests is unchanged.
	inboxQueue  queueThresholds
	outboxQueue queueThresholds
}

// queueThresholds are the capacity and backlog thresholds evaluated by
// /healthz for one durable queue.
type queueThresholds struct {
	Capacity   int
	Warn       int
	OldestWarn time.Duration
}

func (t queueThresholds) normalize() queueThresholds {
	if t.Capacity <= 0 {
		t.Capacity = healthQueueCapacity
	}
	if t.Warn <= 0 {
		t.Warn = healthQueueWarn
	}
	if t.OldestWarn <= 0 {
		t.OldestWarn = healthOldestWarn
	}
	return t
}

// Health implements localapi.HealthReporter.
func (h healthReporter) Health(ctx context.Context) localapi.HealthReport {
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()

	report := localapi.HealthReport{Checks: make([]localapi.HealthCheck, 0, 8)}
	add := func(name, status, detail string) {
		report.Checks = append(report.Checks, localapi.HealthCheck{Name: name, Status: status, Detail: detail})
	}

	if h.runtime != nil && h.runtime.store != nil {
		if err := h.runtime.store.Ping(ctx); err != nil {
			add("database", localapi.HealthError, "ping failed")
		} else if version, err := h.runtime.store.SchemaVersion(ctx); err != nil {
			add("database", localapi.HealthError, "schema version unreadable")
		} else if latest, err := sqlite.LatestSchemaVersion(); err != nil {
			add("database", localapi.HealthError, "embedded schema version unreadable")
		} else if version != latest {
			add("database", localapi.HealthDegraded,
				fmt.Sprintf("schema version %d, expected %d", version, latest))
		} else {
			add("database", localapi.HealthOK, fmt.Sprintf("schema version %d", version))
		}
	} else {
		add("database", localapi.HealthError, "runtime unavailable")
	}

	if h.runtime != nil && h.runtime.lock != nil {
		add("profile_lock", localapi.HealthOK, "held")
	} else {
		add("profile_lock", localapi.HealthError, "not held")
	}

	if h.controlPlaneLive != nil && len(h.controlPlaneLive.Channels()) > 0 {
		names := h.controlPlaneLive.Channels()
		sort.Strings(names)
		health := h.controlPlaneLive.ChannelHealth()
		status := localapi.HealthOK
		states := make([]string, 0, len(names))
		for _, name := range names {
			snapshot := health[name]
			states = append(states, name+"="+string(snapshot.Status))
			switch snapshot.Status {
			case gateway.HealthUnavailable:
				status = localapi.HealthError
			case gateway.HealthHealthy:
			default:
				if status == localapi.HealthOK {
					status = localapi.HealthDegraded
				}
			}
		}
		detail := fmt.Sprintf("%d channel(s): %s", len(names), strings.Join(states, ","))
		if h.limiter != nil {
			detail += "; inbound " + limiterDetail(h.limiter)
		}
		add("gateway", status, detail)
	} else if h.gateway == nil {
		if h.limiter == nil {
			add("gateway", localapi.HealthDisabled, "no adapters enabled")
		} else {
			// A local-only control plane has no adapters but still admits
			// inbound commands; expose its limiter counters without inventing
			// a running adapter.
			add("gateway", localapi.HealthOK, "control plane inbound "+limiterDetail(h.limiter))
		}
	} else {
		detail := fmt.Sprintf("%d adapter(s) running", len(h.gateway.deliveries))
		if names := h.gateway.channelNames(); len(names) > 0 {
			detail += ": " + strings.Join(names, ",")
		}
		if h.limiter != nil {
			detail += "; inbound " + limiterDetail(h.limiter)
		}
		add("gateway", localapi.HealthOK, detail)
	}

	h.addInboxCheck(ctx, add)
	h.addOutboxCheck(ctx, add)

	if h.scheduler == nil {
		add("cron", localapi.HealthDisabled, "scheduler disabled")
	} else {
		add("cron", localapi.HealthOK, "scheduler running")
	}

	// The goroutine count is a cheap leak signal for long-running deployments
	// and is what the M2 soak samples; it carries no user data. Session cache
	// counters are counts only and never include session keys.
	detail := fmt.Sprintf("goroutines %d", runtime.NumGoroutine())
	if h.runtime != nil {
		stats := h.runtime.sessionStats()
		detail += fmt.Sprintf("; sessions %d/%d; evictions %d; over_cap=%t",
			stats.Active, stats.Limit, stats.Evictions, stats.OverCap)
	}
	add("runtime", localapi.HealthOK, detail)

	report.Status = overallHealth(report.Checks)
	return report
}

func (h healthReporter) addInboxCheck(ctx context.Context,
	add func(name, status, detail string),
) {
	if !h.controlPlane {
		add("gateway_inbox", localapi.HealthDisabled, "control plane disabled")
		return
	}
	if h.runtime == nil || h.runtime.store == nil {
		add("gateway_inbox", localapi.HealthError, "runtime unavailable")
		return
	}
	stats, err := h.runtime.store.GatewayInboxStats(ctx)
	if err != nil {
		add("gateway_inbox", localapi.HealthError, "queue stats unavailable")
		return
	}
	status, notes := queueHealth(stats, time.Now().UTC(), false, h.inboxQueue)
	if h.recovery == nil || h.recovery.stopped() {
		status = localapi.HealthError
		notes = append(notes, "reaper=stopped")
	} else {
		notes = append(notes, "reaper=running")
	}
	add("gateway_inbox", status, strings.Join(notes, " "))
}

func (h healthReporter) addOutboxCheck(ctx context.Context,
	add func(name, status, detail string),
) {
	if !h.controlPlane {
		add("gateway_outbox", localapi.HealthDisabled, "control plane disabled")
		return
	}
	if h.runtime == nil || h.runtime.store == nil {
		add("gateway_outbox", localapi.HealthError, "runtime unavailable")
		return
	}
	stats, err := h.runtime.store.GatewayOutboxStats(ctx)
	if err != nil {
		add("gateway_outbox", localapi.HealthError, "queue stats unavailable")
		return
	}
	status, notes := queueHealth(stats, time.Now().UTC(), true, h.outboxQueue)
	if h.outbox == nil || h.outbox.stopped() {
		status = localapi.HealthError
		notes = append(notes, "worker=stopped")
	} else {
		notes = append(notes, "worker=running")
	}
	add("gateway_outbox", status, strings.Join(notes, " "))
}

// queueHealth evaluates one queue snapshot. Details contain counts and ages
// only; no principal, session or message content is exposed.
func queueHealth(stats model.GatewayQueueStats, now time.Time, includeDelivery bool,
	thresholds queueThresholds,
) (string, []string) {
	thresholds = thresholds.normalize()
	status := localapi.HealthOK
	notes := []string{fmt.Sprintf("depth=%d/%d", stats.Depth, thresholds.Capacity)}
	if stats.Depth >= int64(thresholds.Warn) {
		status = localapi.HealthDegraded
	}
	if stats.OldestPending != nil {
		age := now.Sub(*stats.OldestPending)
		if age < 0 {
			age = 0
		}
		notes = append(notes, "oldest="+age.Truncate(time.Second).String())
		if age >= thresholds.OldestWarn {
			status = localapi.HealthDegraded
		}
	} else {
		notes = append(notes, "oldest=none")
	}
	unknown := stats.Counts[model.GatewayInboxUnknown]
	if includeDelivery {
		unknown = stats.Counts[model.GatewayOutboxUnknown]
		dead := stats.Counts[model.GatewayOutboxDead]
		notes = append(notes, fmt.Sprintf("retry=%d unknown=%d dead=%d",
			stats.Counts[model.GatewayOutboxRetryWait], unknown, dead))
		if dead > 0 {
			status = localapi.HealthDegraded
		}
	} else {
		notes = append(notes, fmt.Sprintf("unknown=%d", unknown))
	}
	if unknown > 0 {
		status = localapi.HealthDegraded
	}
	return status, notes
}

// overallHealth derives the report status from its checks. Disabled
// subsystems do not affect readiness.
func overallHealth(checks []localapi.HealthCheck) string {
	status := localapi.HealthOK
	for _, check := range checks {
		switch check.Status {
		case localapi.HealthError:
			return localapi.HealthError
		case localapi.HealthDegraded:
			status = localapi.HealthDegraded
		}
	}
	return status
}

func limiterDetail(limiter inboundLimiterStats) string {
	stats := limiter.Stats()
	return fmt.Sprintf("allowed=%d denied_principal=%d denied_channel=%d",
		stats.Allowed, stats.DeniedPrincipal, stats.DeniedChannel)
}

// channelNames returns the enabled delivery channels for health details. Names
// are platform identifiers, never tokens or chat ids.
func (g *gatewayRunner) channelNames() []string {
	if g == nil {
		return nil
	}
	names := make([]string, 0, len(g.deliveries))
	for platform := range g.deliveries {
		names = append(names, string(platform))
	}
	sort.Strings(names)
	return names
}

func (o *outboxRuntime) stopped() bool {
	if o == nil || o.done == nil {
		return true
	}
	select {
	case <-o.done:
		return true
	default:
		return false
	}
}

func (r *gatewayRecoveryRuntime) stopped() bool {
	if r == nil || r.done == nil {
		return true
	}
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

var _ localapi.HealthReporter = healthReporter{}
