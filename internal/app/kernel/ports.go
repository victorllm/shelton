package kernel

import (
	"context"
	"log/slog"

	"shelton/internal/approval"
	"shelton/internal/config"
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

// ApprovalState is the narrow port exposing pending approval state to the core.
type ApprovalState interface {
	Pending() []approval.Request
}

// RuntimeDeps is the explicit dependency set for the kernel Runtime core.
// Background services and entry adapters are deliberately not included.
type RuntimeDeps struct {
	Settings *SettingsStore
	Paths    config.Paths
	Logger   *slog.Logger
	Store    RuntimeStore
}
