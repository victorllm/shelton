package app

import (
	"context"
	"log/slog"
	"shelton/internal/app/cronrt"
	"shelton/internal/approval"
	"shelton/internal/cron"
	"shelton/internal/model"
	"time"

	"shelton/internal/agent"
	"shelton/internal/app/agentops"
	"shelton/internal/config"
	mcpclient "shelton/internal/mcp"
	memorystore "shelton/internal/memory"
	"shelton/internal/provider"
	skillstore "shelton/internal/skill"
	"shelton/internal/store/sqlite"
	"shelton/internal/subagent"
	"shelton/internal/tool"
)

func setupSubagentDelegation(cfg *config.Config, paths config.Paths, store *sqlite.Store,
	router *provider.Router, memories *memorystore.Manager, skills *skillstore.Manager,
	logger *slog.Logger, registry *tool.Registry, mcpManager *mcpclient.Manager,
	audit *auditSink, budgetCounters *agent.BudgetCounters, metrics *metricsHistograms) (*subagent.Manager, error) {
	return agentops.SetupSubagentDelegation(cfg, paths, store, router, memories, skills, logger,
		registry, mcpManager, audit, budgetCounters, metrics)
}

type subagentNoticeDeliverer = agentops.NoticeDeliverer

func newSubagentNoticeDeliverer(store *sqlite.Store, logger *slog.Logger) (*subagentNoticeDeliverer, error) {
	return agentops.NewNoticeDeliverer(store, logger)
}

const (
	subagentToolCleanupTimeout = 5 * time.Second
	subagentInternalChannel    = "subagent"
	subagentInternalExternalID = "subagent"
)

type subagentExecutor = agentops.SubagentExecutor

func inheritedSubagentTools(inherited []string) []string {
	return agentops.InheritedSubagentTools(inherited)
}

func childPrompt(request subagent.ExecutorRequest) string { return agentops.ChildPrompt(request) }

type cronExecutor = cronrt.Executor

func newCronService(store *sqlite.Store) (*cron.Service, error) {
	return cronrt.NewService(store)
}

func newCronApprovalBroker(cfg *config.Config, logger *slog.Logger, audit approval.AuditSink) (*approval.Broker, error) {
	return agentops.NewCronApprovalBroker(cfg, logger, audit)
}

func startCron(ctx context.Context, runtime *Runtime, deliverer cron.Deliverer) (*cron.Engine, error) {
	if runtime == nil {
		return nil, model.NewError(model.CodeInvalidInput, "app.cron", "runtime is nil")
	}
	cfg := runtime.Config()
	if cfg == nil || !cfg.Cron.Enabled {
		return nil, nil
	}
	executor := &cronrt.Executor{
		Cfg: cfg, Paths: runtime.Paths(), Store: runtime.store, Router: runtime.router,
		Skills: runtime.skills, Approvals: runtime.cronApprovals, MCP: runtime.mcp,
		Logger: runtime.Logger(), Audit: runtime.audit,
		BudgetCounters: runtime.budgetCounters, Metrics: runtime.metrics,
	}
	engine, err := cron.NewEngine(cron.EngineOptions{
		Store: runtime.store, Executor: executor, Deliverer: deliverer,
		Logger: runtime.Logger(), MaxParallel: cfg.Cron.MaxParallelJobs,
		Timeout: time.Duration(cfg.Cron.DefaultTimeoutSeconds) * time.Second,
		Grace:   time.Duration(cfg.Cron.CatchUpGraceSeconds) * time.Second,
	})
	if err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.cron", err)
	}
	if err := engine.Start(ctx); err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.cron.start", err)
	}
	return engine, nil
}

func stopCron(engine *cron.Engine) error {
	if engine == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return engine.Stop(ctx)
}

func newCronInternalDeliverer(runtime *Runtime) (*cronrt.InternalDeliverer, error) {
	if runtime == nil {
		return nil, model.NewError(model.CodeInternal, "app.cron_control_plane", "runtime is nil")
	}
	return cronrt.NewInternalDeliverer(runtime.store, runtime.Logger())
}

func recoverCronDeliveries(ctx context.Context, runtime *Runtime, deliverer cron.RunDeliverer) error {
	if runtime == nil {
		return model.NewError(model.CodeInternal, "app.cron_recovery", "runtime is nil")
	}
	return cronrt.RecoverCronDeliveries(ctx, runtime.store, runtime.Logger(), deliverer)
}

type CronCLIOptions = cronrt.CronCLIOptions

func CronCLI(ctx context.Context, options CronCLIOptions, fn func(context.Context, *cron.Service) error) error {
	return cronrt.CronCLI(ctx, options, fn)
}
