package app

import (
	"context"
	"fmt"
	"shelton/internal/app/kernel"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"shelton/internal/agent"
	"shelton/internal/gateway"
	"shelton/internal/model"
)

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
