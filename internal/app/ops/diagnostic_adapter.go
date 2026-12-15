package ops

import (
	"shelton/internal/observability"
)

func DoctorDiagnostic(check DoctorCheck) observability.DiagnosticCheck {
	return observability.DiagnosticCheck{Name: check.Name, Scope: observability.ScopeOffline,
		Status: observability.NormalizeHealthStatus(check.Status), Detail: check.Detail}
}
