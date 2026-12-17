package agentops

import (
	"context"
	"errors"
	"fmt"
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
	"shelton/internal/policy"
	"shelton/internal/security"
	skillstore "shelton/internal/skill"
	"shelton/internal/tool"
	cronjobtools "shelton/internal/tool/builtin/cronjob"
	filetools "shelton/internal/tool/builtin/file"
	memorytools "shelton/internal/tool/builtin/memory"
	processtools "shelton/internal/tool/builtin/process"
	sessionsearch "shelton/internal/tool/builtin/sessionsearch"
	skilltools "shelton/internal/tool/builtin/skills"
	terminaltools "shelton/internal/tool/builtin/terminal"
	webtools "shelton/internal/tool/builtin/web"
	"shelton/internal/websearch"
)

// chatTools owns the tool registry and the host resources it needs. The
// composition root registers the non-skill tools first, freezes a probe to
// derive skill availability, then registers the skills tools and freezes the
// final snapshot the agent advertises.
type ChatTools struct {
	registry     *tool.Registry
	processes    *processtools.Manager
	environment  env.Environment
	mcp          *mcpclient.Manager
	ownsMCP      bool
	netGuard     *security.NetGuard
	logger       *slog.Logger
	availability skillstore.Availability
}

// chatToolsConfig selects the workspace and MCP ownership for one tool stack.
// Every workspace gets its own execution environment, checkpoint manager,
// process manager and registry. MCP servers are process-wide: secondary
// stacks reuse the manager the composition root started instead of launching
// a second set of servers.
type ChatToolsConfig struct {
	Workspace string
	// SharedMCP marks MCP as the process-wide manager. A nil manager with
	// SharedMCP true means the runtime has no MCP servers configured.
	SharedMCP bool
	MCP       *mcpclient.Manager
	// Headless marks a stack without any interactive approval frontend.
	Headless bool
	// ConfigRevision binds policy decisions to the immutable config snapshot.
	ConfigRevision uint64
	// PolicyMetrics receives bounded decision and mismatch counters.
	PolicyMetrics policy.Metrics
	// PolicyAudit receives one canonical policy.decision audit record per call.
	PolicyAudit policy.DecisionSink
}

// newChatTools builds the configured execution environment for one workspace
// and registers every built-in tool except the skills tools. Dangerous
// terminal commands use the optional interactive approval broker; without one
// they fail closed. A container backend skips host-only approval prompts but
// still enforces the hard blacklist. A nil cronManager omits the cronjob tool.
// PolicyBackend maps a configured execution environment to the policy
// capability descriptor. Container isolation substitutes for host approval;
// SSH keeps host approvals.
func PolicyBackend(cfg *config.Config, containerBackend bool) policy.BackendCapabilities {
	if containerBackend {
		return policy.ContainerBackend()
	}
	if cfg != nil && strings.EqualFold(strings.TrimSpace(cfg.Terminal.Backend), "ssh") {
		return policy.SSHBackend()
	}
	return policy.HostBackend()
}

func NewChatTools(ctx context.Context, cfg *config.Config, paths config.Paths, memories *memorystore.Manager,
	approvals *approval.Service, cronManager cronjobtools.Manager, searcher sessionsearch.Searcher,
	profileEnv map[string]string, version string, logger *slog.Logger,
	toolsConfig ChatToolsConfig) (*ChatTools, error) {
	if strings.TrimSpace(toolsConfig.Workspace) == "" {
		return nil, model.NewError(model.CodeInvalidInput, "app.tools", "workspace is empty")
	}
	workspace, err := filepath.Abs(strings.TrimSpace(toolsConfig.Workspace))
	if err != nil {
		return nil, model.WrapErrorf(model.CodeInvalidInput, "app.tools", err,
			"workspace %q", toolsConfig.Workspace)
	}
	environment, containerBackend, err := NewExecutionEnvironment(ctx, cfg, paths, workspace)
	if err != nil {
		return nil, err
	}
	checkpoints, err := NewCheckpointManager(cfg, paths, workspace, logger)
	if err != nil {
		_ = environment.Close()
		return nil, err
	}
	processes := processtools.NewManager(processtools.ManagerOptions{RequireOwner: true})
	var mcpManager *mcpclient.Manager
	var netGuard *security.NetGuard
	ownsMCP := !toolsConfig.SharedMCP
	ok := false
	defer func() {
		if ok {
			return
		}
		if mcpManager != nil && ownsMCP {
			mcpManager.Close()
		}
		if netGuard != nil {
			netGuard.Close()
		}
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = processes.Close(closeCtx)
		_ = environment.Close()
	}()
	backend := PolicyBackend(cfg, containerBackend)
	resolver := newPolicyPathResolver(cfg, paths, workspace, backend)
	registry := tool.NewRegistry(tool.Options{
		ArtifactsDir:   paths.ArtifactsDir(),
		Logger:         logger,
		Policy:         NewPolicyAuthorizer(cfg, paths, workspace, backend, approvals, resolver, toolsConfig.PolicyAudit, toolsConfig.PolicyMetrics, toolsConfig.PolicyMetrics, logger),
		PolicyMetrics:  toolsConfig.PolicyMetrics,
		Backend:        backend,
		Workspace:      workspace,
		Headless:       toolsConfig.Headless,
		ConfigRevision: toolsConfig.ConfigRevision,
	})

	timeout := time.Duration(cfg.Terminal.TimeoutSeconds) * time.Second
	if err := terminaltools.Register(registry, terminaltools.Options{
		Environment:      environment,
		Processes:        processes,
		DefaultTimeout:   timeout,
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
	if memories != nil {
		if err := memorytools.Register(registry, memorytools.Options{Manager: memories}); err != nil {
			return nil, model.WrapError(model.CodeInternal, "app.tools", err)
		}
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
	if toolsConfig.SharedMCP {
		mcpManager = toolsConfig.MCP
	} else {
		mcpManager, err = SetupMCP(ctx, cfg, profileEnv, version, logger)
		if err != nil {
			return nil, err
		}
	}
	if mcpManager != nil {
		if _, err := mcpManager.RegisterTools(registry); err != nil {
			return nil, model.WrapError(model.CodeInternal, "app.tools.mcp", err)
		}
	}
	if cfg.Web.Enabled {
		userAgent := "Shelton/1.5"
		if trimmed := strings.TrimSpace(version); trimmed != "" {
			userAgent = "Shelton/" + trimmed
		}
		netGuard, err = security.NewNetGuard(security.NetGuardConfig{
			Timeout:        time.Duration(cfg.Web.TimeoutSeconds) * time.Second,
			MaxBytes:       cfg.Web.MaxBytes,
			AllowedDomains: cfg.Web.AllowedDomains,
			DeniedDomains:  cfg.Web.DeniedDomains,
			UserAgent:      userAgent,
		})
		if err != nil {
			return nil, model.WrapError(model.CodeInvalidInput, "app.tools.web", err)
		}
		if err := webtools.Register(registry, webtools.Options{
			Fetcher:  netGuard,
			MaxChars: cfg.Web.MaxChars,
		}); err != nil {
			return nil, model.WrapError(model.CodeInternal, "app.tools.web", err)
		}
		provider := strings.TrimSpace(cfg.Web.Search.Provider)
		if provider != "" {
			apiKey := ""
			envName := strings.TrimSpace(cfg.Web.Search.APIKeyEnv)
			if envName != "" {
				apiKey = strings.TrimSpace(profileEnv[envName])
			}
			if strings.EqualFold(provider, string(websearch.ProviderBrave)) && apiKey == "" {
				return nil, model.NewError(model.CodeInvalidInput, "app.tools.web",
					fmt.Sprintf("web.search.api_key_env %s is not set", envName))
			}
			searcher, searchErr := websearch.New(websearch.Options{
				Provider:   provider,
				BaseURL:    cfg.Web.Search.BaseURL,
				APIKey:     apiKey,
				Timeout:    time.Duration(cfg.Web.Search.TimeoutSeconds) * time.Second,
				MaxResults: cfg.Web.Search.MaxResults,
				UserAgent:  userAgent,
			})
			if searchErr != nil {
				return nil, model.WrapError(model.CodeInvalidInput, "app.tools.web.search", searchErr)
			}
			if err := webtools.RegisterSearch(registry, webtools.SearchOptions{
				Searcher:   searcher,
				MaxResults: cfg.Web.Search.MaxResults,
			}); err != nil {
				return nil, model.WrapError(model.CodeInternal, "app.tools.web.search", err)
			}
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
	return &ChatTools{
		registry:     registry,
		processes:    processes,
		environment:  environment,
		mcp:          mcpManager,
		ownsMCP:      ownsMCP,
		netGuard:     netGuard,
		logger:       logger,
		availability: availability,
	}, nil
}

// MCP returns the process-wide MCP manager, or nil when no server is enabled.
func (c *ChatTools) MCP() *mcpclient.Manager {
	if c == nil {
		return nil
	}
	return c.mcp
}

// Availability returns a copy of the probed tool availability for skill
// condition filtering.
func (c *ChatTools) Availability() skillstore.Availability {
	return skillstore.Availability{
		Tools:    cloneBoolMap(c.availability.Tools),
		Toolsets: cloneBoolMap(c.availability.Toolsets),
	}
}

// RegisterSkills adds the skills tools backed by manager.
func (c *ChatTools) RegisterSkills(manager *skillstore.Manager) error {
	if err := skilltools.Register(c.registry, skilltools.Options{Manager: manager}); err != nil {
		return model.WrapError(model.CodeInternal, "app.tools.skills", err)
	}
	return nil
}

// Freeze returns the final immutable tool snapshot advertised to the model.
func (c *ChatTools) Freeze(ctx context.Context) (*tool.Set, error) {
	set, err := c.registry.Freeze(ctx, "cli")
	if err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.tools", err)
	}
	return set, nil
}

// CloseSessionProcesses terminates only the background processes owned by the
// listed session ids. The default workspace stack is shared by many sessions,
// so closing one session must never kill another session's jobs.
func (c *ChatTools) CloseSessionProcesses(ctx context.Context, sessionIDs []string) error {
	if c == nil || c.processes == nil {
		return nil
	}
	var errs []error
	for _, sessionID := range sessionIDs {
		if err := c.processes.CloseSession(ctx, sessionID); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Close stops MCP servers, kills background processes, then removes the
// execution environment (including a Docker container). Processes must stop
// before container removal so their final output can still be collected.
func (c *ChatTools) Close() {
	if c == nil {
		return
	}
	if c.mcp != nil && c.ownsMCP {
		c.mcp.Close()
	}
	if c.netGuard != nil {
		c.netGuard.Close()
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
	return CloneBoolMap(source)
}

// Registry exposes the frozen-capable registry for composition wiring.
func (c *ChatTools) Registry() *tool.Registry {
	if c == nil {
		return nil
	}
	return c.registry
}
