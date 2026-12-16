package app

import (
	"context"
	"fmt"
	"log/slog"
	"shelton/internal/app/agentops"
	"strconv"
	"strings"
	"sync"
	"time"

	"shelton/internal/agent"
	"shelton/internal/approval"
	"shelton/internal/config"
	mcpclient "shelton/internal/mcp"
	memorystore "shelton/internal/memory"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/provider"
	"shelton/internal/provider/factory"
	skillstore "shelton/internal/skill"
	"shelton/internal/store/sqlite"
	"shelton/internal/subagent"
	"shelton/internal/tool"
	delegatetools "shelton/internal/tool/builtin/delegate"
	filetools "shelton/internal/tool/builtin/file"
	processtools "shelton/internal/tool/builtin/process"
	sessionsearch "shelton/internal/tool/builtin/sessionsearch"
	skilltools "shelton/internal/tool/builtin/skills"
	terminaltools "shelton/internal/tool/builtin/terminal"
)

const subagentToolCleanupTimeout = 5 * time.Second

// setupSubagentDelegation builds the process-wide child worker pool and
// registers delegate_task. It returns nil when delegation is disabled.
func setupSubagentDelegation(cfg *config.Config, paths config.Paths, store *sqlite.Store,
	router *provider.Router, memories *memorystore.Manager, skills *skillstore.Manager,
	logger *slog.Logger, registry *tool.Registry, mcpManager *mcpclient.Manager,
	audit *auditSink, budgetCounters *agent.BudgetCounters, metrics *metricsHistograms) (*subagent.Manager, error) {
	if cfg == nil || store == nil || router == nil || registry == nil {
		return nil, model.NewError(model.CodeInvalidInput, "app.subagent", "incomplete dependencies")
	}
	if !cfg.Delegation.Enabled {
		return nil, nil
	}
	// Children run in the background with no interactive frontend. They use the
	// same headless approval policy as cron: safe commands and (with
	// allow_safe) the command allowlist are permitted; everything else is
	// denied, and the hard blacklist always wins.
	headless, err := newCronApprovalBroker(cfg, logger, audit)
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "app.subagent.approval", err)
	}
	executor := &subagentExecutor{
		cfg:            cfg,
		paths:          paths,
		store:          store,
		router:         router,
		memories:       memories,
		skills:         skills,
		approvals:      headless,
		mcp:            mcpManager,
		logger:         logger,
		audit:          audit,
		budgetCounters: budgetCounters,
		metrics:        metrics,
	}
	// With the control plane enabled, completion notices are admitted through
	// the durable gateway inbox before they reach the parent session. The
	// deliverer still falls back to the direct path for unbound sessions.
	var notices subagent.NoticeDeliverer
	if cfg.Gateway.ControlPlane.Enabled {
		deliverer, err := newSubagentNoticeDeliverer(store, logger)
		if err != nil {
			return nil, model.WrapError(model.CodeInternal, "app.subagent.control_plane", err)
		}
		notices = deliverer
	}
	manager, err := subagent.NewManager(subagent.Options{
		Store:          store,
		Executor:       executor,
		Logger:         logger,
		Notices:        notices,
		MaxConcurrent:  cfg.Delegation.MaxConcurrentChildren,
		TreeTokenLimit: cfg.Agent.MaxTokensPerTurn,
		TreeCostLimit:  cfg.Agent.MaxCostPerSessionUSD,
	})
	if err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.subagent", err)
	}
	if err := delegatetools.Register(registry, manager); err != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), subagentToolCleanupTimeout)
		defer cancel()
		_ = manager.Close(closeCtx)
		return nil, model.WrapError(model.CodeInternal, "app.subagent", err)
	}
	return manager, nil
}

// subagentExecutor runs one child turn in a fresh conversation. Each child has
// its own local environment, process manager and headless approval broker, so
// child processes die with the child and cannot use the parent's grants.
type rootConversationUsageReader struct {
	store          *sqlite.Store
	conversationID string
}

func (r rootConversationUsageReader) ConversationUsage(ctx context.Context, _ string) (model.Usage, error) {
	return r.store.ConversationUsage(ctx, r.conversationID)
}

type subagentExecutor struct {
	cfg            *config.Config
	paths          config.Paths
	store          *sqlite.Store
	router         *provider.Router
	memories       *memorystore.Manager
	skills         *skillstore.Manager
	approvals      *approval.Broker
	mcp            *mcpclient.Manager
	logger         *slog.Logger
	audit          *auditSink
	budgetCounters *agent.BudgetCounters
	metrics        *metricsHistograms
}

// Execute implements subagent.Executor.
func (e *subagentExecutor) Execute(ctx context.Context, request subagent.ExecutorRequest) (execution subagent.Execution, err error) {
	if e == nil {
		return subagent.Execution{}, model.NewError(model.CodeInternal, "app.subagent", "executor is nil")
	}
	if ctx == nil {
		return subagent.Execution{}, model.NewError(model.CodeInvalidInput, "app.subagent", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return subagent.Execution{}, model.WrapError(model.CodeCanceled, "app.subagent", err)
	}
	modelSpec, err := e.childModel(ctx, request)
	if err != nil {
		return subagent.Execution{}, err
	}
	tools, cleanup, err := e.buildTools(ctx, request.InheritedTools)
	if err != nil {
		return subagent.Execution{}, err
	}
	defer cleanup()

	conversationID, sessionID, err := e.createSession(ctx, request, modelSpec)
	if err != nil {
		return subagent.Execution{}, err
	}
	execution = subagent.Execution{ChildConversationID: conversationID}
	defer func() {
		status := "completed"
		if err != nil {
			status = "failed"
			if model.IsCode(err, model.CodeCanceled) || ctx.Err() != nil {
				status = "canceled"
			}
		}
		e.audit.SubagentEvent("subagent.completed", request.JobID,
			request.ParentConversationID, sessionID, status,
			"task_index="+strconv.Itoa(request.TaskIndex))
	}()

	target, err := e.router.Resolve(modelSpec)
	if err != nil {
		return execution, err
	}
	summaryTarget, err := factory.AuxiliaryTarget(e.router, e.cfg.Auxiliary["compression"])
	if err != nil {
		return execution, model.WrapError(model.CodeInvalidInput, "app.subagent.auxiliary", err)
	}
	temperature := e.cfg.Model.Temperature
	var conversationUsage agent.ConversationUsageReader = e.store
	if rootID := strings.TrimSpace(request.ParentConversationID); rootID != "" {
		conversationUsage = rootConversationUsageReader{store: e.store, conversationID: rootID}
	}
	runner, err := agent.NewRunner(e.store, target, agent.Options{
		MaxIterations: e.cfg.Delegation.MaxIterations,
		MaxTokens:     e.cfg.Model.MaxOutputTokens,
		Temperature:   &temperature,
		Logger:        e.logger,
		// Child turns are headless: no parent event stream. The turn marker is
		// still written so an unclean shutdown marks the child session.
		EventSink:              &auditEventSink{next: &turnStateSink{store: e.store, logger: e.logger}, audit: e.audit},
		Workspace:              e.cfg.Agent.Workspace,
		Home:                   "", // children never load SOUL.md
		Memory:                 e.memories,
		Skills:                 e.skills,
		ProtectLastN:           e.cfg.Context.ProtectLastN,
		PreflightThreshold:     e.cfg.Context.PreflightThreshold,
		MicroCompactChars:      e.cfg.Context.MicroCompactChars,
		ArtifactsDir:           e.paths.ArtifactsDir(),
		Tools:                  tools,
		ToolAudit:              e.audit,
		SummaryTarget:          summaryTarget,
		MaxTokensPerTurn:       e.cfg.Agent.MaxTokensPerTurn,
		MaxConversationCostUSD: e.cfg.Agent.MaxCostPerSessionUSD,
		ConversationUsage:      conversationUsage,
		BudgetCounters:         e.budgetCounters,
		BudgetTree:             request.TreeBudget,
		Metrics:                e.metrics,
		MetricsSource:          "subagent",
	})
	if err != nil {
		return execution, model.WrapError(model.CodeInternal, "app.subagent", err)
	}
	result, runErr := runner.RunTurn(ctx, agent.TurnInput{
		SessionID: sessionID,
		Text:      childPrompt(request),
	})
	if runErr != nil {
		return execution, runErr
	}
	switch result.Status {
	case agent.TurnStatusCompleted:
	case agent.TurnStatusBudgetExceeded:
		// The budget summary is still a usable child result; surface it with a
		// marker instead of discarding the only output.
		summary := strings.TrimSpace(result.Message.Text())
		if summary == "" {
			summary = "budget reached"
		}
		execution.Summary = "[budget reached] " + summary
		e.logger.Info("subagent turn reached its budget",
			observability.Component("app.subagent"),
			observability.SessionID(sessionID),
			slog.String("job_id", request.JobID))
		return execution, nil
	case agent.TurnStatusCanceled:
		return execution, model.NewError(model.CodeCanceled, "app.subagent", "child turn was canceled")
	default:
		return execution, model.NewError(model.CodeInternal, "app.subagent",
			fmt.Sprintf("child turn ended with status %q", result.Status))
	}
	execution.Summary = result.Message.Text()
	return execution, nil
}

func (e *subagentExecutor) childModel(ctx context.Context, request subagent.ExecutorRequest) (string, error) {
	if modelSpec := strings.TrimSpace(e.cfg.Delegation.Model); modelSpec != "" {
		return modelSpec, nil
	}
	if modelSpec := strings.TrimSpace(request.Model); modelSpec != "" {
		return modelSpec, nil
	}
	if sessionID := strings.TrimSpace(request.ParentSessionID); sessionID != "" {
		parent, err := e.store.GetSession(ctx, sessionID)
		if err == nil && strings.TrimSpace(parent.Model) != "" {
			return strings.TrimSpace(parent.Model), nil
		}
	}
	return e.cfg.Model.Default, nil
}

func (e *subagentExecutor) createSession(ctx context.Context, request subagent.ExecutorRequest,
	modelSpec string) (string, string, error) {
	now := time.Now().UTC()
	conversationID, err := newID("conv")
	if err != nil {
		return "", "", err
	}
	if err := e.store.CreateConversation(ctx, model.Conversation{
		ID:        conversationID,
		Kind:      model.ConversationSubagent,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		return "", "", err
	}
	sessionID, err := newID("sess")
	if err != nil {
		return "", "", err
	}
	created := model.Session{
		ID:              sessionID,
		ConversationID:  conversationID,
		ParentSessionID: strings.TrimSpace(request.ParentSessionID),
		Source:          model.SourceSubagent,
		Model:           modelSpec,
		Status:          model.SessionActive,
		StartedAt:       now,
	}
	if err := e.store.CreateSession(ctx, created); err != nil {
		return "", "", err
	}
	e.audit.SessionStarted(created)
	return conversationID, sessionID, nil
}

// buildTools creates the child's isolated execution environment and resolves
// the intersection of the parent's frozen tools and the subagent exclusion
// list. Unknown names are skipped.
func (e *subagentExecutor) buildTools(ctx context.Context, inherited []string) (*tool.Set, func(), error) {
	allowed := inheritedSubagentTools(inherited)
	if len(allowed) == 0 {
		return nil, nil, model.NewError(model.CodeInvalidInput, "app.subagent.tools",
			"no inheritable tools remain for the child agent")
	}
	workspace := strings.TrimSpace(e.cfg.Agent.Workspace)
	if workspace == "" {
		workspace = "."
	}
	environment, containerBackend, err := agentops.NewExecutionEnvironment(ctx, e.cfg, e.paths, workspace)
	if err != nil {
		return nil, nil, err
	}
	checkpoints, err := agentops.NewCheckpointManager(e.cfg, e.paths, workspace, e.logger)
	if err != nil {
		_ = environment.Close()
		return nil, nil, err
	}
	processes := processtools.NewManager(processtools.ManagerOptions{})
	var cleanupOnce sync.Once
	cleanup := func() {
		cleanupOnce.Do(func() {
			closeCtx, cancel := context.WithTimeout(context.Background(), subagentToolCleanupTimeout)
			defer cancel()
			_ = processes.Close(closeCtx)
			_ = environment.Close()
		})
	}

	registry := tool.NewRegistry(tool.Options{
		ArtifactsDir: e.paths.ArtifactsDir(),
		Logger:       e.logger,
	})
	fail := func(err error) (*tool.Set, func(), error) {
		cleanup()
		return nil, nil, model.WrapError(model.CodeInternal, "app.subagent.tools", err)
	}
	if err := terminaltools.Register(registry, terminaltools.Options{
		Environment:    environment,
		Processes:      processes,
		DefaultTimeout: time.Duration(e.cfg.Terminal.TimeoutSeconds) * time.Second,
		// Children are headless; the broker denies anything the allowlist does
		// not cover and can never bypass the hard blacklist. Container children
		// skip host prompts because the container is the boundary.
		Approvals:        e.approvals,
		ContainerBackend: containerBackend,
		Checkpoints:      checkpoints,
	}); err != nil {
		return fail(err)
	}
	if err := processtools.Register(registry, processtools.Options{Processes: processes}); err != nil {
		return fail(err)
	}
	if err := filetools.Register(registry, filetools.Options{
		Environment:    environment,
		MaxOutputChars: e.cfg.Terminal.MaxOutputChars,
		Checkpoints:    checkpoints,
	}); err != nil {
		return fail(err)
	}
	// session_search is read-only and remains available to children; the
	// parent's frozen tool list decides whether it is inherited.
	if err := sessionsearch.Register(registry, sessionsearch.Options{Searcher: e.store}); err != nil {
		return fail(err)
	}
	if e.mcp != nil {
		if _, err := e.mcp.RegisterTools(registry, e.approvals); err != nil {
			return fail(err)
		}
	}
	if e.skills != nil {
		if err := skilltools.Register(registry, skilltools.Options{Manager: e.skills}); err != nil {
			return fail(err)
		}
	}
	set, err := registry.FreezeNames(ctx, allowed)
	if err != nil {
		return fail(err)
	}
	return set, cleanup, nil
}

func inheritedSubagentTools(inherited []string) []string {
	excluded := make(map[string]bool)
	for _, name := range tool.SubagentExcludedTools() {
		excluded[name] = true
	}
	seen := make(map[string]bool, len(inherited))
	out := make([]string, 0, len(inherited))
	for _, raw := range inherited {
		name := strings.TrimSpace(raw)
		if name == "" || excluded[name] || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

func childPrompt(request subagent.ExecutorRequest) string {
	var builder strings.Builder
	builder.WriteString("You are a subagent executing one delegated task. ")
	builder.WriteString("Work autonomously: you cannot ask the parent questions, and the parent cannot see your ")
	builder.WriteString("conversation. Use your tools, then return a concise summary of findings, actions and ")
	builder.WriteString("anything the parent must know.\n\nGoal:\n")
	builder.WriteString(strings.TrimSpace(request.Goal))
	if contextText := strings.TrimSpace(request.Context); contextText != "" {
		builder.WriteString("\n\nContext:\n")
		builder.WriteString(contextText)
	}
	return builder.String()
}

var _ subagent.Executor = (*subagentExecutor)(nil)
