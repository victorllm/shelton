package kernel

import (
	"context"
	"log/slog"
	"time"

	"shelton/internal/agent"
	"shelton/internal/approval"
	"shelton/internal/config"
	"shelton/internal/contract"
	"shelton/internal/model"
	"shelton/internal/policy"
	"shelton/internal/tool"
)

// RuntimeStore is the consumer-side persistence port required by the kernel
// runtime. Concrete SQLite adapters live in the app composition root.
type RuntimeStore interface {
	SessionStore
}

// SessionRegistry is the narrow port for resident session actor ownership.
type SessionRegistry interface {
	Close(ctx context.Context) error
}

// ToolRuntime is the narrow port for workspace tool stack ownership.
type ToolRuntime interface {
	CurrentSnapshot(workspace string) *tool.ToolSnapshot
}

// ApprovalService is the narrow approval interaction/state port.
type ApprovalService interface {
	Pending() []approval.Request
	PendingForSession(sessionKey string) []approval.Request
	Resolve(id string, decision approval.Decision) error
	ConfirmAlways(ctx context.Context, id string) error
	ClearSession(sessionID string)
}

// RunnerFactory builds a runner for one session scope. The composition root
// supplies provider, prompt and tool-stack wiring.
type RunnerFactory interface {
	BuildRunner(ctx context.Context, sessionID, modelSpec string, sink agent.EventSink,
		stack ToolStackHandle) (*agent.Runner, error)
}

// ToolStackHandle is an opaque reference to one acquisition of a workspace
// tool stack. Its concrete implementation remains in app/toolruntime.
type ToolStackHandle interface {
	WorkspacePath() string
	ToolSet() *tool.Set
	SetToolSet(*tool.Set)
	CloseProcesses(ctx context.Context, ids []string) error
}

// EventSink publishes session events without owning persistence semantics.
type EventSink interface {
	Emit(ctx context.Context, event model.Event)
}

// PolicyAuthorizer is the single policy decision port.
type PolicyAuthorizer interface {
	Authorize(ctx context.Context, request policy.PolicyRequest) (policy.Decision, error)
}

// RuntimeDeps is the explicit dependency set for the kernel Runtime core.
// Background services and entry adapters are deliberately not included.
type RuntimeDeps struct {
	Settings  *SettingsStore
	Paths     config.Paths
	Logger    *slog.Logger
	Version   string
	Store     RuntimeStore
	Tools     ToolRuntime
	Approvals ApprovalService
	Runner    RunnerFactory
	Events    EventSink
	Policy    PolicyAuthorizer
	Clock     func() time.Time
	NewID     func(prefix string) (string, error)
}

// ModelCatalog is the provider/catalog port used by kernel model state.
type ModelCatalog interface {
	Catalog(ctx context.Context) (contract.ModelCatalog, error)
	Info(spec string) contract.ModelInfo
}

// ContractServices bundles the canonical contract services exposed to entries.
type ContractServices struct {
	Session contract.SessionService
	Model   contract.ModelService
	Command contract.CommandService
}
