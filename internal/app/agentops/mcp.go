package agentops

import (
	"context"
	"log/slog"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"shelton/internal/config"
	mcpclient "shelton/internal/mcp"
	"shelton/internal/model"
	"shelton/internal/observability"
)

// setupMCP starts the configured stdio MCP servers and imports their tools.
// A server that fails to start is logged and skipped; MCP is optional and must
// never prevent the agent from running. The manager is nil when no server is
// enabled.
func SetupMCP(ctx context.Context, cfg *config.Config,
	profileEnv map[string]string, version string, logger *slog.Logger) (*mcpclient.Manager, error) {
	if cfg == nil {
		return nil, model.NewError(model.CodeInvalidInput, "app.mcp", "configuration is nil")
	}
	names := make([]string, 0, len(cfg.MCP.Servers))
	for name, server := range cfg.MCP.Servers {
		if server.Enabled {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil, nil
	}
	sort.Strings(names)

	workspace := strings.TrimSpace(cfg.Agent.Workspace)
	if workspace == "" {
		workspace = "."
	}
	absoluteWorkspace, err := filepath.Abs(workspace)
	if err != nil {
		return nil, model.WrapErrorf(model.CodeInvalidInput, "app.mcp", err,
			"agent.workspace %q", cfg.Agent.Workspace)
	}
	servers := make([]mcpclient.ServerConfig, 0, len(names))
	for _, name := range names {
		server := cfg.MCP.Servers[name]
		var timeout time.Duration
		if server.TimeoutSeconds > 0 {
			timeout = time.Duration(server.TimeoutSeconds) * time.Second
		}
		headers := make(http.Header, len(server.Headers))
		for headerName, value := range server.Headers {
			headers.Set(strings.TrimSpace(headerName), value)
		}
		servers = append(servers, mcpclient.ServerConfig{
			Name:      name,
			Transport: server.Transport,
			URL:       server.URL,
			Headers:   headers,
			Command:   server.Command,
			Args:      append([]string(nil), server.Args...),
			Env:       cloneStringMap(server.Env),
			Timeout:   timeout,
			Include:   append([]string(nil), server.Tools.Include...),
			Exclude:   append([]string(nil), server.Tools.Exclude...),
		})
	}
	manager, err := mcpclient.NewManager(mcpclient.ManagerOptions{
		Workspace: absoluteWorkspace,
		Servers:   servers,
		LookupEnv: func(name string) (string, bool) {
			value, ok := profileEnv[name]
			return value, ok
		},
		Version: version,
		Logger:  logger,
	})
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "app.mcp", err)
	}
	if err := manager.Start(ctx); err != nil {
		manager.Close()
		if ctx.Err() != nil {
			return nil, model.WrapError(model.CodeCanceled, "app.mcp", err)
		}
		return nil, model.WrapError(model.CodeInternal, "app.mcp", err)
	}
	if names := manager.ToolNames(); len(names) > 0 {
		logger.Info("MCP tools imported",
			observability.Component("app.mcp"),
			slog.Int("servers", len(servers)),
			slog.Int("tools", len(names)))
	}
	// The resolved profile home is intentionally not exposed to MCP servers;
	// only the baseline environment and explicit server env are passed.
	return manager, nil
}

func cloneStringMap(source map[string]string) map[string]string {
	if source == nil {
		return nil
	}
	cloned := make(map[string]string, len(source))
	for key, value := range source {
		cloned[key] = value
	}
	return cloned
}
