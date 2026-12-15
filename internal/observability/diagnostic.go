package observability

// DiagnosticScope distinguishes offline doctor checks from live runtime checks.
type DiagnosticScope string

const (
	ScopeOffline DiagnosticScope = "offline"
	ScopeRuntime DiagnosticScope = "runtime"
)

// DiagnosticStatus is the shared status vocabulary for doctor and healthz.
type DiagnosticStatus string

const (
	DiagOK       DiagnosticStatus = "ok"
	DiagWarn     DiagnosticStatus = "warn"
	DiagError    DiagnosticStatus = "error"
	DiagDisabled DiagnosticStatus = "disabled"
	DiagSkip     DiagnosticStatus = "skip"
)

// DiagnosticCheck is one normalized diagnostic result. Detail never includes
// secrets, tokens, prompts or user message bodies.
type DiagnosticCheck struct {
	Name    string           `json:"name"`
	Scope   DiagnosticScope  `json:"scope"`
	Status  DiagnosticStatus `json:"status"`
	Detail  string           `json:"detail,omitempty"`
	Version string           `json:"version,omitempty"`
}

// NormalizeHealthStatus maps legacy health status strings to diagnostic status.
func NormalizeHealthStatus(status string) DiagnosticStatus {
	switch status {
	case "ok":
		return DiagOK
	case "warn", "degraded":
		return DiagWarn
	case "error":
		return DiagError
	case "disabled":
		return DiagDisabled
	case "skip":
		return DiagSkip
	default:
		return DiagWarn
	}
}
