package app

import (
	"context"
	"fmt"
	"strings"

	"shelton/internal/config"
	"shelton/internal/env"
	"shelton/internal/env/docker"
	"shelton/internal/env/local"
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
	default:
		return nil, false, model.NewError(model.CodeInvalidInput, "app.environment",
			fmt.Sprintf("terminal backend %q is not implemented in this build; use \"local\" or \"docker\"", backend))
	}
}
