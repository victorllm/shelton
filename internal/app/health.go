package app

import (
	"context"
	"fmt"
	"runtime"
	"time"

	"shelton/internal/cron"
	"shelton/internal/localapi"
	"shelton/internal/store/sqlite"
)

// healthTimeout bounds /healthz work so a stalled database cannot hang a
// supervisor probe.
const healthTimeout = 3 * time.Second

// healthReporter composes the resident runtime, messaging adapters and cron
// scheduler into the unauthenticated /healthz response. It deliberately does
// not expose profile paths or credentials.
type healthReporter struct {
	runtime   *Runtime
	gateway   *gatewayRunner
	scheduler *cron.Engine
}

// Health implements localapi.HealthReporter.
func (h healthReporter) Health(ctx context.Context) localapi.HealthReport {
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()

	report := localapi.HealthReport{Checks: make([]localapi.HealthCheck, 0, 5)}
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

	if h.gateway == nil {
		add("gateway", localapi.HealthDisabled, "no adapters enabled")
	} else {
		add("gateway", localapi.HealthOK,
			fmt.Sprintf("%d adapter(s) running", len(h.gateway.deliveries)))
	}

	if h.scheduler == nil {
		add("cron", localapi.HealthDisabled, "scheduler disabled")
	} else {
		add("cron", localapi.HealthOK, "scheduler running")
	}

	// The goroutine count is a cheap leak signal for long-running deployments
	// and is what the M2 soak samples; it carries no user data.
	add("runtime", localapi.HealthOK, fmt.Sprintf("goroutines %d", runtime.NumGoroutine()))

	report.Status = overallHealth(report.Checks)
	return report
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

var _ localapi.HealthReporter = healthReporter{}
