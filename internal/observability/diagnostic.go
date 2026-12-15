package observability

import "sort"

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

// DiagnosticDefinition describes one stable check name and its scope.
type DiagnosticDefinition struct {
	Name        string
	Scope       DiagnosticScope
	Description string
}

// DiagnosticRegistry owns the fixed check-name vocabulary shared by doctor
// and healthz. Unknown or duplicate names are rejected.
type DiagnosticRegistry struct {
	defs map[string]DiagnosticDefinition
}

var defaultDiagnosticRegistry = NewDiagnosticRegistry([]DiagnosticDefinition{
	{Name: "profile", Scope: ScopeOffline},
	{Name: "config", Scope: ScopeOffline},
	{Name: "database", Scope: ScopeRuntime},
	{Name: "migrations", Scope: ScopeOffline},
	{Name: "profile_lock", Scope: ScopeRuntime},
	{Name: "secret_file", Scope: ScopeOffline},
	{Name: "gateway", Scope: ScopeRuntime},
	{Name: "gateway_inbox", Scope: ScopeRuntime},
	{Name: "gateway_outbox", Scope: ScopeRuntime},
	{Name: "cron", Scope: ScopeRuntime},
	{Name: "runtime", Scope: ScopeRuntime},
	{Name: "model", Scope: ScopeOffline},
	{Name: "security", Scope: ScopeOffline},
	{Name: "capacity", Scope: ScopeOffline},
	{Name: "session_queue", Scope: ScopeOffline},
	{Name: "gateway_discovery", Scope: ScopeOffline},
	{Name: "mcp", Scope: ScopeOffline},
	{Name: "disk", Scope: ScopeOffline},
	{Name: "provider", Scope: ScopeOffline},
	{Name: "tool_snapshot", Scope: ScopeRuntime},
})

func NewDiagnosticRegistry(defs []DiagnosticDefinition) *DiagnosticRegistry {
	r := &DiagnosticRegistry{defs: make(map[string]DiagnosticDefinition, len(defs))}
	for _, def := range defs {
		if def.Name != "" {
			r.defs[def.Name] = def
		}
	}
	return r
}

func DefaultDiagnosticRegistry() *DiagnosticRegistry { return defaultDiagnosticRegistry }

func (r *DiagnosticRegistry) Register(def DiagnosticDefinition) error {
	if def.Name == "" {
		return nil
	}
	if _, exists := r.defs[def.Name]; exists {
		return errDuplicateDiagnostic(def.Name)
	}
	r.defs[def.Name] = def
	return nil
}

func (r *DiagnosticRegistry) List(scope DiagnosticScope) []DiagnosticDefinition {
	out := make([]DiagnosticDefinition, 0)
	for _, def := range r.defs {
		if scope == "" || def.Scope == scope {
			out = append(out, def)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

type diagnosticError string

func (e diagnosticError) Error() string { return string(e) }
func errDuplicateDiagnostic(name string) error {
	return diagnosticError("duplicate diagnostic check: " + name)
}
