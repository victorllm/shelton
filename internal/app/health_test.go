package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"shelton/internal/config"
	"shelton/internal/gateway"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

func TestHealthReporterReportsDatabaseAndDisabledSubsystems(t *testing.T) {
	home := t.TempDir()
	paths, err := config.ResolvePaths(config.PathOptions{Home: home})
	if err != nil {
		t.Fatalf("resolve paths: %v", err)
	}
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("ensure dirs: %v", err)
	}
	store, err := sqlite.Open(context.Background(), paths.StateDB())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = store.Close() }()

	reporter := healthReporter{
		runtime: &Runtime{store: store, lock: &profileLock{}},
	}
	report := reporter.Health(context.Background())
	if report.Status != localapi.HealthOK {
		t.Errorf("status = %q, want ok: %+v", report.Status, report.Checks)
	}
	checks := make(map[string]localapi.HealthCheck)
	for _, check := range report.Checks {
		checks[check.Name] = check
	}
	if check := checks["database"]; check.Status != localapi.HealthOK {
		t.Errorf("database = %+v", check)
	}
	if check := checks["profile_lock"]; check.Status != localapi.HealthOK {
		t.Errorf("profile_lock = %+v", check)
	}
	if check := checks["gateway"]; check.Status != localapi.HealthDisabled {
		t.Errorf("gateway = %+v, want disabled", check)
	}
	if check := checks["cron"]; check.Status != localapi.HealthDisabled {
		t.Errorf("cron = %+v, want disabled", check)
	}
	check := checks["runtime"]
	if check.Status != localapi.HealthOK || !strings.HasPrefix(check.Detail, "goroutines ") {
		t.Errorf("runtime = %+v, want an ok goroutine gauge", check)
	}
	if !strings.Contains(check.Detail, "sessions 0/128") ||
		!strings.Contains(check.Detail, "evictions 0") ||
		!strings.Contains(check.Detail, "over_cap=false") {
		t.Errorf("runtime detail = %q, want session cache counters", check.Detail)
	}
}

func TestHealthReporterDatabaseFailureIsUnhealthy(t *testing.T) {
	home := t.TempDir()
	paths, err := config.ResolvePaths(config.PathOptions{Home: home})
	if err != nil {
		t.Fatalf("resolve paths: %v", err)
	}
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("ensure dirs: %v", err)
	}
	store, err := sqlite.Open(context.Background(), paths.StateDB())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	reporter := healthReporter{runtime: &Runtime{store: store, lock: &profileLock{}}}
	report := reporter.Health(context.Background())
	if report.Status != localapi.HealthError {
		t.Fatalf("status = %q, want error: %+v", report.Status, report.Checks)
	}
	for _, check := range report.Checks {
		if check.Name == "database" && check.Status != localapi.HealthError {
			t.Errorf("database = %+v, want error", check)
		}
	}
}

type fakeLimiterStats struct {
	stats gateway.InboundRateLimiterStats
}

func (f fakeLimiterStats) Stats() gateway.InboundRateLimiterStats { return f.stats }

func TestHealthReporterControlPlaneQueueChecks(t *testing.T) {
	home := t.TempDir()
	paths, err := config.ResolvePaths(config.PathOptions{Home: home})
	if err != nil {
		t.Fatalf("resolve paths: %v", err)
	}
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("ensure dirs: %v", err)
	}
	store, err := sqlite.Open(context.Background(), paths.StateDB())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = store.Close() }()

	recovery := &gatewayRecoveryRuntime{done: make(chan struct{})}
	outbox := &outboxRuntime{done: make(chan struct{})}
	reporter := healthReporter{
		runtime:      &Runtime{store: store, lock: &profileLock{}},
		controlPlane: true,
		recovery:     recovery,
		outbox:       outbox,
		limiter: fakeLimiterStats{stats: gateway.InboundRateLimiterStats{
			Allowed: 7, DeniedPrincipal: 2, DeniedChannel: 1,
		}},
		gateway: &gatewayRunner{deliveries: map[gateway.Platform]*gateway.Delivery{
			gateway.Platform("telegram"): nil,
		}},
	}
	report := reporter.Health(context.Background())
	checks := map[string]localapi.HealthCheck{}
	for _, check := range report.Checks {
		checks[check.Name] = check
	}
	if report.Status != localapi.HealthOK {
		t.Fatalf("status = %q: %+v", report.Status, report.Checks)
	}
	inbox := checks["gateway_inbox"]
	if inbox.Status != localapi.HealthOK ||
		!strings.Contains(inbox.Detail, "depth=0/10000") ||
		!strings.Contains(inbox.Detail, "unknown=0") ||
		!strings.Contains(inbox.Detail, "reaper=running") {
		t.Errorf("gateway_inbox = %+v", inbox)
	}
	outboxCheck := checks["gateway_outbox"]
	if outboxCheck.Status != localapi.HealthOK ||
		!strings.Contains(outboxCheck.Detail, "dead=0") ||
		!strings.Contains(outboxCheck.Detail, "worker=running") {
		t.Errorf("gateway_outbox = %+v", outboxCheck)
	}
	gatewayCheck := checks["gateway"]
	if !strings.Contains(gatewayCheck.Detail, "telegram") ||
		!strings.Contains(gatewayCheck.Detail, "denied_principal=2") {
		t.Errorf("gateway = %+v", gatewayCheck)
	}

	// A stopped worker is a hard health failure: no row will drain.
	close(outbox.done)
	close(recovery.done)
	report = reporter.Health(context.Background())
	checks = map[string]localapi.HealthCheck{}
	for _, check := range report.Checks {
		checks[check.Name] = check
	}
	if report.Status != localapi.HealthError {
		t.Fatalf("stopped status = %q, want error", report.Status)
	}
	if checks["gateway_inbox"].Status != localapi.HealthError ||
		!strings.Contains(checks["gateway_inbox"].Detail, "reaper=stopped") {
		t.Errorf("stopped gateway_inbox = %+v", checks["gateway_inbox"])
	}
	if checks["gateway_outbox"].Status != localapi.HealthError ||
		!strings.Contains(checks["gateway_outbox"].Detail, "worker=stopped") {
		t.Errorf("stopped gateway_outbox = %+v", checks["gateway_outbox"])
	}
}

func TestHealthReporterLocalOnlyControlPlaneShowsLimiter(t *testing.T) {
	home := t.TempDir()
	paths, err := config.ResolvePaths(config.PathOptions{Home: home})
	if err != nil {
		t.Fatalf("resolve paths: %v", err)
	}
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("ensure dirs: %v", err)
	}
	store, err := sqlite.Open(context.Background(), paths.StateDB())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = store.Close() }()

	reporter := healthReporter{
		runtime:      &Runtime{store: store, lock: &profileLock{}},
		controlPlane: true,
		recovery:     &gatewayRecoveryRuntime{done: make(chan struct{})},
		outbox:       &outboxRuntime{done: make(chan struct{})},
		limiter: fakeLimiterStats{stats: gateway.InboundRateLimiterStats{
			Allowed: 3, DeniedPrincipal: 4,
		}},
	}
	report := reporter.Health(context.Background())
	if report.Status != localapi.HealthOK {
		t.Fatalf("status = %q: %+v", report.Status, report.Checks)
	}
	for _, check := range report.Checks {
		if check.Name != "gateway" {
			continue
		}
		if check.Status != localapi.HealthOK ||
			!strings.Contains(check.Detail, "allowed=3") ||
			!strings.Contains(check.Detail, "denied_principal=4") {
			t.Fatalf("local-only gateway = %+v", check)
		}
		return
	}
	t.Fatal("gateway check missing")
}

func TestHealthReporterControlPlaneRequiresWorkers(t *testing.T) {
	home := t.TempDir()
	paths, err := config.ResolvePaths(config.PathOptions{Home: home})
	if err != nil {
		t.Fatalf("resolve paths: %v", err)
	}
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("ensure dirs: %v", err)
	}
	store, err := sqlite.Open(context.Background(), paths.StateDB())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = store.Close() }()

	reporter := healthReporter{
		runtime:      &Runtime{store: store, lock: &profileLock{}},
		controlPlane: true,
	}
	report := reporter.Health(context.Background())
	if report.Status != localapi.HealthError {
		t.Fatalf("missing workers status = %q, want error", report.Status)
	}
	for _, check := range report.Checks {
		if check.Name == "gateway_inbox" || check.Name == "gateway_outbox" {
			if check.Status != localapi.HealthError {
				t.Errorf("%s = %+v, want error", check.Name, check)
			}
		}
	}
}

func TestQueueHealthThresholds(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	oldest := now.Add(-6 * time.Minute)
	tests := []struct {
		name      string
		stats     model.GatewayQueueStats
		delivery  bool
		want      string
		wantNotes []string
	}{
		{
			name:      "empty",
			stats:     model.GatewayQueueStats{Counts: map[string]int64{}},
			want:      localapi.HealthOK,
			wantNotes: []string{"depth=0/10000", "oldest=none", "unknown=0"},
		},
		{
			name: "warn depth",
			stats: model.GatewayQueueStats{
				Counts: map[string]int64{},
				Depth:  healthQueueWarn,
			},
			want:      localapi.HealthDegraded,
			wantNotes: []string{"depth=8000/10000"},
		},
		{
			name: "old backlog",
			stats: model.GatewayQueueStats{
				Counts:        map[string]int64{},
				Depth:         1,
				OldestPending: &oldest,
			},
			want:      localapi.HealthDegraded,
			wantNotes: []string{"oldest=6m0s"},
		},
		{
			name: "inbox unknown",
			stats: model.GatewayQueueStats{
				Counts: map[string]int64{model.GatewayInboxUnknown: 1},
				Depth:  1,
			},
			want:      localapi.HealthDegraded,
			wantNotes: []string{"unknown=1"},
		},
		{
			name: "outbox retry unknown dead",
			stats: model.GatewayQueueStats{
				Counts: map[string]int64{
					model.GatewayOutboxRetryWait: 2,
					model.GatewayOutboxUnknown:   1,
					model.GatewayOutboxDead:      1,
				},
				Depth: 4,
			},
			delivery:  true,
			want:      localapi.HealthDegraded,
			wantNotes: []string{"retry=2 unknown=1 dead=1"},
		},
		{
			name: "outbox retry only stays ok",
			stats: model.GatewayQueueStats{
				Counts: map[string]int64{model.GatewayOutboxRetryWait: 2},
				Depth:  2,
			},
			delivery:  true,
			want:      localapi.HealthOK,
			wantNotes: []string{"retry=2 unknown=0 dead=0"},
		},
		{
			name: "outbox healthy",
			stats: model.GatewayQueueStats{
				Counts: map[string]int64{model.GatewayOutboxPending: 1},
				Depth:  1,
			},
			delivery:  true,
			want:      localapi.HealthOK,
			wantNotes: []string{"retry=0 unknown=0 dead=0"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			status, notes := queueHealth(test.stats, now, test.delivery, queueThresholds{})
			if status != test.want {
				t.Fatalf("status = %q, want %q (notes=%v)", status, test.want, notes)
			}
			joined := strings.Join(notes, " ")
			for _, want := range test.wantNotes {
				if !strings.Contains(joined, want) {
					t.Errorf("notes %q missing %q", joined, want)
				}
			}
		})
	}
}
