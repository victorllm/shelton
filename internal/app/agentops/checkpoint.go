package agentops

import (
	"log/slog"
	"path/filepath"
	"strings"

	"shelton/internal/checkpoint"
	"shelton/internal/config"
	"shelton/internal/model"
)

// newCheckpointManager returns nil when checkpoints are disabled. Callers pass
// it only to tools whose operations touch the local workspace.
func NewCheckpointManager(cfg *config.Config, paths config.Paths, workspace string, logger *slog.Logger) (*checkpoint.Manager, error) {
	if cfg == nil || !cfg.Checkpoint.Enabled {
		return nil, nil
	}
	workspace = strings.TrimSpace(workspace)
	if workspace == "" {
		return nil, model.NewError(model.CodeInvalidInput, "app.checkpoint", "workspace is empty")
	}
	absolute, err := filepath.Abs(workspace)
	if err != nil {
		return nil, model.WrapErrorf(model.CodeInvalidInput, "app.checkpoint", err, "resolve workspace %q", workspace)
	}
	manager, err := checkpoint.New(checkpoint.Options{
		Dir:            paths.CheckpointDir(),
		Workspace:      absolute,
		MaxFileBytes:   cfg.Checkpoint.MaxFileBytes,
		MaxRepoBytes:   cfg.Checkpoint.MaxRepoBytes,
		MaxCheckpoints: cfg.Checkpoint.MaxCheckpoints,
		Exclude:        cfg.Checkpoint.Exclude,
		Logger:         logger,
	})
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "app.checkpoint", err)
	}
	return manager, nil
}
