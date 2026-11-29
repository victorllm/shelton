package app

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"shelton/internal/approval"
	"shelton/internal/config"
	"shelton/internal/env/local"
	mcpclient "shelton/internal/mcp"
	memorystore "shelton/internal/memory"
	"shelton/internal/model"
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
	mcp          *mcpclient.Manager
	availability skillstore.Availability
}

// newChatTools builds the local execution environment and registers every
// built-in tool except the skills tools. Dangerous terminal commands use the
// optional interactive approval broker; without one they fail closed. A nil
// cronManager omits the cronjob tool.
func newChatTools(ctx context.Context, cfg *config.Config, paths config.Paths, memories *memorystore.Manager,
	approvals *approval.Broker, cronManager cronjobtools.Manager, searcher sessionsearch.Searcher,
	profileEnv map[string]string, version string, logger *slog.Logger) (*chatTools, error) {
	backend := strings.TrimSpace(cfg.Terminal.Backend)
	if backend != "" && backend != "local" {
		return nil, model.NewError(model.CodeInvalidInput, "app.tools",
			fmt.Sprintf("terminal backend %q is not implemented in this build; use \"local\"", backend))
	}
	workspace, err := filepath.Abs(strings.TrimSpace(cfg.Agent.Workspace))
	if err != nil {
		return nil, model.WrapErrorf(model.CodeInvalidInput, "app.tools", err,
			"agent.workspace %q", cfg.Agent.Workspace)
	}
	environment, err := local.New(local.Options{
		WorkspaceRoot:  workspace,
		EnvWhitelist:   cfg.Terminal.EnvPassthrough,
		MaxOutputBytes: cfg.Terminal.MaxOutputChars,
	})
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "app.tools", err)
	}
	processes := processtools.NewManager(processtools.ManagerOptions{})
	registry := tool.NewRegistry(tool.Options{
		ArtifactsDir: paths.ArtifactsDir(),
		Logger:       logger,
	})

	timeout := time.Duration(cfg.Terminal.TimeoutSeconds) * time.Second
	if err := terminaltools.Register(registry, terminaltools.Options{
		Environment:    environment,
		Processes:      processes,
		DefaultTimeout: timeout,
		Approvals:      approvals,
	}); err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.tools", err)
	}
	if err := processtools.Register(registry, processtools.Options{Processes: processes}); err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.tools", err)
	}
	if err := filetools.Register(registry, filetools.Options{
		Environment:    environment,
		MaxOutputChars: cfg.Terminal.MaxOutputChars,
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
	mcpManager, err := setupMCP(ctx, cfg, profileEnv, version, logger)
	if err != nil {
		_ = processes.Close(context.Background())
		return nil, err
	}
	if mcpManager != nil {
		if _, err := mcpManager.RegisterTools(registry, approvals); err != nil {
			mcpManager.Close()
			_ = processes.Close(context.Background())
			return nil, model.WrapError(model.CodeInternal, "app.tools.mcp", err)
		}
	}

	probe, err := registry.Freeze(ctx, "cli")
	if err != nil {
		if mcpManager != nil {
			mcpManager.Close()
		}
		_ = processes.Close(context.Background())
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

	return &chatTools{
		registry:     registry,
		processes:    processes,
		mcp:          mcpManager,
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

// Close stops MCP servers and kills background processes.
func (c *chatTools) Close() {
	if c == nil {
		return
	}
	if c.mcp != nil {
		c.mcp.Close()
	}
	if c.processes == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = c.processes.Close(ctx)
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
