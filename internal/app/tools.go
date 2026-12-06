package app

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"shelton/internal/approval"
	"shelton/internal/config"
	"shelton/internal/env"
	mcpclient "shelton/internal/mcp"
	memorystore "shelton/internal/memory"
	"shelton/internal/model"
	"shelton/internal/observability"
	skillstore "shelton/internal/skill"
	"shelton/internal/tool"
	cronjobtools "shelton/internal/tool/builtin/cronjob"
	filetools "shelton/internal/tool/builtin/file"
	memorytools "shelton/internal/tool/builtin/memory"
	processtools "shelton/internal/tool/builtin/process"
	sessionsearch "shelton/internal/tool/builtin/sessionsearch"
	skilltools "shelton/internal/tool/builtin/skills"
	terminaltools "shelton/internal/tool/builtin/terminal"
)

// chatTools owns the tool registry and the host resources it needs. The
// composition root registers the non-skill tools first, freezes a probe to
// derive skill availability, then registers the skills tools and freezes the
// final snapshot the agent advertises.
type chatTools struct {
	registry     *tool.Registry
	processes    *processtools.Manager
	environment  env.Environment
	mcp          *mcpclient.Manager
	ownsMCP      bool
	logger       *slog.Logger
	availability skillstore.Availability
}

// chatToolsConfig selects the workspace and MCP ownership for one tool stack.
// Every workspace gets its own execution environment, checkpoint manager,
// process manager and registry. MCP servers are process-wide: secondary
// stacks reuse the manager the composition root started instead of launching
// a second set of servers.
type chatToolsConfig struct {
	workspace string
	// sharedMCP marks mcp as the process-wide manager. A nil manager with
	// sharedMCP true means the runtime has no MCP servers configured.
	sharedMCP bool
	mcp       *mcpclient.Manager
}

// newChatTools builds the configured execution environment for one workspace
// and registers every built-in tool except the skills tools. Dangerous
// terminal commands use the optional interactive approval broker; without one
// they fail closed. A container backend skips host-only approval prompts but
// still enforces the hard blacklist. A nil cronManager omits the cronjob tool.
func newChatTools(ctx context.Context, cfg *config.Config, paths config.Paths, memories *memorystore.Manager,
	approvals *approval.Broker, cronManager cronjobtools.Manager, searcher sessionsearch.Searcher,
	profileEnv map[string]string, version string, logger *slog.Logger,
	toolsConfig chatToolsConfig) (*chatTools, error) {
	if strings.TrimSpace(toolsConfig.workspace) == "" {
		return nil, model.NewError(model.CodeInvalidInput, "app.tools", "workspace is empty")
	}
	workspace, err := filepath.Abs(strings.TrimSpace(toolsConfig.workspace))
	if err != nil {
		return nil, model.WrapErrorf(model.CodeInvalidInput, "app.tools", err,
			"workspace %q", toolsConfig.workspace)
	}
	environment, containerBackend, err := newExecutionEnvironment(ctx, cfg, paths, workspace)
	if err != nil {
		return nil, err
	}
	checkpoints, err := newCheckpointManager(cfg, paths, workspace, logger)
	if err != nil {
		_ = environment.Close()
		return nil, err
	}
	processes := processtools.NewManager(processtools.ManagerOptions{})
	var mcpManager *mcpclient.Manager
	ownsMCP := !toolsConfig.sharedMCP
	ok := false
	defer func() {
		if ok {
			return
		}
		if mcpManager != nil && ownsMCP {
			mcpManager.Close()
		}
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = processes.Close(closeCtx)
		_ = environment.Close()
	}()
	registry := tool.NewRegistry(tool.Options{
		ArtifactsDir: paths.ArtifactsDir(),
		Logger:       logger,
	})

	timeout := time.Duration(cfg.Terminal.TimeoutSeconds) * time.Second
	if err := terminaltools.Register(registry, terminaltools.Options{
		Environment:      environment,
		Processes:        processes,
		DefaultTimeout:   timeout,
		Approvals:        approvals,
		ContainerBackend: containerBackend,
		Checkpoints:      checkpoints,
	}); err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.tools", err)
	}
	if err := processtools.Register(registry, processtools.Options{Processes: processes}); err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.tools", err)
	}
	if err := filetools.Register(registry, filetools.Options{
		Environment:    environment,
		MaxOutputChars: cfg.Terminal.MaxOutputChars,
		Checkpoints:    checkpoints,
	}); err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.tools", err)
	}
	if err := memorytools.Register(registry, memorytools.Options{Manager: memories}); err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.tools", err)
	}
	if searcher != nil {
		if err := sessionsearch.Register(registry, sessionsearch.Options{Searcher: searcher}); err != nil {
			return nil, model.WrapError(model.CodeInternal, "app.tools", err)
		}
	}
	if cronManager != nil {
		if err := cronjobtools.Register(registry, cronjobtools.Options{Manager: cronManager}); err != nil {
			return nil, model.WrapError(model.CodeInternal, "app.tools", err)
		}
	}
	if toolsConfig.sharedMCP {
		mcpManager = toolsConfig.mcp
	} else {
		mcpManager, err = setupMCP(ctx, cfg, profileEnv, version, logger)
		if err != nil {
			return nil, err
		}
	}
	if mcpManager != nil {
		if _, err := mcpManager.RegisterTools(registry, approvals); err != nil {
			return nil, model.WrapError(model.CodeInternal, "app.tools.mcp", err)
		}
	}

	probe, err := registry.Freeze(ctx, "cli")
	if err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.tools", err)
	}
	availability := skillstore.Availability{
		Tools:    make(map[string]bool, len(probe.Names())),
		Toolsets: make(map[string]bool, len(probe.Toolsets())),
	}
	for _, name := range probe.Names() {
		availability.Tools[name] = true
	}
	for _, name := range probe.Toolsets() {
		availability.Toolsets[name] = true
	}
	// Skills tools are registered after the probe; make them visible to skill
	// `requires_tools` conditions as well.
	availability.Toolsets["skills"] = true
	for _, name := range []string{"skills_list", "skill_view", "skill_manage"} {
		availability.Tools[name] = true
	}

	ok = true
	return &chatTools{
		registry:     registry,
		processes:    processes,
		environment:  environment,
		mcp:          mcpManager,
		ownsMCP:      ownsMCP,
		logger:       logger,
		availability: availability,
	}, nil
}

// MCP returns the process-wide MCP manager, or nil when no server is enabled.
func (c *chatTools) MCP() *mcpclient.Manager {
	if c == nil {
		return nil
	}
	return c.mcp
}

// Availability returns a copy of the probed tool availability for skill
// condition filtering.
func (c *chatTools) Availability() skillstore.Availability {
	return skillstore.Availability{
		Tools:    cloneBoolMap(c.availability.Tools),
		Toolsets: cloneBoolMap(c.availability.Toolsets),
	}
}

// RegisterSkills adds the skills tools backed by manager.
func (c *chatTools) RegisterSkills(manager *skillstore.Manager) error {
	if err := skilltools.Register(c.registry, skilltools.Options{Manager: manager}); err != nil {
		return model.WrapError(model.CodeInternal, "app.tools.skills", err)
	}
	return nil
}

// Freeze returns the final immutable tool snapshot advertised to the model.
func (c *chatTools) Freeze(ctx context.Context) (*tool.Set, error) {
	set, err := c.registry.Freeze(ctx, "cli")
	if err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.tools", err)
	}
	return set, nil
}

// Close stops MCP servers, kills background processes, then removes the
// execution environment (including a Docker container). Processes must stop
// before container removal so their final output can still be collected.
func (c *chatTools) Close() {
	if c == nil {
		return
	}
	if c.mcp != nil && c.ownsMCP {
		c.mcp.Close()
	}
	if c.processes != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = c.processes.Close(ctx)
		cancel()
	}
	if c.environment != nil {
		if err := c.environment.Close(); err != nil && c.logger != nil {
			c.logger.Warn("close execution environment",
				observability.Component("app.tools"),
				observability.Err(err))
		}
	}
}

func cloneBoolMap(source map[string]bool) map[string]bool {
	if source == nil {
		return nil
	}
	cloned := make(map[string]bool, len(source))
	for key, value := range source {
		cloned[key] = value
	}
	return cloned
}
