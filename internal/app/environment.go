package app

import (
	"context"
	"fmt"
	"strings"

	"shelton/internal/config"
	"shelton/internal/env"
	"shelton/internal/env/docker"
	"shelton/internal/env/local"
	sshenv "shelton/internal/env/ssh"
	"shelton/internal/model"
)

// newExecutionEnvironment builds the configured command/file environment.
// The returned bool reports whether commands run inside a disposable container
// so the terminal tool can skip host-only approval prompts while retaining the
// hard blacklist.
func newExecutionEnvironment(ctx context.Context, cfg *config.Config, workspace string) (env.Environment, bool, error) {
	if cfg == nil {
		return nil, false, model.NewError(model.CodeInvalidInput, "app.environment", "configuration is nil")
	}
	backend := strings.TrimSpace(cfg.Terminal.Backend)
	if backend == "" {
		backend = "local"
	}
	switch backend {
	case "local":
		environment, err := local.New(local.Options{
			WorkspaceRoot:  workspace,
			EnvWhitelist:   cfg.Terminal.EnvPassthrough,
			MaxOutputBytes: cfg.Terminal.MaxOutputChars,
		})
		if err != nil {
			return nil, false, model.WrapError(model.CodeInvalidInput, "app.environment", err)
		}
		return environment, false, nil
	case "docker":
		readOnlyRoot := cfg.Terminal.Docker.ReadOnlyRoot
		environment, err := docker.New(ctx, docker.Options{
			WorkspaceRoot:  workspace,
			Image:          cfg.Terminal.Docker.Image,
			ReadOnlyRoot:   &readOnlyRoot,
			Network:        cfg.Terminal.Docker.Network,
			EnvWhitelist:   cfg.Terminal.EnvPassthrough,
			MaxOutputBytes: cfg.Terminal.MaxOutputChars,
		})
		if err != nil {
			return nil, false, err
		}
		return environment, true, nil
	case "ssh":
		remoteWorkspace := strings.TrimSpace(cfg.Terminal.SSH.Workspace)
		if remoteWorkspace == "" {
			// Config validation requires an explicit remote workspace. Fall
			// back to the caller's workspace for programmatic configs; ssh.New
			// rejects it if it is not an absolute remote directory.
			remoteWorkspace = workspace
		}
		environment, err := sshenv.New(ctx, sshenv.Options{
			Host:           cfg.Terminal.SSH.Host,
			Port:           cfg.Terminal.SSH.Port,
			User:           cfg.Terminal.SSH.User,
			KeyFile:        cfg.Terminal.SSH.Key,
			KnownHostsFile: cfg.Terminal.SSH.KnownHosts,
			WorkspaceRoot:  remoteWorkspace,
			EnvWhitelist:   cfg.Terminal.EnvPassthrough,
			MaxOutputBytes: cfg.Terminal.MaxOutputChars,
		})
		if err != nil {
			return nil, false, err
		}
		return environment, false, nil
	default:
		return nil, false, model.NewError(model.CodeInvalidInput, "app.environment",
			fmt.Sprintf("terminal backend %q is not implemented in this build; use \"local\", \"docker\" or \"ssh\"", backend))
	}
}
