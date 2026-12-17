package app

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/gateway"
	"shelton/internal/model"
)

type metricsFakeChannels struct {
	names  []string
	health map[string]gateway.Health
}

func (f metricsFakeChannels) Channels() []string { return f.names }

func (f metricsFakeChannels) ChannelHealth() map[string]gateway.Health { return f.health }

type metricsFakeLimiter struct {
	stats gateway.InboundRateLimiterStats
}

func (f metricsFakeLimiter) Stats() gateway.InboundRateLimiterStats { return f.stats }

type metricsFakeStore struct {
	inboxErr  error
	outboxErr error
	cronErr   error
	jobs      []model.CronJob
}

func (f metricsFakeStore) GatewayInboxStats(context.Context) (model.GatewayQueueStats, error) {
	return model.GatewayQueueStats{}, f.inboxErr
}

func (f metricsFakeStore) GatewayOutboxStats(context.Context) (model.GatewayQueueStats, error) {
	return model.GatewayQueueStats{}, f.outboxErr
}

func (f metricsFakeStore) ListCronJobs(context.Context) ([]model.CronJob, error) {
	return f.jobs, f.cronErr
}

func requireMetricLine(t *testing.T, text, line string) {
	t.Helper()
	for _, candidate := range strings.Split(text, "\n") {
		if candidate == line {
			return
		}
	}
	t.Fatalf("missing metric line %q in:\n%s", line, text)
}

func requireNoMetric(t *testing.T, text, name string) {
	t.Helper()
	if strings.Contains(text, name) {
		t.Fatalf("metric %q unexpectedly present in:\n%s", name, text)
	}
}

func metricsTestInbox(fill string, received time.Time, key string) model.GatewayInbox {
	return model.GatewayInbox{
		ID:             appTestGatewayID("gwi_", fill),
		EventID:        appTestGatewayID("gwe_", fill),
		IdempotencyKey: key,
		Direction:      model.GatewayDirectionInbound,
		Kind:           model.GatewayKindMessage,
		Channel:        "telegram",
		PrincipalID:    appTestGatewayID("gwp_", "a"),
		BindingID:      appTestGatewayID("gwb_", "a"),
		SessionKey:     "gw:telegram:private:100",
		Envelope:       []byte(`{"ok":true}`),
		Status:         model.GatewayInboxReceived,
		Priority:       50,
		MaxAttempts:    8,
		ReceivedAt:     received,
		UpdatedAt:      received,
	}
}

func metricsTestOutbox(created time.Time) model.GatewayOutbox {
	return model.GatewayOutbox{
		ID:             appTestGatewayID("gwo_", "a"),
		IdempotencyKey: "metrics-outbox-1",
		EventID:        appTestGatewayID("gwe_", "a"),
		Channel:        "telegram",
		PeerID:         "100",
		BindingID:      appTestGatewayID("gwb_", "a"),
		SessionKey:     "gw:telegram:private:100",
		Payload:        []byte(`{"ok":true}`),
		Status:         model.GatewayOutboxPending,
		Priority:       50,
		MaxAttempts:    8,
		CreatedAt:      created,
		UpdatedAt:      created,
	}
}

func metricsTestCronJob(id string, paused bool) model.CronJob {
	return model.CronJob{
		ID:           id,
		Name:         "metrics " + id,
		ScheduleKind: model.CronScheduleEvery,
		ScheduleExpr: "every 1h",
		Prompt:       "summarize",
		Paused:       paused,
		CreatedAt:    time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		UpdatedAt:    time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		NextRunAt:    time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC),
	}
}

func TestMetricsCollectorRendersFrozenSet(t *testing.T) {
	home := t.TempDir()
	writeChatConfig(t, home, "http://127.0.0.1:1")
	runtime := openTestRuntime(t, home)
	ctx := context.Background()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	if _, _, err := runtime.store.CreateGatewayInbox(ctx,
		metricsTestInbox("a", now.Add(-2*time.Minute), "metrics-inbox-1"), 100); err != nil {
		t.Fatalf("CreateGatewayInbox() error = %v", err)
	}
	if _, _, err := runtime.store.CreateGatewayInbox(ctx,
		metricsTestInbox("b", now.Add(-time.Minute), "metrics-inbox-2"), 100); err != nil {
		t.Fatalf("CreateGatewayInbox() error = %v", err)
	}
	if _, _, err := runtime.store.CreateGatewayOutbox(ctx,
		metricsTestOutbox(now.Add(-90*time.Second)), 100); err != nil {
		t.Fatalf("CreateGatewayOutbox() error = %v", err)
	}
	if err := runtime.store.CreateCronJob(ctx, metricsTestCronJob("metrics-active", false)); err != nil {
		t.Fatalf("CreateCronJob(active) error = %v", err)
	}
	if err := runtime.store.CreateCronJob(ctx, metricsTestCronJob("metrics-paused", true)); err != nil {
		t.Fatalf("CreateCronJob(paused) error = %v", err)
	}

	runtime.turnCounters.Observe("completed")
	runtime.turnCounters.Observe("completed")
	runtime.turnCounters.Observe("budget_exceeded")
	runtime.turnCounters.Observe("failed")

	collector := newMetricsCollector(metricsOptions{
		runtime: runtime,
		store:   runtime.store,
		gateway: true,
		channels: metricsFakeChannels{
			names: []string{"webhook", "telegram"},
			health: map[string]gateway.Health{
				"telegram": {Status: gateway.HealthHealthy},
				"webhook":  {Status: gateway.HealthDegraded},
			},
		},
		limiter: metricsFakeLimiter{stats: gateway.InboundRateLimiterStats{
			Allowed:         10,
			DeniedPrincipal: 2,
			DeniedChannel:   1,
			Tracked:         4,
		}},
		cron:      true,
		version:   "1.3.0-test",
		commit:    "abc123",
		now:       func() time.Time { return now },
		startedAt: now.Add(-90 * time.Second),
	})
	text := collector.Metrics(ctx)

	requireMetricLine(t, text, `shelton_build_info{version="1.3.0-test",commit="abc123"} 1`)
	requireMetricLine(t, text, "shelton_uptime_seconds 90.000")
	requireMetricLine(t, text, "shelton_sessions_active 0")
	requireMetricLine(t, text, "shelton_sessions_over_cap 0")
	requireMetricLine(t, text, "shelton_sessions_evictions_total 0")

	for _, line := range []string{
		`shelton_turns_total{status="completed"} 2`,
		`shelton_turns_total{status="canceled"} 0`,
		`shelton_turns_total{status="budget_exceeded"} 1`,
		`shelton_turns_total{status="failed"} 1`,
		`shelton_turns_total{status="unknown"} 0`,
		"shelton_budget_warnings_total 0",
		"shelton_budget_exceeded_total 0",
	} {
		requireMetricLine(t, text, line)
	}

	inboxStatuses := []string{
		"received", "admitted", "queued", "dispatched", "running", "completed",
		"rejected", "expired", "failed", "cancelled", "unknown",
	}
	for _, status := range inboxStatuses {
		want := 0
		if status == "received" {
			want = 2
		}
		requireMetricLine(t, text,
			fmt.Sprintf(`shelton_gateway_inbox_messages{status=%q} %d`, status, want))
	}
	outboxStatuses := []string{
		"pending", "sending", "retry_wait", "sent", "failed", "dead",
		"cancelled", "unknown",
	}
	for _, status := range outboxStatuses {
		want := 0
		if status == "pending" {
			want = 1
		}
		requireMetricLine(t, text,
			fmt.Sprintf(`shelton_gateway_outbox_messages{status=%q} %d`, status, want))
	}

	// The queue-age family is emitted once even though both queues have a
	// pending row, and its samples are grouped under that single header.
	requireMetricLine(t, text, `shelton_gateway_oldest_pending_seconds{queue="inbox"} 120.000`)
	requireMetricLine(t, text, `shelton_gateway_oldest_pending_seconds{queue="outbox"} 90.000`)
	if got := strings.Count(text, "# HELP shelton_gateway_oldest_pending_seconds "); got != 1 {
		t.Fatalf("oldest_pending HELP count = %d, want 1 in:\n%s", got, text)
	}
	if got := strings.Count(text, "# TYPE shelton_gateway_oldest_pending_seconds "); got != 1 {
		t.Fatalf("oldest_pending TYPE count = %d, want 1 in:\n%s", got, text)
	}

	requireMetricLine(t, text, `shelton_gateway_channels{channel="telegram",healthy="true"} 1`)
	requireMetricLine(t, text, `shelton_gateway_channels{channel="webhook",healthy="false"} 1`)
	requireMetricLine(t, text, "shelton_gateway_rate_limited_total 3")
	requireMetricLine(t, text, `shelton_cron_jobs{state="active"} 1`)
	requireMetricLine(t, text, `shelton_cron_jobs{state="paused"} 1`)

	for _, source := range []string{"runtime", "inbox", "outbox", "channels", "cron"} {
		requireMetricLine(t, text,
			fmt.Sprintf(`shelton_metrics_collect_errors_total{source=%q} 0`, source))
	}

	// No queue row identifiers, session keys or payloads may leak into labels.
	for _, secret := range []string{
		"gw:telegram:private:100",
		appTestGatewayID("gwi_", "a"),
		appTestGatewayID("gwo_", "a"),
		appTestGatewayID("gwp_", "a"),
		`{"ok":true}`,
	} {
		if strings.Contains(text, secret) {
			t.Fatalf("metrics text leaks %q:\n%s", secret, text)
		}
	}
}

func TestMetricsCollectorDegradesPerSource(t *testing.T) {
	failure := fmt.Errorf("database unavailable")
	collector := newMetricsCollector(metricsOptions{
		store: metricsFakeStore{
			inboxErr:  failure,
			outboxErr: failure,
			cronErr:   failure,
		},
		gateway: true,
		cron:    true,
		version: "test",
		commit:  "none",
	})
	ctx := context.Background()

	first := collector.Metrics(ctx)
	requireMetricLine(t, first, `shelton_build_info{version="test",commit="none"} 1`)
	requireMetricLine(t, first, "shelton_sessions_active 0")
	requireNoMetric(t, first, "shelton_gateway_inbox_messages")
	requireNoMetric(t, first, "shelton_gateway_outbox_messages")
	requireNoMetric(t, first, "shelton_cron_jobs")
	requireMetricLine(t, first, `shelton_metrics_collect_errors_total{source="runtime"} 0`)
	requireMetricLine(t, first, `shelton_metrics_collect_errors_total{source="inbox"} 1`)
	requireMetricLine(t, first, `shelton_metrics_collect_errors_total{source="outbox"} 1`)
	requireMetricLine(t, first, `shelton_metrics_collect_errors_total{source="channels"} 0`)
	requireMetricLine(t, first, `shelton_metrics_collect_errors_total{source="cron"} 1`)

	second := collector.Metrics(ctx)
	requireMetricLine(t, second, `shelton_metrics_collect_errors_total{source="inbox"} 2`)
	requireMetricLine(t, second, `shelton_metrics_collect_errors_total{source="outbox"} 2`)
	requireMetricLine(t, second, `shelton_metrics_collect_errors_total{source="cron"} 2`)
}

func TestMetricsCollectorOmitsDisabledGroups(t *testing.T) {
	collector := newMetricsCollector(metricsOptions{
		store:   metricsFakeStore{},
		gateway: false,
		cron:    false,
		version: "test",
		commit:  "none",
	})
	text := collector.Metrics(context.Background())

	requireMetricLine(t, text, "shelton_build_info{version=\"test\",commit=\"none\"} 1")
	requireNoMetric(t, text, "shelton_gateway_inbox_messages")
	requireNoMetric(t, text, "shelton_gateway_outbox_messages")
	requireNoMetric(t, text, "shelton_gateway_oldest_pending_seconds")
	requireNoMetric(t, text, "shelton_gateway_channels")
	requireNoMetric(t, text, "shelton_gateway_rate_limited_total")
	requireNoMetric(t, text, "shelton_cron_jobs")
	requireMetricLine(t, text, `shelton_metrics_collect_errors_total{source="runtime"} 0`)
	requireNoMetric(t, text, `source="inbox"`)
	requireNoMetric(t, text, `source="outbox"`)
	requireNoMetric(t, text, `source="channels"`)
	requireNoMetric(t, text, `source="cron"`)
}

func TestMetricsCollectorConcurrentScrapes(t *testing.T) {
	home := t.TempDir()
	writeChatConfig(t, home, "http://127.0.0.1:1")
	runtime := openTestRuntime(t, home)
	collector := newMetricsCollector(metricsOptions{
		runtime: runtime,
		store:   runtime.store,
		gateway: true,
		cron:    true,
		version: "test",
		commit:  "none",
	})
	ctx := context.Background()

	const workers, scrapes = 8, 10
	var wg sync.WaitGroup
	failures := make(chan string, workers*scrapes)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < scrapes; j++ {
				text := collector.Metrics(ctx)
				if !strings.Contains(text, "# TYPE shelton_build_info gauge") ||
					!strings.Contains(text, "# TYPE shelton_turns_total counter") {
					failures <- text
					return
				}
			}
		}()
	}
	wg.Wait()
	close(failures)
	for text := range failures {
		t.Fatalf("concurrent scrape returned incomplete text:\n%s", text)
	}
}

func TestMetricsRendersDurationHistograms(t *testing.T) {
	histograms := newMetricsHistograms()
	histograms.ObserveTurn("runtime", "completed", 150*time.Millisecond)
	histograms.ObserveProvider("local", "ok", 90*time.Millisecond)
	histograms.ObserveTool("read_file", "ok", 25*time.Millisecond)
	histograms.ObserveQueueWait("cli", 2*time.Second)
	histograms.ObserveCron("completed", 3*time.Second)
	histograms.ObservePolicyMismatch("terminal", "blocked", "allow")
	histograms.ObservePolicyDecision("blocked", "blocked", "shell.hard_block")
	histograms.ObservePolicyApprovalWait("require_approval", 20*time.Millisecond)
	histograms.ObservePolicyHashMismatch("write_file")
	collector := newMetricsCollector(metricsOptions{
		version:    "test",
		commit:     "abc",
		histograms: histograms,
		now:        func() time.Time { return time.Unix(1000, 0).UTC() },
		startedAt:  time.Unix(900, 0).UTC(),
	})
	text := collector.Metrics(context.Background())
	for _, line := range []string{
		"# TYPE shelton_turn_duration_seconds histogram",
		`# HELP shelton_turn_duration_seconds Turn duration in seconds.`,
		`shelton_turn_duration_seconds_bucket{source="runtime",status="completed",le="0.25"} 1`,
		`shelton_turn_duration_seconds_bucket{source="runtime",status="completed",le="+Inf"} 1`,
		`shelton_turn_duration_seconds_count{source="runtime",status="completed"} 1`,
		`shelton_provider_request_duration_seconds_count{provider="local",status="ok"} 1`,
		`shelton_tool_call_duration_seconds_count{tool="read_file",status="ok"} 1`,
		`shelton_queue_wait_seconds_count{source="cli"} 1`,
		`shelton_cron_run_duration_seconds_count{status="completed"} 1`,
		`shelton_policy_mismatch_total{tool="terminal",primary="blocked",baseline="allow"} 1`,
		`shelton_policy_decisions_total{decision="blocked",risk="blocked"} 1`,
		`shelton_policy_approval_wait_seconds_count{decision="require_approval"} 1`,
		`shelton_policy_hash_mismatch_total{tool="write_file"} 1`,
	} {
		requireMetricLine(t, text, line)
	}
	if strings.Contains(text, `session_id=`) || strings.Contains(text, `command=`) {
		t.Fatalf("metrics contain a forbidden high-cardinality label:\n%s", text)
	}
}
