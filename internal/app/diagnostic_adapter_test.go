package app

import (
	"testing"

	"shelton/internal/localapi"
	"shelton/internal/observability"
)

func TestDiagnosticAdapters(t *testing.T) {
	d := doctorDiagnostic(DoctorCheck{Name: "config", Status: DoctorWarn, Detail: "ok"})
	if d.Scope != observability.ScopeOffline || d.Status != observability.DiagWarn {
		t.Fatalf("doctor=%+v", d)
	}
	h := healthDiagnostic(localapi.HealthCheck{Name: "database", Status: localapi.HealthOK})
	if h.Scope != observability.ScopeRuntime || h.Status != observability.DiagOK {
		t.Fatalf("health=%+v", h)
	}
}
