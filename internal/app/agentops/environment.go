package agentops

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
	"shelton/internal/security"
)

// newExecutionEnvironment builds the configured command/file environment.
// The returned bool reports whether commands run inside a disposable container
// so the terminal tool can skip host-only approval prompts while retaining the
// hard blacklist.
func NewExecutionEnvironment(ctx context.Context, cfg *config.Config, paths config.Paths, workspace string) (env.Environment, bool, error) {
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
			ProtectedPaths: EffectiveProtectedPaths(cfg, paths),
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
			ProtectedPaths: EffectiveProtectedPaths(cfg, paths),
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

// effectiveProtectedPaths returns the locations local file tools must refuse.
// The built-in baseline and the resolved profile homes are always retained;
// security.protected_paths adds entries rather than replacing them, so a
// customization cannot silently weaken the default protection. The resolved
// homes are included explicitly because security.DefaultProtectedPaths only
// sees SHELTON_HOME from the process environment, not a --home chosen at
// startup. SSH uses its own remote list: local paths have no meaning there.
func EffectiveProtectedPaths(cfg *config.Config, paths config.Paths) []string {
	protected := make([]string, 0, len(cfg.Security.ProtectedPaths)+4)
	if home := strings.TrimSpace(paths.HomeDir); home != "" {
		protected = append(protected, home)
	}
	if base := strings.TrimSpace(paths.BaseHome); base != "" && base != paths.HomeDir {
		protected = append(protected, base)
	}
	protected = append(protected, security.DefaultProtectedPaths()...)
	protected = append(protected, cfg.Security.ProtectedPaths...)
	return protected
}
