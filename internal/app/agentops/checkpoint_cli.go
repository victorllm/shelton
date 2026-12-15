package agentops

import (
	"shelton/internal/checkpoint"
	"shelton/internal/config"
	"shelton/internal/model"
)

// CheckpointCLIOptions resolves one profile and the workspace whose shadow
// repository should be inspected.
type CheckpointCLIOptions struct {
	Home       string
	Profile    string
	ConfigFile string
	Workspace  string
}

// OpenCheckpointCLI loads configuration without taking the profile lock so
// list/rollback/audit work while serve is running. A relative Workspace is
// resolved against the current directory, matching chat and serve.
func OpenCheckpointCLI(options CheckpointCLIOptions) (*checkpoint.Manager, error) {
	res, err := config.LoadAndValidate(config.Options{
		Home:       options.Home,
		Profile:    options.Profile,
		ConfigFile: options.ConfigFile,
	})
	if err != nil {
		return nil, err
	}
	if !res.Config.Checkpoint.Enabled {
		return nil, model.NewError(model.CodeInvalidInput, "app.checkpoint.cli",
			"checkpoint.enabled is false in the profile configuration")
	}
	workspace := options.Workspace
	if workspace == "" {
		workspace = res.Config.Agent.Workspace
	}
	manager, err := NewCheckpointManager(res.Config, res.Paths, workspace, nil)
	if err != nil {
		return nil, err
	}
	if manager == nil {
		return nil, model.NewError(model.CodeUnavailable, "app.checkpoint.cli",
			"checkpoint manager is not available")
	}
	return manager, nil
}
