package app

import (
	"context"
	"log/slog"

	"shelton/internal/app/agentops"
	"shelton/internal/config"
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
