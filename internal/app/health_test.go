package app

import (
	"context"
	"strings"
	"testing"

	"shelton/internal/config"
	"shelton/internal/localapi"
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
