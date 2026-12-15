package app

import (
	"context"
	"log/slog"

	"shelton/internal/app/agentops"
	"shelton/internal/checkpoint"
	"shelton/internal/config"
	"shelton/internal/env"
	mcpclient "shelton/internal/mcp"
)

type workspacePolicy = agentops.WorkspacePolicy

func newWorkspacePolicy(cfg *config.Config) (*workspacePolicy, error) {
	return agentops.NewWorkspacePolicy(cfg)
}
func canonicalExistingDir(value string) (string, error) {
	return agentops.CanonicalExistingDir(value)
}
func canonicalLenient(value string) (string, error) { return agentops.CanonicalLenient(value) }
func pathWithin(root, target string) bool           { return agentops.PathWithin(root, target) }
func sameWorkspace(a, b string) bool                { return agentops.SameWorkspace(a, b) }
func pathKey(value string) string                   { return agentops.PathKey(value) }

func setupMCP(ctx context.Context, cfg *config.Config, profileEnv map[string]string, version string,
	logger *slog.Logger) (*mcpclient.Manager, error) {
	return agentops.SetupMCP(ctx, cfg, profileEnv, version, logger)
}

func newCheckpointManager(cfg *config.Config, paths config.Paths, workspace string, logger *slog.Logger) (*checkpoint.Manager, error) {
	return agentops.NewCheckpointManager(cfg, paths, workspace, logger)
}
func newExecutionEnvironment(ctx context.Context, cfg *config.Config, paths config.Paths, workspace string) (env.Environment, bool, error) {
	return agentops.NewExecutionEnvironment(ctx, cfg, paths, workspace)
}
func effectiveProtectedPaths(cfg *config.Config, paths config.Paths) []string {
	return agentops.EffectiveProtectedPaths(cfg, paths)
}
func OpenCheckpointCLI(options CheckpointCLIOptions) (*checkpoint.Manager, error) {
	return agentops.OpenCheckpointCLI(options)
}

type CheckpointCLIOptions = agentops.CheckpointCLIOptions
type SkillsCLIOptions = agentops.SkillsCLIOptions
type SkillsCLIService = agentops.SkillsCLIService

func OpenSkillsCLI(options SkillsCLIOptions) (*SkillsCLIService, error) {
	return agentops.OpenSkillsCLI(options)
}

type MCPReloadResult = agentops.MCPReloadResult
