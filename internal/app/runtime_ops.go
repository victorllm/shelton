package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"shelton/internal/agent"
	"shelton/internal/app/kernel"
	"shelton/internal/app/ops"
	"shelton/internal/attachment"
	"shelton/internal/config"
	"shelton/internal/contract"
	"shelton/internal/cron"
	"shelton/internal/dashboard"
	"shelton/internal/gateway"
	"shelton/internal/localapi"
	memorystore "shelton/internal/memory"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/provider"
	"shelton/internal/session"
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
	} else if h.limiter == nil {
		add("gateway", localapi.HealthDisabled, "no adapters enabled")
	} else {
		add("gateway", localapi.HealthOK, "control plane inbound "+limiterDetail(h.limiter))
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

const metricsCollectTimeout = 5 * time.Second

// metricsStore is the read-only aggregation surface /local/metrics needs.
type metricsStore interface {
	GatewayInboxStats(ctx context.Context) (model.GatewayQueueStats, error)
	GatewayOutboxStats(ctx context.Context) (model.GatewayQueueStats, error)
	ListCronJobs(ctx context.Context) ([]model.CronJob, error)
}

// channelHealthSource exposes enabled channel names and health. The gateway
// control plane implements it; a nil source simply omits channel samples.
type channelHealthSource interface {
	Channels() []string
	ChannelHealth() map[string]gateway.Health
}

// Metrics source labels. They are a fixed enum: no user-controlled value ever
// reaches the source label.
const (
	metricsSourceRuntime  = "runtime"
	metricsSourceInbox    = "inbox"
	metricsSourceOutbox   = "outbox"
	metricsSourceChannels = "channels"
	metricsSourceCron     = "cron"
)

var (
	inboxStatusOrder = []string{
		model.GatewayInboxReceived,
		model.GatewayInboxAdmitted,
		model.GatewayInboxQueued,
		model.GatewayInboxDispatched,
		model.GatewayInboxRunning,
		model.GatewayInboxCompleted,
		model.GatewayInboxRejected,
		model.GatewayInboxExpired,
		model.GatewayInboxFailed,
		model.GatewayInboxCancelled,
		model.GatewayInboxUnknown,
	}
	outboxStatusOrder = []string{
		model.GatewayOutboxPending,
		model.GatewayOutboxSending,
		model.GatewayOutboxRetryWait,
		model.GatewayOutboxSent,
		model.GatewayOutboxFailed,
		model.GatewayOutboxDead,
		model.GatewayOutboxCancelled,
		model.GatewayOutboxUnknown,
	}
)

type metricsOptions struct {
	runtime    *Runtime
	store      metricsStore
	gateway    bool
	channels   channelHealthSource
	limiter    inboundLimiterStats
	cron       bool
	version    string
	commit     string
	histograms *metricsHistograms
	// now and startedAt are injectable for deterministic tests.
	now       func() time.Time
	startedAt time.Time
	timeout   time.Duration
}

// metricsCollector renders the frozen §28.4.2 metric set. It is safe for
// concurrent scrapes: counters are atomic and every scrape renders into its
// own buffer.
type metricsCollector struct {
	runtime    *Runtime
	store      metricsStore
	gateway    bool
	channels   channelHealthSource
	limiter    inboundLimiterStats
	cron       bool
	version    string
	commit     string
	histograms *metricsHistograms
	now        func() time.Time
	started    time.Time
	timeout    time.Duration
	// sources is the fixed ordered label set for collect errors.
	sources []string
	errors  map[string]*atomic.Uint64
}

func newMetricsCollector(options metricsOptions) *metricsCollector {
	collector := &metricsCollector{
		runtime:    options.runtime,
		store:      options.store,
		gateway:    options.gateway,
		channels:   options.channels,
		limiter:    options.limiter,
		cron:       options.cron,
		version:    strings.TrimSpace(options.version),
		commit:     strings.TrimSpace(options.commit),
		histograms: options.histograms,
		now:        options.now,
		started:    options.startedAt,
		timeout:    options.timeout,
		errors:     make(map[string]*atomic.Uint64),
	}
	if collector.now == nil {
		collector.now = time.Now
	}
	if collector.started.IsZero() {
		collector.started = collector.now()
	}
	if collector.timeout <= 0 {
		collector.timeout = metricsCollectTimeout
	}
	if collector.version == "" {
		collector.version = "unknown"
	}
	if collector.commit == "" {
		collector.commit = "none"
	}
	collector.sources = append(collector.sources, metricsSourceRuntime)
	if collector.gateway {
		collector.sources = append(collector.sources,
			metricsSourceInbox, metricsSourceOutbox, metricsSourceChannels)
	}
	if collector.cron {
		collector.sources = append(collector.sources, metricsSourceCron)
	}
	for _, source := range collector.sources {
		collector.errors[source] = &atomic.Uint64{}
	}
	return collector
}

// Metrics implements the local API metrics provider. Source failures are
// recorded and skipped; the scrape itself always succeeds.
func (c *metricsCollector) Metrics(ctx context.Context) string {
	if c == nil {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	var builder strings.Builder
	c.renderBuild(&builder)
	c.renderRuntime(&builder)
	if c.gateway {
		var oldest []oldestPendingSample
		if sample := c.renderInbox(ctx, &builder); sample != nil {
			oldest = append(oldest, *sample)
		}
		if sample := c.renderOutbox(ctx, &builder); sample != nil {
			oldest = append(oldest, *sample)
		}
		c.renderOldestPending(&builder, oldest)
		c.renderChannels(&builder)
		c.renderRateLimited(&builder)
	}
	if c.cron {
		c.renderCron(ctx, &builder)
	}
	if c.histograms != nil {
		c.histograms.Render(&builder)
	}
	c.renderCollectErrors(&builder)
	return builder.String()
}

func (c *metricsCollector) renderBuild(b *strings.Builder) {
	writeHelpType(b, "shelton_build_info", "gauge", "Build and version information; always 1.")
	fmt.Fprintf(b, "shelton_build_info{version=\"%s\",commit=\"%s\"} 1\n",
		escapeLabel(c.version), escapeLabel(c.commit))
	uptime := c.now().Sub(c.started).Seconds()
	if uptime < 0 {
		uptime = 0
	}
	writeHelpType(b, "shelton_uptime_seconds", "gauge", "Process uptime in seconds.")
	fmt.Fprintf(b, "shelton_uptime_seconds %.3f\n", uptime)
}

func (c *metricsCollector) renderRuntime(b *strings.Builder) {
	var stats kernel.SessionCacheStats
	turns := kernel.TurnStatusCounts{}
	budget := agent.BudgetSnapshot{}
	deprecated := map[string]uint64{}
	if c.runtime != nil {
		stats = c.runtime.sessionStats()
		turns = c.runtime.turnCounters.Snapshot()
		budget = c.runtime.budgetCounters.Snapshot()
		deprecated = c.runtime.deprecatedPathSnapshot()
	}
	overCap := 0
	if stats.Active > stats.Limit {
		overCap = stats.Active - stats.Limit
	}

	writeHelpType(b, "shelton_sessions_active", "gauge", "Resident session actors.")
	fmt.Fprintf(b, "shelton_sessions_active %d\n", stats.Active)
	writeHelpType(b, "shelton_sessions_over_cap", "gauge",
		"Session actors above the LRU soft cap.")
	fmt.Fprintf(b, "shelton_sessions_over_cap %d\n", overCap)
	writeHelpType(b, "shelton_sessions_evictions_total", "counter",
		"Session actors evicted by the LRU.")
	fmt.Fprintf(b, "shelton_sessions_evictions_total %d\n", stats.Evictions)

	writeHelpType(b, "shelton_turns_total", "counter", "Terminal turn outcomes.")
	for _, series := range []struct {
		status string
		value  uint64
	}{
		{"completed", turns.Completed},
		{"canceled", turns.Canceled},
		{"budget_exceeded", turns.BudgetExceeded},
		{"failed", turns.Failed},
		{"unknown", turns.Unknown},
	} {
		fmt.Fprintf(b, "shelton_turns_total{status=\"%s\"} %d\n", series.status, series.value)
	}

	writeHelpType(b, "shelton_budget_warnings_total", "counter",
		"80%% budget warnings.")
	fmt.Fprintf(b, "shelton_budget_warnings_total %d\n", budget.Warnings)
	writeHelpType(b, "shelton_budget_exceeded_total", "counter",
		"Budget terminations.")
	fmt.Fprintf(b, "shelton_budget_exceeded_total %d\n", budget.Exceeded)

	if c.runtime != nil {
		revision := uint64(0)
		if settings := c.runtime.settings(); settings != nil {
			revision = settings.Revision
		}
		writeHelpType(b, "shelton_config_revision", "gauge", "Active configuration revision.")
		fmt.Fprintf(b, "shelton_config_revision %d\n", revision)
		version := uint64(0)
		stale := map[string]int{}
		if snapshot := c.runtime.ToolSnapshot(c.runtime.defaultWorkspace); snapshot != nil {
			version = snapshot.Version
			for name, server := range snapshot.MCPServers {
				if server.Status == "stale" || server.Status == "failed" {
					stale[name] = 1
				}
			}
		}
		writeHelpType(b, "shelton_tool_snapshot_version", "gauge", "Current tool snapshot version.")
		fmt.Fprintf(b, "shelton_tool_snapshot_version %d\n", version)
		writeHelpType(b, "shelton_mcp_server_stale", "gauge", "MCP server stale/failed state.")
		for name, value := range stale {
			fmt.Fprintf(b, "shelton_mcp_server_stale{server=\"%s\"} %d\n", escapeLabel(name), value)
		}
	}

	if c.runtime != nil {
		writeHelpType(b, "shelton_config_reload_total", "counter", "Configuration reload outcomes.")
		fmt.Fprintf(b, "shelton_config_reload_total{result=\"ok\"} %d\n", c.runtime.configReloadOK.Load())
		fmt.Fprintf(b, "shelton_config_reload_total{result=\"rejected\"} %d\n", c.runtime.configReloadRejected.Load())
		fmt.Fprintf(b, "shelton_config_reload_total{result=\"error\"} %d\n", c.runtime.configReloadError.Load())
	}
	writeHelpType(b, "shelton_deprecated_path_total", "counter",
		"Uses of deprecated compatibility paths.")
	for _, path := range deprecatedPathOrder {
		fmt.Fprintf(b, "shelton_deprecated_path_total{path=\"%s\"} %d\n", path, deprecated[path])
	}
}

func (c *metricsCollector) renderInbox(ctx context.Context, b *strings.Builder) *oldestPendingSample {
	stats, err := c.gatewayStats(ctx, "inbox")
	if err != nil {
		c.recordError(metricsSourceInbox)
		return nil
	}
	writeHelpType(b, "shelton_gateway_inbox_messages", "gauge",
		"Durable inbox rows by status.")
	for _, status := range inboxStatusOrder {
		fmt.Fprintf(b, "shelton_gateway_inbox_messages{status=\"%s\"} %d\n",
			status, stats.Counts[status])
	}
	return c.oldestPendingSample("inbox", stats.OldestPending)
}

func (c *metricsCollector) renderOutbox(ctx context.Context, b *strings.Builder) *oldestPendingSample {
	stats, err := c.gatewayStats(ctx, "outbox")
	if err != nil {
		c.recordError(metricsSourceOutbox)
		return nil
	}
	writeHelpType(b, "shelton_gateway_outbox_messages", "gauge",
		"Durable outbox rows by status.")
	for _, status := range outboxStatusOrder {
		fmt.Fprintf(b, "shelton_gateway_outbox_messages{status=\"%s\"} %d\n",
			status, stats.Counts[status])
	}
	return c.oldestPendingSample("outbox", stats.OldestPending)
}

func (c *metricsCollector) gatewayStats(ctx context.Context, queue string) (model.GatewayQueueStats, error) {
	if c.store == nil {
		return model.GatewayQueueStats{}, fmt.Errorf("metrics store is nil")
	}
	switch queue {
	case "inbox":
		return c.store.GatewayInboxStats(ctx)
	default:
		return c.store.GatewayOutboxStats(ctx)
	}
}

// oldestPendingSample is one queue's oldest non-terminal row age. Samples are
// collected first so the metric family's HELP/TYPE is emitted exactly once,
// even when both queues have pending rows.
type oldestPendingSample struct {
	queue string
	age   float64
}

func (c *metricsCollector) oldestPendingSample(queue string, oldest *time.Time) *oldestPendingSample {
	if oldest == nil {
		return nil
	}
	age := c.now().Sub(*oldest).Seconds()
	if age < 0 {
		age = 0
	}
	return &oldestPendingSample{queue: queue, age: age}
}

func (c *metricsCollector) renderOldestPending(b *strings.Builder, samples []oldestPendingSample) {
	if len(samples) == 0 {
		return
	}
	writeHelpType(b, "shelton_gateway_oldest_pending_seconds", "gauge",
		"Age of the oldest non-terminal queue row in seconds.")
	for _, sample := range samples {
		fmt.Fprintf(b, "shelton_gateway_oldest_pending_seconds{queue=\"%s\"} %.3f\n",
			sample.queue, sample.age)
	}
}

func (c *metricsCollector) renderChannels(b *strings.Builder) {
	writeHelpType(b, "shelton_gateway_channels", "gauge",
		"Enabled gateway channels with their current health; always 1.")
	if c.channels == nil {
		return
	}
	names := append([]string(nil), c.channels.Channels()...)
	sort.Strings(names)
	health := c.channels.ChannelHealth()
	for _, name := range names {
		healthy := health[name].Healthy()
		fmt.Fprintf(b, "shelton_gateway_channels{channel=\"%s\",healthy=\"%s\"} 1\n",
			escapeLabel(name), strconv.FormatBool(healthy))
	}
}

func (c *metricsCollector) renderRateLimited(b *strings.Builder) {
	var stats gateway.InboundRateLimiterStats
	if c.limiter != nil {
		stats = c.limiter.Stats()
	}
	writeHelpType(b, "shelton_gateway_rate_limited_total", "counter",
		"Inbound messages refused by the rate limiter.")
	fmt.Fprintf(b, "shelton_gateway_rate_limited_total %d\n",
		stats.DeniedPrincipal+stats.DeniedChannel)
}

func (c *metricsCollector) renderCron(ctx context.Context, b *strings.Builder) {
	if c.store == nil {
		c.recordError(metricsSourceCron)
		return
	}
	jobs, err := c.store.ListCronJobs(ctx)
	if err != nil {
		c.recordError(metricsSourceCron)
		return
	}
	var active, paused int64
	for _, job := range jobs {
		if job.Paused {
			paused++
		} else {
			active++
		}
	}
	writeHelpType(b, "shelton_cron_jobs", "gauge", "Cron jobs by state.")
	fmt.Fprintf(b, "shelton_cron_jobs{state=\"active\"} %d\n", active)
	fmt.Fprintf(b, "shelton_cron_jobs{state=\"paused\"} %d\n", paused)
}

func (c *metricsCollector) renderCollectErrors(b *strings.Builder) {
	writeHelpType(b, "shelton_metrics_collect_errors_total", "counter",
		"Failed metric source collections.")
	for _, source := range c.sources {
		counter := c.errors[source]
		var value uint64
		if counter != nil {
			value = counter.Load()
		}
		fmt.Fprintf(b, "shelton_metrics_collect_errors_total{source=\"%s\"} %d\n", source, value)
	}
}

func (c *metricsCollector) recordError(source string) {
	if counter, ok := c.errors[source]; ok {
		counter.Add(1)
	}
}

func writeHelpType(b *strings.Builder, name, kind, help string) {
	fmt.Fprintf(b, "# HELP %s %s\n", name, help)
	fmt.Fprintf(b, "# TYPE %s %s\n", name, kind)
}

// escapeLabel applies the Prometheus text exposition escaping rules for label
// values: backslash, double quote and newline.
func escapeLabel(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `"`, `\"`)
	value = strings.ReplaceAll(value, "\n", `\n`)
	return value
}

const (
	// Default retention windows. A configured value of 0 selects these; only
	// context.artifact_ttl_days treats 0 as "disabled".
	defaultAuditRetentionDays   = 30
	defaultCronRunRetentionDays = 90

	retentionArtifactInterval = 6 * time.Hour
	retentionDailyInterval    = 24 * time.Hour
	retentionPassTimeout      = 2 * time.Minute
	retentionBatchSize        = 1000
)

// retentionJanitor removes expired artifacts, daily audit files and terminal
// cron runs. Every pass is best-effort: failures are logged and audited but
// never block turns or stop the runtime. It never touches messages, usage,
// sessions, memories or gateway queues.
type retentionJanitor struct {
	runtime *Runtime
	store   *sqlite.Store
	audit   *auditSink
	logger  *slog.Logger

	artifactsDir     string
	artifactTTL      time.Duration
	auditFile        string
	auditKeepDays    int
	cronRunKeepDays  int
	now              func() time.Time
	artifactInterval time.Duration
	dailyInterval    time.Duration

	stopCh chan struct{}
	doneCh chan struct{}

	mu      sync.Mutex
	started bool
	stopped bool
}

type retentionJanitorOptions struct {
	Runtime *Runtime
	Store   *sqlite.Store
	Audit   *auditSink
	Logger  *slog.Logger

	ArtifactsDir     string
	ArtifactTTLDays  int
	AuditFile        string
	AuditKeepDays    int
	CronRunKeepDays  int
	Now              func() time.Time
	ArtifactInterval time.Duration
	DailyInterval    time.Duration
}

func newRetentionJanitor(options retentionJanitorOptions) *retentionJanitor {
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	artifactInterval := options.ArtifactInterval
	if artifactInterval <= 0 {
		artifactInterval = retentionArtifactInterval
	}
	dailyInterval := options.DailyInterval
	if dailyInterval <= 0 {
		dailyInterval = retentionDailyInterval
	}
	auditKeepDays := options.AuditKeepDays
	if auditKeepDays <= 0 {
		auditKeepDays = defaultAuditRetentionDays
	}
	cronRunKeepDays := options.CronRunKeepDays
	if cronRunKeepDays <= 0 {
		cronRunKeepDays = defaultCronRunRetentionDays
	}
	var artifactTTL time.Duration
	if options.ArtifactTTLDays > 0 {
		artifactTTL = time.Duration(options.ArtifactTTLDays) * 24 * time.Hour
	}
	return &retentionJanitor{
		runtime:          options.Runtime,
		store:            options.Store,
		audit:            options.Audit,
		logger:           logger,
		artifactsDir:     options.ArtifactsDir,
		artifactTTL:      artifactTTL,
		auditFile:        options.AuditFile,
		auditKeepDays:    auditKeepDays,
		cronRunKeepDays:  cronRunKeepDays,
		now:              now,
		artifactInterval: artifactInterval,
		dailyInterval:    dailyInterval,
		stopCh:           make(chan struct{}),
		doneCh:           make(chan struct{}),
	}
}

// newRuntimeRetentionJanitor builds a janitor from the resident Runtime.
func newRuntimeRetentionJanitor(runtime *Runtime) *retentionJanitor {
	if runtime == nil {
		return nil
	}
	return newRetentionJanitor(retentionJanitorOptions{
		Runtime:         runtime,
		Store:           runtime.store,
		Audit:           runtime.audit,
		Logger:          runtime.logger,
		ArtifactsDir:    runtime.paths.ArtifactsDir(),
		ArtifactTTLDays: runtime.config().Context.ArtifactTTLDays,
		AuditFile:       runtime.config().Logging.AuditFile,
		AuditKeepDays:   runtime.config().Logging.AuditRetentionDays,
		CronRunKeepDays: runtime.config().Cron.RunRetentionDays,
	})
}

// start runs the initial cleanup asynchronously, then repeats artifact
// cleanup every 6 hours and audit/cron cleanup daily.
func (j *retentionJanitor) start() {
	if j == nil {
		return
	}
	j.mu.Lock()
	if j.started || j.stopped {
		j.mu.Unlock()
		return
	}
	j.started = true
	j.mu.Unlock()
	go j.loop()
}

// stop is idempotent and waits for an in-flight pass to finish.
func (j *retentionJanitor) stop() {
	if j == nil {
		return
	}
	j.mu.Lock()
	if j.stopped {
		j.mu.Unlock()
		return
	}
	j.stopped = true
	started := j.started
	j.mu.Unlock()
	close(j.stopCh)
	if started {
		<-j.doneCh
	}
}

func (j *retentionJanitor) loop() {
	defer close(j.doneCh)
	artifactTicker := time.NewTicker(j.artifactInterval)
	defer artifactTicker.Stop()
	dailyTicker := time.NewTicker(j.dailyInterval)
	defer dailyTicker.Stop()

	j.runPasses(context.Background())
	for {
		select {
		case <-j.stopCh:
			return
		case <-artifactTicker.C:
			j.runTimed(j.runArtifacts)
		case <-dailyTicker.C:
			j.runTimed(j.runDaily)
		}
	}
}

func (j *retentionJanitor) runTimed(pass func(context.Context, time.Time)) {
	ctx, cancel := context.WithTimeout(context.Background(), retentionPassTimeout)
	defer cancel()
	pass(ctx, j.now())
}

func (j *retentionJanitor) runPasses(ctx context.Context) {
	if j == nil {
		return
	}
	artifactCtx, cancel := context.WithTimeout(ctx, retentionPassTimeout)
	j.runArtifacts(artifactCtx, j.now())
	cancel()
	dailyCtx, cancel := context.WithTimeout(ctx, retentionPassTimeout)
	j.runDaily(dailyCtx, j.now())
	cancel()
}

// runOnce executes both passes synchronously. Tests call it directly; the
// loop calls the same passes on its timers.
func (j *retentionJanitor) runOnce(ctx context.Context) {
	j.runPasses(ctx)
}

func (j *retentionJanitor) liveArtifactTTL() time.Duration {
	ttl := j.artifactTTL
	if j.runtime != nil {
		if settings := j.runtime.settings(); settings != nil && settings.Config != nil {
			ttl = time.Duration(settings.Config.Context.ArtifactTTLDays) * 24 * time.Hour
		}
	}
	return ttl
}

func (j *retentionJanitor) liveKeepDays() (int, int) {
	auditDays, cronDays := j.auditKeepDays, j.cronRunKeepDays
	if j.runtime != nil {
		if settings := j.runtime.settings(); settings != nil && settings.Config != nil {
			auditDays = settings.Config.Logging.AuditRetentionDays
			cronDays = settings.Config.Cron.RunRetentionDays
			if auditDays <= 0 {
				auditDays = defaultAuditRetentionDays
			}
			if cronDays <= 0 {
				cronDays = defaultCronRunRetentionDays
			}
		}
	}
	return auditDays, cronDays
}

func (j *retentionJanitor) runArtifacts(ctx context.Context, now time.Time) {
	ttl := j.liveArtifactTTL()
	if j == nil || ttl <= 0 || j.artifactsDir == "" {
		return
	}
	deleted, failed, err := pruneArtifacts(ctx, j.artifactsDir, now.Add(-ttl))
	if deleted == 0 && failed == 0 && err == nil {
		return
	}
	status := "ok"
	if failed > 0 || err != nil {
		status = "failed"
		j.logger.Warn("artifact retention cleanup incomplete",
			observability.Component("app.Retention"),
			slog.Int("deleted", deleted),
			slog.Int("failed", failed),
			observability.Err(err))
	} else {
		j.logger.Info("artifact retention cleanup",
			observability.Component("app.Retention"),
			slog.Int("deleted", deleted))
	}
	j.audit.RetentionEvent(status, fmt.Sprintf("artifacts deleted=%d failed=%d", deleted, failed))
}

func (j *retentionJanitor) runDaily(ctx context.Context, now time.Time) {
	if j == nil {
		return
	}
	auditDays, cronDays := j.liveKeepDays()
	auditDeleted, auditErr := observability.PruneAuditLogs(j.auditFile, auditDays, now)
	cronDeleted, cronErr := j.pruneCronRunsWithDays(ctx, now, cronDays)
	failed := auditErr != nil || cronErr != nil
	if auditDeleted == 0 && cronDeleted == 0 && !failed {
		return
	}
	status := "ok"
	if failed {
		status = "failed"
		j.logger.Warn("retention cleanup failed",
			observability.Component("app.Retention"),
			slog.Int("audit_files", auditDeleted),
			slog.Int("cron_runs", cronDeleted),
			observability.Err(auditErr),
			slog.Any("cron_error", cronErr))
	} else {
		j.logger.Info("retention cleanup",
			observability.Component("app.Retention"),
			slog.Int("audit_files", auditDeleted),
			slog.Int("cron_runs", cronDeleted))
	}
	j.audit.RetentionEvent(status, fmt.Sprintf(
		"audit_files deleted=%d cron_runs deleted=%d", auditDeleted, cronDeleted))
}

// pruneCronRuns deletes terminal runs in bounded batches, keeping each job's
// newest run. The loop stops at the first error so the next daily pass can
// retry from a consistent state.
func (j *retentionJanitor) pruneCronRuns(ctx context.Context, now time.Time) (int, error) {
	_, cronDays := j.liveKeepDays()
	return j.pruneCronRunsWithDays(ctx, now, cronDays)
}

func (j *retentionJanitor) pruneCronRunsWithDays(ctx context.Context, now time.Time, keepDays int) (int, error) {
	if j.store == nil || keepDays <= 0 {
		return 0, nil
	}
	cutoff := now.UTC().AddDate(0, 0, -keepDays)
	total := 0
	for {
		deleted, err := j.store.PruneCronRuns(ctx, cutoff, retentionBatchSize)
		total += deleted
		if err != nil {
			return total, err
		}
		if deleted < retentionBatchSize {
			return total, nil
		}
		if err := ctx.Err(); err != nil {
			return total, err
		}
	}
}

// pruneArtifacts removes regular files under root whose mtime is older than
// cutoff. Directories and symbolic links are left untouched; an unreadable
// entry counts as a failure but does not stop the walk.
func pruneArtifacts(ctx context.Context, root string, cutoff time.Time) (deleted, failed int, err error) {
	info, statErr := os.Lstat(root)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return 0, 0, nil
		}
		return 0, 0, statErr
	}
	if !info.IsDir() {
		return 0, 0, fmt.Errorf("artifacts path is not a directory")
	}
	var firstErr error
	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			failed++
			if firstErr == nil {
				firstErr = walkErr
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		entryInfo, err := entry.Info()
		if err != nil {
			failed++
			if firstErr == nil {
				firstErr = err
			}
			return nil
		}
		if !entryInfo.Mode().IsRegular() {
			return nil
		}
		if !entryInfo.ModTime().Before(cutoff) {
			return nil
		}
		if err := os.Remove(path); err != nil {
			failed++
			if firstErr == nil {
				firstErr = err
			}
			return nil
		}
		deleted++
		return nil
	})
	if walkErr != nil {
		return deleted, failed, walkErr
	}
	if firstErr != nil {
		return deleted, failed, firstErr
	}
	return deleted, failed, nil
}

// BudgetStatus is the read-only view behind /budget. It contains counters and
// fixed labels only, never prompt or message text.
type BudgetStatus struct {
	Key string `json:"key"`
	// SessionID is the stable public session id.
	SessionID         string                    `json:"session_id"`
	LastTurnStatus    string                    `json:"last_turn_status,omitempty"`
	LastTurnAt        time.Time                 `json:"last_turn_at,omitempty"`
	LastTurnUsage     model.Usage               `json:"last_turn_usage"`
	ConversationUsage model.Usage               `json:"conversation_usage"`
	MaxTokensPerTurn  int                       `json:"max_tokens_per_turn"`
	MaxCostPerSession float64                   `json:"max_cost_per_session_usd"`
	TokensDisabled    bool                      `json:"tokens_disabled"`
	CostDisabled      bool                      `json:"cost_disabled"`
	Context           *model.SessionContextInfo `json:"context,omitempty"`
}

// BudgetStatus returns the current session's budget and context view.
func (r *Runtime) BudgetStatus(ctx context.Context, key string) (BudgetStatus, error) {
	managed, err := r.session(ctx, key)
	if err != nil {
		return BudgetStatus{}, err
	}
	status := BudgetStatus{Key: managed.key}
	conversationID := managed.conversationID
	activeSessionID := ""
	managed.mu.Lock()
	activeSessionID = managed.current
	status.LastTurnStatus = managed.lastTurnStatus
	status.LastTurnAt = managed.lastTurnAt
	status.LastTurnUsage = managed.lastTurnUsage
	managed.mu.Unlock()
	if activeSessionID == "" {
		activeSessionID = managed.actor.SessionID()
	}
	status.SessionID, err = r.store.StableSessionID(ctx, conversationID)
	if err != nil {
		return BudgetStatus{}, err
	}
	status.ConversationUsage, err = r.store.ConversationUsage(ctx, conversationID)
	if err != nil {
		return BudgetStatus{}, err
	}
	if r.config() != nil {
		status.MaxTokensPerTurn = r.config().Agent.MaxTokensPerTurn
		status.MaxCostPerSession = r.config().Agent.MaxCostPerSessionUSD
	}
	status.TokensDisabled = status.MaxTokensPerTurn == 0
	status.CostDisabled = status.MaxCostPerSession == 0
	if detail, showErr := r.store.ShowSession(ctx, activeSessionID); showErr == nil {
		if fillErr := fillSessionContext(ctx, r.store, &detail); fillErr == nil {
			status.Context = detail.Context
		}
	}
	return status, nil
}

// Deprecated path labels are a fixed enum so metrics never gain user-controlled
// high-cardinality labels.
const (
	DeprecatedLegacyGatewayRouter = "legacy_gateway_router"
	DeprecatedAttachFallback      = "attach_legacy_fallback"
	DeprecatedChatLegacyHandler   = "chat_legacy_handler"
	DeprecatedACPAdapter          = "acp_legacy_adapter"
)

var deprecatedPathOrder = []string{
	DeprecatedLegacyGatewayRouter,
	DeprecatedAttachFallback,
	DeprecatedChatLegacyHandler,
	DeprecatedACPAdapter,
}

var deprecatedPathSet = map[string]bool{
	DeprecatedLegacyGatewayRouter: true,
	DeprecatedAttachFallback:      true,
	DeprecatedChatLegacyHandler:   true,
	DeprecatedACPAdapter:          true,
}

// RecordDeprecatedPath increments one deprecated-path counter. Unknown labels
// are ignored to keep the metric set fixed.
func (r *Runtime) RecordDeprecatedPath(path string) {
	if r == nil || !deprecatedPathSet[path] {
		return
	}
	r.deprecatedMu.Lock()
	if r.deprecatedPaths == nil {
		r.deprecatedPaths = make(map[string]uint64)
	}
	r.deprecatedPaths[path]++
	r.deprecatedMu.Unlock()
}

func (r *Runtime) deprecatedPathSnapshot() map[string]uint64 {
	out := make(map[string]uint64, len(deprecatedPathOrder))
	if r == nil {
		return out
	}
	r.deprecatedMu.Lock()
	defer r.deprecatedMu.Unlock()
	for _, path := range deprecatedPathOrder {
		out[path] = r.deprecatedPaths[path]
	}
	return out
}

type controlPlaneLimits = ops.ControlPlaneLimits

func controlPlaneLimitsFrom(cfg config.ControlPlaneLimits) controlPlaneLimits {
	return ops.LimitsFrom(cfg)
}

func (r *Runtime) controlPlaneLimits() controlPlaneLimits {
	if r == nil {
		return ops.LimitsFrom(config.ControlPlaneLimits{})
	}
	settings := r.settings()
	if settings == nil || settings.Config == nil {
		return ops.LimitsFrom(config.ControlPlaneLimits{})
	}
	return ops.LimitsFrom(settings.Config.Gateway.ControlPlane.Limits)
}

// AuditCLI queries redacted tool/approval records over a read-only store.
func AuditCLI(ctx context.Context, options SessionCLIOptions, query model.AuditQuery) (model.AuditResult, error) {
	var result model.AuditResult
	err := WithReadOnlySessionStore(ctx, options, func(ctx context.Context, store *sqlite.Store) error {
		queried, err := store.QueryAudit(ctx, query)
		if err != nil {
			return err
		}
		result = queried
		return nil
	})
	return result, err
}

// AuditQuery exposes the read-only redacted audit view to the local API.
func (r *Runtime) AuditQuery(ctx context.Context, query model.AuditQuery) (model.AuditResult, error) {
	return r.store.QueryAudit(ctx, query)
}

const defaultAttachmentMaxPerMessage = 4

func newAttachmentStore(cfg *config.Config, paths config.Paths) (*attachment.Store, error) {
	limits := attachment.Limits{}
	if cfg != nil {
		limits = attachment.Limits{
			MaxImageBytes:      cfg.Attachments.MaxImageBytes,
			MaxFileBytes:       cfg.Attachments.MaxFileBytes,
			MaxTotalBytes:      cfg.Attachments.MaxTotalBytes,
			AllowedImageTypes:  append([]string(nil), cfg.Attachments.AllowedImageTypes...),
			StripImageMetadata: cfg.Attachments.StripImageMetadata,
		}
	}
	return attachment.NewStore(paths.AttachmentsDir(), limits)
}

func effectiveAttachmentMaxPerMessage(cfg *config.Config) int {
	if cfg != nil && cfg.Attachments.MaxPerMessage > 0 {
		return cfg.Attachments.MaxPerMessage
	}
	return defaultAttachmentMaxPerMessage
}

type gatewayAttachmentImporter struct {
	runtime *Runtime
}

func (i gatewayAttachmentImporter) ImportAttachment(ctx context.Context, data []byte, name, mimeType, source string) (model.ContentPart, error) {
	if i.runtime == nil || i.runtime.attachments == nil {
		return model.ContentPart{}, model.NewError(model.CodeUnavailable, "app.attachment", "attachments are not available")
	}
	if i.runtime.config() != nil && !i.runtime.config().Attachments.Enabled {
		return model.ContentPart{}, model.NewError(model.CodeInvalidInput, "app.attachment", "attachments are disabled")
	}
	part, err := i.runtime.attachments.ImportBytes(ctx, data, name, mimeType, source)
	if i.runtime.audit != nil {
		if err != nil {
			i.runtime.audit.RecordAttachment(ctx, "attachment.rejected", "", mimeType, source, int64(len(data)), string(model.CodeOf(err)), nil)
		} else {
			findings, _ := i.runtime.attachments.Findings(ctx, part.Ref)
			i.runtime.audit.RecordAttachment(ctx, "attachment.imported", part.Ref, part.MIMEType, source, int64(len(data)), "", findings)
		}
	}
	return part, err
}

type attachmentResolver struct {
	store *attachment.Store
}

func (r attachmentResolver) ResolveAttachment(ctx context.Context, ref string) (agent.ResolvedAttachment, error) {
	resolved, err := r.store.Resolve(ctx, ref)
	if err != nil {
		return agent.ResolvedAttachment{}, err
	}
	return agent.ResolvedAttachment{
		Ref: resolved.Ref, Name: resolved.Name, MIMEType: resolved.MIMEType,
		Type: resolved.Kind, Data: resolved.Data,
	}, nil
}

func attachmentRefs(parts []model.ContentPart) []string {
	refs := make([]string, 0, len(parts))
	for _, part := range parts {
		if strings.TrimSpace(part.Ref) != "" {
			refs = append(refs, part.Ref)
		}
	}
	return refs
}

// ImportAttachment validates one uploaded attachment and stores it in the
// profile attachment library. The session key only scopes authorization; the
// upload does not create an actor or turn.
func (r *Runtime) ImportAttachment(ctx context.Context, key, name, mimeType string, data []byte,
	source string,
) (model.ContentPart, error) {
	if r.attachments == nil {
		return model.ContentPart{}, model.NewError(model.CodeUnavailable, "app.attachment", "attachments are not available")
	}
	if r.config() != nil && !r.config().Attachments.Enabled {
		return model.ContentPart{}, model.NewError(model.CodeInvalidInput, "app.attachment", "attachments are disabled")
	}
	if err := session.ValidateKey(key); err != nil {
		return model.ContentPart{}, model.WrapError(model.CodeInvalidInput, "app.attachment", err)
	}
	part, err := r.attachments.ImportBytes(ctx, data, name, mimeType, source)
	if err != nil {
		if r.audit != nil {
			r.audit.RecordAttachment(ctx, "attachment.rejected", "", mimeType, source, int64(len(data)), string(model.CodeOf(err)), nil)
		}
		return model.ContentPart{}, err
	}
	if r.audit != nil {
		findings, _ := r.attachments.Findings(ctx, part.Ref)
		r.audit.RecordAttachment(ctx, "attachment.imported", part.Ref, part.MIMEType, source, int64(len(data)), "", findings)
	}
	return part, nil
}

func pruneAttachmentRetention(ctx context.Context, cfg *config.Config, db *sqlite.Store,
	store *attachment.Store,
) (attachment.PruneResult, error) {
	if cfg == nil || cfg.Attachments.RetentionDays <= 0 || db == nil || store == nil {
		return attachment.PruneResult{}, nil
	}
	refs, err := db.AttachmentRefs(ctx)
	if err != nil {
		return attachment.PruneResult{}, err
	}
	before := time.Now().UTC().AddDate(0, 0, -cfg.Attachments.RetentionDays)
	return store.PruneOlderThan(ctx, refs, before)
}

const (
	// dashboardMessageRunes bounds one transcript entry shown in the browser.
	dashboardMessageRunes = 4000
	// dashboardTextRunes bounds free-form dashboard labels such as titles.
	dashboardTextRunes = 500
	// dashboardAuditReadBytes bounds how much of the newest audit file is read.
	dashboardAuditReadBytes = 1 << 20
)

var _ dashboard.Data = (*Runtime)(nil)

// DashboardSessions implements dashboard.Data.
func (r *Runtime) DashboardSessions(ctx context.Context, limit int) ([]dashboard.SessionInfo, error) {
	return r.dashboardSessions(ctx, limit, false)
}

// DashboardSessionsWithArchived is the archived-list extension.
func (r *Runtime) DashboardSessionsWithArchived(ctx context.Context, limit int, includeArchived bool) ([]dashboard.SessionInfo, error) {
	return r.dashboardSessions(ctx, limit, includeArchived)
}

func (r *Runtime) dashboardSessions(ctx context.Context, limit int, includeArchived bool) ([]dashboard.SessionInfo, error) {
	items, err := r.store.ListSessions(ctx, limit)
	if includeArchived {
		items, err = r.store.ListSessionsIncludingArchived(ctx, limit)
	}
	if err != nil {
		return nil, err
	}
	out := make([]dashboard.SessionInfo, 0, len(items))
	for _, item := range items {
		out = append(out, dashboard.SessionInfo{
			ID:                item.Session.ID,
			Archived:          item.Archived,
			ConversationID:    item.Session.ConversationID,
			ConversationKind:  string(item.ConversationKind),
			ConversationTitle: dashboardText(item.ConversationTitle, dashboardTextRunes),
			SessionKey:        item.SessionKey,
			Live:              item.SessionKey != "",
			Source:            string(item.Session.Source),
			Model:             item.Session.Model,
			Status:            string(item.Session.Status),
			StartedAt:         item.Session.StartedAt,
			EndedAt:           item.Session.EndedAt,
			EndReason:         item.Session.EndReason,
			MessageCount:      item.Session.MessageCount,
			ToolCallCount:     item.Session.ToolCallCount,
			Usage:             item.Session.Usage,
			Queue:             r.dashboardQueue(ctx, item.SessionKey),
		})
	}
	return out, nil
}

func (r *Runtime) dashboardQueue(ctx context.Context, key string) dashboard.QueueInfo {
	if r.store == nil || key == "" {
		return dashboard.QueueInfo{}
	}
	stats, err := r.store.SessionQueueKeyStats(ctx, key)
	if err != nil {
		return dashboard.QueueInfo{}
	}
	return dashboard.QueueInfo{
		Queued: stats.Queued, Dispatched: stats.Dispatched, Interrupted: stats.Interrupted,
		Terminal: stats.Terminal, OldestQueuedAt: stats.OldestQueuedAt,
	}
}

// DashboardSession implements dashboard.Data.
func (r *Runtime) DashboardSession(ctx context.Context, sessionID string, limit int) (dashboard.SessionDetail, error) {
	shown, err := r.store.ShowSession(ctx, sessionID)
	if err != nil {
		return dashboard.SessionDetail{}, err
	}
	activeID := shown.ActiveSessionID
	if activeID == "" {
		activeID = shown.Session.ID
	}
	stored, err := r.store.GetSession(ctx, activeID)
	if err != nil {
		return dashboard.SessionDetail{}, err
	}
	if limit <= 0 {
		limit = 200
	}
	if limit > 500 {
		limit = 500
	}
	title := ""
	kind := ""
	archived := false
	if conversation, err := r.store.GetConversation(ctx, stored.ConversationID); err == nil {
		title = conversation.Title
		kind = string(conversation.Kind)
		archived = conversation.ArchivedAt != nil
	} else if !model.IsCode(err, model.CodeNotFound) {
		return dashboard.SessionDetail{}, err
	}
	key, err := r.store.ActiveSessionKey(ctx, stored.ID)
	if err != nil {
		return dashboard.SessionDetail{}, err
	}
	history, err := r.store.RecentMessages(ctx, stored.ID, limit)
	if err != nil {
		return dashboard.SessionDetail{}, err
	}
	truncated := stored.MessageCount > len(history)
	messages := make([]dashboard.MessageInfo, 0, len(history))
	for _, message := range history {
		text := dashboardText(message.Text(), dashboardMessageRunes)
		if text == "" && message.HasToolCalls() {
			names := make([]string, 0, len(message.ToolCalls))
			for _, call := range message.ToolCalls {
				names = append(names, call.Name)
			}
			text = "[requested tools: " + strings.Join(names, ", ") + "]"
		}
		messages = append(messages, dashboard.MessageInfo{
			ID:           message.ID,
			Role:         string(message.Role),
			ToolName:     message.ToolName,
			Text:         text,
			HasToolCalls: message.HasToolCalls(),
			CreatedAt:    message.CreatedAt,
		})
	}
	return dashboard.SessionDetail{
		SessionInfo: dashboard.SessionInfo{
			ID:                shown.Session.ID,
			Archived:          archived,
			ConversationID:    stored.ConversationID,
			ConversationKind:  kind,
			ConversationTitle: dashboardText(title, dashboardTextRunes),
			SessionKey:        key,
			Live:              key != "",
			Source:            string(stored.Source),
			Model:             stored.Model,
			Status:            string(stored.Status),
			StartedAt:         stored.StartedAt,
			EndedAt:           stored.EndedAt,
			EndReason:         stored.EndReason,
			MessageCount:      stored.MessageCount,
			ToolCallCount:     stored.ToolCallCount,
			Usage:             stored.Usage,
			Queue:             r.dashboardQueue(ctx, key),
		},
		Messages:  messages,
		Truncated: truncated,
	}, nil
}

// DashboardMemory implements dashboard.Data.
func (r *Runtime) DashboardMemory(ctx context.Context) ([]dashboard.MemorySection, error) {
	if r.memories == nil {
		return nil, model.NewError(model.CodeUnavailable, "app.dashboard.memory", "memory manager is unavailable")
	}
	sections := make([]dashboard.MemorySection, 0, 2)
	for _, target := range []memorystore.Target{memorystore.TargetMemory, memorystore.TargetUser} {
		state, err := r.memories.State(target)
		if err != nil {
			return nil, err
		}
		entries := make([]string, 0, len(state.Entries))
		for _, entry := range state.Entries {
			entries = append(entries, dashboardText(entry, dashboardMessageRunes))
		}
		sections = append(sections, dashboard.MemorySection{
			Target:    string(state.Target),
			Entries:   entries,
			Chars:     state.Usage.Chars,
			Limit:     state.Usage.Limit,
			Remaining: state.Usage.Remaining,
			Percent:   state.Usage.Percent,
		})
	}
	return sections, nil
}

// DashboardSkills implements dashboard.Data.
func (r *Runtime) DashboardSkills(ctx context.Context) ([]dashboard.SkillInfo, error) {
	if r.skills == nil {
		return nil, model.NewError(model.CodeUnavailable, "app.dashboard.skills", "skill manager is unavailable")
	}
	entries, err := r.skills.List()
	if err != nil {
		return nil, err
	}
	out := make([]dashboard.SkillInfo, 0, len(entries))
	for _, entry := range entries {
		out = append(out, dashboard.SkillInfo{
			Name:        entry.Name,
			Description: dashboardText(entry.Description, dashboardTextRunes),
			Category:    entry.Category,
			Version:     entry.Version,
			Platforms:   append([]string(nil), entry.Platforms...),
			Tags:        append([]string(nil), entry.Tags...),
			Source:      string(entry.Source),
			ReadOnly:    entry.ReadOnly,
		})
	}
	return out, nil
}

// DashboardCron implements dashboard.Data.
func (r *Runtime) DashboardCron(ctx context.Context) ([]dashboard.CronJobInfo, error) {
	if r.cronService == nil {
		return nil, model.NewError(model.CodeUnavailable, "app.dashboard.cron", "cron service is unavailable")
	}
	jobs, err := r.cronService.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]dashboard.CronJobInfo, 0, len(jobs))
	for _, job := range jobs {
		out = append(out, dashboardCronJob(job))
	}
	return out, nil
}

// DashboardCronRuns implements dashboard.Data.
func (r *Runtime) DashboardCronRuns(ctx context.Context, ref string, limit int) ([]dashboard.CronRunInfo, error) {
	if r.cronService == nil {
		return nil, model.NewError(model.CodeUnavailable, "app.dashboard.cron", "cron service is unavailable")
	}
	runs, err := r.cronService.Runs(ctx, ref, limit)
	if err != nil {
		return nil, err
	}
	out := make([]dashboard.CronRunInfo, 0, len(runs))
	for _, run := range runs {
		out = append(out, dashboard.CronRunInfo{
			ID:        run.ID,
			JobID:     run.JobID,
			SessionID: run.SessionID,
			StartedAt: run.StartedAt,
			EndedAt:   run.EndedAt,
			Status:    string(run.Status),
			Output:    dashboardText(run.Output, dashboardMessageRunes),
			Error:     dashboardText(run.Error, dashboardMessageRunes),
		})
	}
	return out, nil
}

// DashboardCronAction implements dashboard.Data. The action is confirmed by
// the HTTP layer and recorded in the audit trail here.
func (r *Runtime) DashboardCronAction(ctx context.Context, action, ref string) (dashboard.CronJobInfo, error) {
	if r.cronService == nil {
		return dashboard.CronJobInfo{}, model.NewError(model.CodeUnavailable, "app.dashboard.cron", "cron service is unavailable")
	}
	var (
		job model.CronJob
		err error
	)
	switch action {
	case "pause":
		job, err = r.cronService.Pause(ctx, ref)
	case "resume":
		job, err = r.cronService.Resume(ctx, ref)
	case "run":
		job, err = r.cronService.RunNow(ctx, ref)
	default:
		return dashboard.CronJobInfo{}, model.NewError(model.CodeInvalidInput, "app.dashboard.cron",
			"unsupported cron action "+action)
	}
	if err != nil {
		detail := "failed: " + dashboardText(err.Error(), 240)
		r.audit.DashboardAction("cron."+action, ref, detail)
		return dashboard.CronJobInfo{}, err
	}
	r.audit.DashboardAction("cron."+action, job.ID, "job="+dashboardText(job.Name, 120))
	return dashboardCronJob(job), nil
}

func dashboardCronJob(job model.CronJob) dashboard.CronJobInfo {
	info := dashboard.CronJobInfo{
		ID:           job.ID,
		Name:         dashboardText(job.Name, dashboardTextRunes),
		ScheduleKind: string(job.ScheduleKind),
		ScheduleExpr: dashboardText(job.ScheduleExpr, dashboardTextRunes),
		Timezone:     job.Timezone,
		Prompt:       dashboardText(job.Prompt, dashboardMessageRunes),
		Skills:       append([]string(nil), job.Skills...),
		Workdir:      job.Workdir,
		Script:       strings.TrimSpace(job.Script) != "",
		Paused:       job.Paused,
		NextRunAt:    job.NextRunAt,
		LastRunAt:    job.LastRunAt,
		LastStatus:   job.LastStatus,
		LastError:    dashboardText(job.LastError, dashboardTextRunes),
		CreatedAt:    job.CreatedAt,
		UpdatedAt:    job.UpdatedAt,
	}
	if job.Delivery != nil {
		info.Delivery = &dashboard.DeliveryInfo{Platform: job.Delivery.Platform}
	}
	return info
}

// DashboardConfig implements dashboard.Data. Only non-secret fields are
// copied; literal API keys and provider key environment values never leave
// the config package.
func (r *Runtime) DashboardConfig(ctx context.Context) (dashboard.ConfigInfo, error) {
	cfg := r.config()
	if cfg == nil {
		return dashboard.ConfigInfo{}, model.NewError(model.CodeUnavailable, "app.dashboard.config",
			"configuration is unavailable")
	}
	info := dashboard.ConfigInfo{
		Profile: cfg.Profile,
		Model: dashboard.ModelInfo{
			Default:         cfg.Model.Default,
			Fallbacks:       append([]string(nil), cfg.Model.Fallbacks...),
			MaxOutputTokens: cfg.Model.MaxOutputTokens,
			Temperature:     cfg.Model.Temperature,
		},
		Agent: dashboard.AgentInfo{
			Workspace:            cfg.Agent.Workspace,
			MaxIterations:        cfg.Agent.MaxIterations,
			MaxTokensPerTurn:     cfg.Agent.MaxTokensPerTurn,
			MaxCostPerSessionUSD: cfg.Agent.MaxCostPerSessionUSD,
			InterruptBehavior:    cfg.Agent.InterruptBehavior,
		},
		Terminal: dashboard.TerminalInfo{
			Backend:        cfg.Terminal.Backend,
			TimeoutSeconds: cfg.Terminal.TimeoutSeconds,
			MaxOutputChars: cfg.Terminal.MaxOutputChars,
			DockerImage:    cfg.Terminal.Docker.Image,
			DockerNetwork:  cfg.Terminal.Docker.Network,
			SSHHost:        cfg.Terminal.SSH.Host,
			SSHUser:        cfg.Terminal.SSH.User,
			SSHWorkspace:   cfg.Terminal.SSH.Workspace,
		},
		Approvals: dashboard.ApprovalsInfo{
			Mode:             cfg.Approvals.Mode,
			TimeoutSeconds:   cfg.Approvals.TimeoutSeconds,
			CronMode:         cfg.Approvals.CronMode,
			AllowlistEntries: len(cfg.Approvals.CommandAllowlist),
		},
		Gateway: dashboard.GatewayInfo{
			Enabled:         cfg.Gateway.Enabled,
			DefaultDeny:     cfg.Gateway.DefaultDeny,
			Pairing:         cfg.Gateway.Pairing.Enabled,
			TelegramEnabled: cfg.Gateway.Telegram.Enabled,
			WebhookEnabled:  cfg.Gateway.Webhook.Enabled,
			WebhookRoutes:   len(cfg.Gateway.Webhook.Routes),
		},
		Cron: dashboard.CronInfo{
			Enabled:               cfg.Cron.Enabled,
			MaxParallelJobs:       cfg.Cron.MaxParallelJobs,
			DefaultTimeoutSeconds: cfg.Cron.DefaultTimeoutSeconds,
			CatchUpGraceSeconds:   cfg.Cron.CatchUpGraceSeconds,
		},
		Delegation: dashboard.DelegationInfo{
			Enabled:               cfg.Delegation.Enabled,
			MaxConcurrentChildren: cfg.Delegation.MaxConcurrentChildren,
			MaxIterations:         cfg.Delegation.MaxIterations,
			MaxSpawnDepth:         cfg.Delegation.MaxSpawnDepth,
			Model:                 cfg.Delegation.Model,
		},
		Memory: dashboard.MemoryInfo{
			MemoryLimitChars: cfg.Memory.MemoryLimitChars,
			UserLimitChars:   cfg.Memory.UserLimitChars,
			AutoCurate:       cfg.Memory.AutoCurate,
		},
		Skills: dashboard.SkillsInfo{
			ExternalDirs:     len(cfg.Skills.ExternalDirs),
			IndexTokenBudget: cfg.Skills.IndexTokenBudget,
			AllowAgentCreate: cfg.Skills.AllowAgentCreate,
		},
		Logging: dashboard.LoggingInfo{
			Level:     cfg.Logging.Level,
			Format:    cfg.Logging.Format,
			File:      cfg.Logging.File,
			AuditFile: cfg.Logging.AuditFile,
		},
	}
	names := make([]string, 0, len(cfg.Providers))
	for name := range cfg.Providers {
		names = append(names, name)
	}
	sort.Strings(names)
	info.Providers = make([]dashboard.ProviderInfo, 0, len(names))
	for _, name := range names {
		provider := cfg.Providers[name]
		keyCount := len(provider.APIKeys)
		if strings.TrimSpace(provider.APIKey) != "" {
			keyCount++
		}
		info.Providers = append(info.Providers, dashboard.ProviderInfo{
			Name:     name,
			Type:     provider.Type,
			BaseURL:  provider.BaseURL,
			KeyEnv:   append([]string(nil), provider.APIKeyEnv...),
			KeyCount: keyCount,
			HasKey:   keyCount > 0 || len(provider.APIKeyEnv) > 0,
		})
	}
	tasks := make([]string, 0, len(cfg.Auxiliary))
	for task := range cfg.Auxiliary {
		tasks = append(tasks, task)
	}
	sort.Strings(tasks)
	info.Auxiliary = make([]dashboard.AuxInfo, 0, len(tasks))
	for _, task := range tasks {
		aux := cfg.Auxiliary[task]
		info.Auxiliary = append(info.Auxiliary, dashboard.AuxInfo{
			Task:      task,
			Provider:  aux.Provider,
			Model:     aux.Model,
			Fallbacks: append([]string(nil), aux.Fallbacks...),
		})
	}
	return info, nil
}

// DashboardAudit implements dashboard.Data. It reads the newest daily audit
// file backwards and returns at most limit parsed events.
func (r *Runtime) DashboardAudit(ctx context.Context, limit int) ([]observability.AuditEvent, error) {
	if limit <= 0 {
		limit = 200
	}
	if limit > 500 {
		limit = 500
	}
	if err := ctx.Err(); err != nil {
		return nil, model.WrapError(model.CodeCanceled, "app.dashboard.audit", err)
	}
	path := r.dashboardAuditPath()
	if path == "" {
		return []observability.AuditEvent{}, nil
	}
	events, err := readAuditTail(path, limit)
	if err != nil {
		return nil, err
	}
	return events, nil
}

// dashboardAuditPath picks the newest daily audit file, falling back to the
// configured base path for custom non-daily writers.
func (r *Runtime) dashboardAuditPath() string {
	base := ""
	if r.config() != nil {
		base = strings.TrimSpace(r.config().Logging.AuditFile)
	}
	if base == "" {
		base = filepath.Join(r.paths.LogsDir(), "audit.jsonl")
	}
	ext := filepath.Ext(base)
	prefix := strings.TrimSuffix(filepath.Base(base), ext)
	pattern := filepath.Join(filepath.Dir(base), prefix+"-*"+ext)
	matches, _ := filepath.Glob(pattern)
	if len(matches) > 0 {
		sort.Strings(matches)
		return matches[len(matches)-1]
	}
	if _, err := os.Stat(base); err == nil {
		return base
	}
	return ""
}

func readAuditTail(path string, limit int) ([]observability.AuditEvent, error) {
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []observability.AuditEvent{}, nil
		}
		return nil, model.WrapError(model.CodeInternal, "app.dashboard.audit", err)
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.dashboard.audit", err)
	}
	size := info.Size()
	start := int64(0)
	if size > dashboardAuditReadBytes {
		start = size - dashboardAuditReadBytes
	}
	buffer := make([]byte, size-start)
	if len(buffer) > 0 {
		if _, err := file.ReadAt(buffer, start); err != nil && !errors.Is(err, io.EOF) {
			return nil, model.WrapError(model.CodeInternal, "app.dashboard.audit", err)
		}
	}
	if start > 0 {
		// Drop the partial first line.
		if index := bytes.IndexByte(buffer, '\n'); index >= 0 {
			buffer = buffer[index+1:]
		} else {
			buffer = nil
		}
	}
	lines := bytes.Split(buffer, []byte{'\n'})
	events := make([]observability.AuditEvent, 0, limit)
	for _, line := range lines {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var event observability.AuditEvent
		if err := json.Unmarshal(line, &event); err != nil {
			continue
		}
		events = append(events, event)
	}
	if len(events) > limit {
		events = events[len(events)-limit:]
	}
	return events, nil
}

// DashboardUsage implements dashboard.Data.
func (r *Runtime) DashboardUsage(ctx context.Context, query dashboard.UsageQuery) (model.UsageSummary, error) {
	return r.store.QueryUsage(ctx, model.UsageFilter{
		Since:     query.Since,
		Until:     query.Until,
		SessionID: query.SessionID,
		Model:     query.Model,
	})
}

// dashboardText redacts common credential patterns, then bounds the value.
func dashboardText(value string, limit int) string {
	value = observability.RedactString(value)
	if limit <= 0 {
		return value
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return strings.TrimSpace(string(runes[:limit])) + "…(truncated)"
}

// ModelCatalog implements localapi.ModelCatalogRuntime.
func (r *Runtime) ModelCatalog(ctx context.Context) (localapi.ModelCatalogResponse, error) {
	if err := ctx.Err(); err != nil {
		return localapi.ModelCatalogResponse{}, model.WrapError(model.CodeCanceled, "app.model_catalog", err)
	}
	if r == nil || r.config() == nil || r.router == nil {
		return localapi.ModelCatalogResponse{}, model.NewError(model.CodeInternal, "app.model_catalog", "runtime is not configured")
	}
	specs := make(map[string]bool)
	add := func(spec string) {
		if spec = strings.TrimSpace(spec); spec != "" {
			specs[spec] = true
		}
	}
	defaultSpec := strings.TrimSpace(r.config().Model.Default)
	add(defaultSpec)
	for _, spec := range r.config().Model.Fallbacks {
		add(spec)
	}
	for spec := range r.config().Model.Metadata {
		add(spec)
	}
	for spec := range r.config().Model.Pricing {
		add(spec)
	}
	for _, aux := range r.config().Auxiliary {
		add(aux.Model)
		for _, spec := range aux.Fallbacks {
			add(spec)
		}
	}
	items := make([]localapi.ModelInfo, 0, len(specs))
	for spec := range specs {
		items = append(items, r.modelInfoForSpec(spec))
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].ID == defaultSpec {
			return true
		}
		if items[j].ID == defaultSpec {
			return false
		}
		if items[i].Provider != items[j].Provider {
			return items[i].Provider < items[j].Provider
		}
		return items[i].ID < items[j].ID
	})
	return localapi.ModelCatalogResponse{Default: defaultSpec, Models: items}, nil
}

func (r *Runtime) modelInfoForSpec(spec string) localapi.ModelInfo {
	info := localapi.ModelInfo{ID: spec, Model: spec}
	target, err := r.router.Resolve(spec)
	if err != nil {
		if providerName, modelName, ok := strings.Cut(spec, "/"); ok {
			info.Provider, info.Model = providerName, modelName
		}
		return info
	}
	info.Provider = target.ProviderName
	info.Model = target.Model
	info.Available = true
	info.ContextWindow = target.Info.ContextWindow
	info.MaxOutputTokens = target.Info.MaxOutputTokens
	info.SupportsTools = target.Info.SupportsTools
	info.SupportsVision = target.Info.SupportsVision
	info.SupportsReasoning = target.Info.SupportsReasoning
	info.SupportsStreaming = target.Info.SupportsStreaming
	info.Priced = target.Info.Pricing != nil
	info.DisplayName = target.Info.ID
	if info.DisplayName == "" {
		info.DisplayName = spec
	}
	return info
}

// SessionModelState implements localapi.SessionModelStateRuntime.
func (r *Runtime) SessionModelState(ctx context.Context, key string) (localapi.SessionModelResponse, error) {
	if r == nil || r.store == nil {
		return localapi.SessionModelResponse{}, model.NewError(model.CodeInternal, "app.model_state", "runtime is not configured")
	}
	status, statusErr := r.SessionStatus(ctx, key)
	response := localapi.SessionModelResponse{Source: "session"}
	activeSessionID := ""
	if statusErr == nil {
		response.SessionID = status.SessionID
		activeSessionID = status.SessionID
		if segment, segErr := r.store.ActiveSegment(ctx, key); segErr == nil {
			activeSessionID = segment.ID
		}
		response.Model = status.Model
		response.Busy = status.State != "idle" || status.Queued > 0
	} else {
		binding, bindErr := r.store.Binding(ctx, key)
		if bindErr != nil {
			return localapi.SessionModelResponse{}, statusErr
		}
		session, sessionErr := r.store.GetSession(ctx, binding.ActiveSessionID)
		if sessionErr != nil {
			return localapi.SessionModelResponse{}, statusErr
		}
		publicID, stableErr := r.store.StableSessionID(ctx, binding.ConversationID)
		if stableErr != nil {
			return localapi.SessionModelResponse{}, statusErr
		}
		response.SessionID = publicID
		activeSessionID = session.ID
		response.Model = session.Model
		if conversation, convErr := r.store.GetConversation(ctx, binding.ConversationID); convErr == nil {
			response.Archived = conversation.ArchivedAt != nil
		}
	}
	if strings.TrimSpace(response.Model) == "" && r.config() != nil {
		response.Model = strings.TrimSpace(r.config().Model.Default)
		response.Source = "default"
	}
	info := r.modelInfoForSpec(response.Model)
	response.Provider = info.Provider
	response.ModelInfo = &info
	if activeSessionID == "" {
		activeSessionID = response.SessionID
	}
	if record, err := r.store.LatestUsage(ctx, activeSessionID); err == nil {
		actual := strings.TrimSpace(record.Model)
		if record.Provider != "" && actual != "" {
			actual = record.Provider + "/" + actual
		}
		response.LastTurn = &localapi.SessionModelLastTurn{
			RequestedModel: response.Model,
			ActualProvider: record.Provider,
			ActualModel:    actual,
			FallbackUsed:   actual != "" && !sameModelSpec(info, record.Provider, record.Model),
			CompletedAt:    record.CreatedAt.UTC().Format(time.RFC3339),
		}
	}
	return response, nil
}

func sameModelSpec(info localapi.ModelInfo, providerName, modelName string) bool {
	actual := strings.TrimSpace(modelName)
	if strings.TrimSpace(providerName) != "" && actual != "" {
		actual = providerName + "/" + actual
	}
	if actual == "" {
		return true
	}
	if info.Provider != "" && info.Model != "" {
		return actual == info.Provider+"/"+info.Model || actual == info.Model
	}
	return actual == info.ID
}

var _ = provider.Target{}

func (r *Runtime) contractModelState(ctx context.Context, key string) (contract.ModelState, error) {
	state, err := r.SessionModelState(ctx, key)
	if err != nil {
		return contract.ModelState{}, err
	}
	return convertModelState(state), nil
}

func convertModelState(state localapi.SessionModelResponse) contract.ModelState {
	out := contract.ModelState{Model: state.Model, SessionID: state.SessionID,
		Provider: state.Provider, Source: state.Source, Busy: state.Busy, Archived: state.Archived}
	if state.ModelInfo != nil {
		out.Info = &contract.ModelInfo{ID: state.ModelInfo.ID, Provider: state.ModelInfo.Provider,
			Model: state.ModelInfo.Model, DisplayName: state.ModelInfo.DisplayName,
			ContextWindow: state.ModelInfo.ContextWindow, MaxOutputTokens: state.ModelInfo.MaxOutputTokens,
			SupportsTools: state.ModelInfo.SupportsTools, SupportsVision: state.ModelInfo.SupportsVision,
			SupportsReasoning: state.ModelInfo.SupportsReasoning, Priced: state.ModelInfo.Priced,
			Available: state.ModelInfo.Available}
	}
	if state.LastTurn != nil {
		out.LastTurn = &contract.LastTurn{RequestedModel: state.LastTurn.RequestedModel,
			ActualProvider: state.LastTurn.ActualProvider, ActualModel: state.LastTurn.ActualModel,
			FallbackUsed: state.LastTurn.FallbackUsed, CompletedAt: state.LastTurn.CompletedAt}
	}
	return out
}
