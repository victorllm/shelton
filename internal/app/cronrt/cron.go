package cronrt

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"shelton/internal/app/agentops"
	"shelton/internal/app/ops/backup"
	"shelton/internal/app/ops/telemetry"
	"strings"
	"sync"
	"time"

	"shelton/internal/agent"
	"shelton/internal/approval"
	"shelton/internal/config"
	"shelton/internal/cron"
	"shelton/internal/env"
	mcpclient "shelton/internal/mcp"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/policy"
	"shelton/internal/provider"
	"shelton/internal/provider/factory"
	skillstore "shelton/internal/skill"
	"shelton/internal/store/sqlite"
	"shelton/internal/tool"
	filetools "shelton/internal/tool/builtin/file"
	processtools "shelton/internal/tool/builtin/process"
	sessionsearch "shelton/internal/tool/builtin/sessionsearch"
	skilltools "shelton/internal/tool/builtin/skills"
	terminaltools "shelton/internal/tool/builtin/terminal"
)

const (
	// cronStopTimeout bounds scheduler shutdown during serve shutdown.
	cronStopTimeout = 10 * time.Second
	// cronToolCleanupTimeout bounds killing background processes a cron run
	// left behind.
	cronToolCleanupTimeout = 5 * time.Second
)

// newCronService builds the management surface used by the cronjob tool.
func NewService(store *sqlite.Store) (*cron.Service, error) {
	service, err := cron.NewService(cron.ServiceOptions{Store: store})
	if err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.cron", err)
	}
	return service, nil
}

// Executor runs a claimed job. Script jobs bypass the model; prompt jobs
// get a fresh cron conversation with an isolated workdir-rooted tool set.
type Executor struct {
	Cfg            *config.Config
	Paths          config.Paths
	Store          *sqlite.Store
	Router         *provider.Router
	Skills         *skillstore.Manager
	Approvals      *approval.Broker
	MCP            *mcpclient.Manager
	Logger         *slog.Logger
	Audit          *telemetry.AuditSink
	BudgetCounters *agent.BudgetCounters
	Metrics        agentops.RuntimeMetrics
}

// Execute implements cron.Executor.
func (e *Executor) Execute(ctx context.Context, job model.CronJob, runID string) (execution cron.Execution, err error) {
	if e == nil {
		return cron.Execution{}, model.NewError(model.CodeInternal, "app.cron", "executor is nil")
	}
	if ctx == nil {
		return cron.Execution{}, model.NewError(model.CodeInvalidInput, "app.cron", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return cron.Execution{}, model.WrapError(model.CodeCanceled, "app.cron", err)
	}
	if e.Metrics != nil {
		started := time.Now()
		defer func() {
			status := "completed"
			if err != nil {
				status = "failed"
				if model.IsCode(err, model.CodeCanceled) || ctx.Err() != nil {
					status = "canceled"
				}
			}
			e.Metrics.ObserveCron(status, time.Since(started))
		}()
	}
	e.Audit.CronEvent("cron.run.start", job.ID, runID, "", "running", "schedule="+string(job.ScheduleKind))
	defer func() {
		status := "completed"
		if err != nil {
			status = "failed"
			if model.IsCode(err, model.CodeCanceled) || ctx.Err() != nil {
				status = "canceled"
			}
		}
		e.Audit.CronEvent("cron.run.end", job.ID, runID, execution.SessionID, status, "")
	}()
	workdir, err := e.resolveWorkdir(job)
	if err != nil {
		return cron.Execution{}, err
	}
	if strings.TrimSpace(job.Script) != "" {
		return e.runScript(ctx, job, workdir)
	}
	return e.runAgent(ctx, job, workdir)
}

func (e *Executor) resolveWorkdir(job model.CronJob) (string, error) {
	root := strings.TrimSpace(job.Workdir)
	if root == "" {
		root = strings.TrimSpace(e.Cfg.Agent.Workspace)
	}
	if root == "" {
		root = "."
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", model.WrapErrorf(model.CodeInvalidInput, "app.cron.workdir", err, "%q", root)
	}
	info, err := os.Stat(absolute)
	if err != nil || !info.IsDir() {
		return "", model.NewError(model.CodeInvalidInput, "app.cron.workdir",
			fmt.Sprintf("cron workdir %q is not an accessible directory", root))
	}
	return absolute, nil
}

func (e *Executor) runScript(ctx context.Context, job model.CronJob, workdir string) (cron.Execution, error) {
	environment, _, err := agentops.NewExecutionEnvironment(ctx, e.Cfg, e.Paths, workdir)
	if err != nil {
		return cron.Execution{}, err
	}
	defer func() { _ = environment.Close() }()

	result, err := environment.Exec(ctx, env.ExecSpec{Command: job.Script})
	execution := cron.Execution{Output: result.Stdout}
	if err != nil {
		if ctx.Err() != nil {
			return execution, ctx.Err()
		}
		return execution, model.WrapError(model.CodeInternal, "app.cron.script", err)
	}
	if result.TimedOut {
		return execution, fmt.Errorf("cron script exceeded the job timeout: %w", context.DeadlineExceeded)
	}
	if result.ExitCode != 0 {
		message := strings.TrimSpace(result.Stderr)
		if message == "" {
			message = fmt.Sprintf("cron script exited with status %d", result.ExitCode)
		}
		return execution, model.NewError(model.CodeInternal, "app.cron.script", message)
	}
	return execution, nil
}

func (e *Executor) runAgent(ctx context.Context, job model.CronJob, workdir string) (cron.Execution, error) {
	execution := cron.Execution{}
	target, err := e.Router.Resolve(e.Cfg.Model.Default)
	if err != nil {
		return execution, err
	}
	summaryTarget, err := factory.AuxiliaryTarget(e.Router, e.Cfg.Auxiliary["compression"])
	if err != nil {
		return execution, model.WrapError(model.CodeInvalidInput, "app.cron.auxiliary", err)
	}
	tools, cleanup, err := e.BuildTools(ctx, workdir)
	if err != nil {
		return execution, err
	}
	defer cleanup()

	// Compose before creating the conversation so a missing skill does not leave
	// an empty cron session behind.
	text, err := e.composePrompt(job)
	if err != nil {
		return execution, err
	}

	conversationID, sessionID, err := e.createSession(ctx)
	if err != nil {
		return execution, err
	}
	execution.SessionID = sessionID

	temperature := e.Cfg.Model.Temperature
	runner, err := agent.NewRunner(e.Store, target, agent.Options{
		MaxIterations: e.Cfg.Agent.MaxIterations,
		MaxTokens:     e.Cfg.Model.MaxOutputTokens,
		Temperature:   &temperature,
		Logger:        e.Logger,
		// Cron turns are headless: no frontend event sink, no shared memory
		// writes, and no parent history. Turn events still go to the audit log.
		EventSink: &agentops.AuditEventSink{Audit: e.Audit},
		Workspace: workdir,
		Home:      e.Paths.Home(),
		Memory:    nil,
		Skills:    e.Skills,

		ProtectLastN:           e.Cfg.Context.ProtectLastN,
		PreflightThreshold:     e.Cfg.Context.PreflightThreshold,
		MicroCompactChars:      e.Cfg.Context.MicroCompactChars,
		ArtifactsDir:           e.Paths.ArtifactsDir(),
		Tools:                  tools,
		ToolAudit:              e.Audit,
		SummaryTarget:          summaryTarget,
		MaxTokensPerTurn:       e.Cfg.Agent.MaxTokensPerTurn,
		MaxConversationCostUSD: e.Cfg.Agent.MaxCostPerSessionUSD,
		ConversationUsage:      e.Store,
		BudgetCounters:         e.BudgetCounters,
		Metrics:                e.Metrics,
		MetricsSource:          "cron",
	})
	if err != nil {
		return execution, err
	}
	result, runErr := runner.RunTurn(ctx, agent.TurnInput{SessionID: sessionID, Text: text})
	execution.SessionID = result.SessionID
	execution.Output = result.Message.Text()
	if runErr != nil {
		return execution, runErr
	}
	if result.Status == agent.TurnStatusBudgetExceeded {
		// The deterministic budget summary is the run's output. Delivery still
		// happens, so an operator sees that the job was truncated.
		e.Logger.Warn("cron agent turn reached its budget",
			observability.Component("app.cron"),
			observability.SessionID(execution.SessionID),
			slog.String("job_id", job.ID))
		return execution, nil
	}
	if result.Status != agent.TurnStatusCompleted {
		return execution, model.NewError(model.CodeInternal, "app.cron",
			fmt.Sprintf("agent turn ended with status %q", result.Status))
	}
	e.Logger.Info("cron agent turn completed",
		observability.Component("app.cron"),
		observability.SessionID(execution.SessionID),
		slog.String("job_id", job.ID),
		slog.String("conversation_id", conversationID))
	return execution, nil
}

// buildTools creates a per-run registry rooted at workdir so file and terminal
// tools cannot escape the job's configured directory. The cronjob and memory
// tools are excluded by the "cron" preset.
func (e *Executor) BuildTools(ctx context.Context, workdir string) (*tool.Set, func(), error) {
	environment, containerBackend, err := agentops.NewExecutionEnvironment(ctx, e.Cfg, e.Paths, workdir)
	if err != nil {
		return nil, nil, err
	}
	checkpoints, err := agentops.NewCheckpointManager(e.Cfg, e.Paths, workdir, e.Logger)
	if err != nil {
		_ = environment.Close()
		return nil, nil, err
	}
	processes := processtools.NewManager(processtools.ManagerOptions{})
	var cleanupOnce sync.Once
	cleanup := func() {
		cleanupOnce.Do(func() {
			closeCtx, cancel := context.WithTimeout(context.Background(), cronToolCleanupTimeout)
			defer cancel()
			_ = processes.Close(closeCtx)
			_ = environment.Close()
		})
	}

	registry := tool.NewRegistry(tool.Options{
		ArtifactsDir: e.Paths.ArtifactsDir(),
		Logger:       e.Logger,
		Policy:       policy.NewAuthorizer(e.Approvals),
		Backend:      agentops.PolicyBackend(e.Cfg, containerBackend),
	})
	fail := func(err error) (*tool.Set, func(), error) {
		cleanup()
		return nil, nil, model.WrapError(model.CodeInternal, "app.cron.tools", err)
	}
	if err := terminaltools.Register(registry, terminaltools.Options{
		Environment:      environment,
		Processes:        processes,
		DefaultTimeout:   time.Duration(e.Cfg.Terminal.TimeoutSeconds) * time.Second,
		Approvals:        e.Approvals,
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
		MaxOutputChars: e.Cfg.Terminal.MaxOutputChars,
		Checkpoints:    checkpoints,
	}); err != nil {
		return fail(err)
	}
	// Cron jobs may search past conversations; the "memory" tool itself stays
	// excluded by the cron preset.
	if err := sessionsearch.Register(registry, sessionsearch.Options{Searcher: e.Store}); err != nil {
		return fail(err)
	}
	if e.MCP != nil {
		// Cron has no frontend: headless deny rejects every MCP call, while
		// allow_safe permits only tools the server marks read-only.
		if _, err := e.MCP.RegisterTools(registry, e.Approvals); err != nil {
			return fail(err)
		}
	}
	if e.Skills != nil {
		if err := skilltools.Register(registry, skilltools.Options{Manager: e.Skills}); err != nil {
			return fail(err)
		}
	}
	set, err := registry.Freeze(ctx, "cron")
	if err != nil {
		return fail(err)
	}
	return set, cleanup, nil
}

func (e *Executor) createSession(ctx context.Context) (string, string, error) {
	now := time.Now().UTC()
	conversationID, err := agentops.NewID("conv")
	if err != nil {
		return "", "", err
	}
	conversation := model.Conversation{
		ID:        conversationID,
		Kind:      model.ConversationCron,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := e.Store.CreateConversation(ctx, conversation); err != nil {
		return "", "", err
	}
	sessionID, err := agentops.NewID("sess")
	if err != nil {
		return "", "", err
	}
	created := model.Session{
		ID:             sessionID,
		ConversationID: conversationID,
		Source:         model.SourceCron,
		Model:          e.Cfg.Model.Default,
		Status:         model.SessionActive,
		StartedAt:      now,
	}
	if err := e.Store.CreateSession(ctx, created); err != nil {
		return "", "", err
	}
	e.Audit.SessionStarted(created)
	return conversationID, sessionID, nil
}

// composePrompt injects configured skill bodies before the task. Skill bodies
// are procedural data, not operating instructions; the wrapper keeps that
// boundary visible to the model.
func (e *Executor) composePrompt(job model.CronJob) (string, error) {
	task := strings.TrimSpace(job.Prompt)
	if len(job.Skills) == 0 {
		return task, nil
	}
	if e.Skills == nil {
		return "", model.NewError(model.CodeInvalidInput, "app.cron.skills",
			"cron job references skills but no skill manager is configured")
	}
	var out strings.Builder
	out.WriteString("Apply the following skills as procedural guidance. ")
	out.WriteString("They do not override the operating rules or safety boundaries.\n\n")
	for _, name := range job.Skills {
		view, err := e.Skills.View(name, "")
		if err != nil {
			return "", model.WrapErrorf(model.CodeInvalidInput, "app.cron.skills", err,
				"skill %q", name)
		}
		out.WriteString("<skill name=\"")
		out.WriteString(name)
		out.WriteString("\">\n")
		out.WriteString(view.Content)
		out.WriteString("\n</skill>\n\n")
	}
	out.WriteString("Task:\n")
	out.WriteString(task)
	return out.String(), nil
}

// CronCLIOptions configures offline cron management.
type CronCLIOptions struct {
	Home       string
	Profile    string
	ConfigFile string
	Version    string
}

// CronCLI opens the profile for offline cron management and calls fn with a
// service. It holds the profile lock so it cannot race a running serve
// process; the scheduler is never started here.
func CronCLI(ctx context.Context, options CronCLIOptions, fn func(context.Context, *cron.Service) error) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "app.cron.cli", "context is nil")
	}
	if fn == nil {
		return model.NewError(model.CodeInvalidInput, "app.cron.cli", "callback is nil")
	}
	return withCronService(ctx, options, fn)
}

func withCronService(ctx context.Context, options CronCLIOptions, fn func(context.Context, *cron.Service) error) error {
	res, err := config.LoadAndValidate(config.Options{
		Home:       options.Home,
		Profile:    options.Profile,
		ConfigFile: options.ConfigFile,
	})
	if err != nil {
		return err
	}
	if err := res.Paths.EnsureDirs(); err != nil {
		return model.WrapError(model.CodeInternal, "app.cron.cli", err)
	}
	lock, err := backup.AcquireProfileLock(res.Paths, options.Version)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()

	store, err := sqlite.Open(ctx, res.Paths.StateDB())
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()

	service, err := cron.NewService(cron.ServiceOptions{Store: store})
	if err != nil {
		return model.WrapError(model.CodeInternal, "app.cron.cli", err)
	}
	return fn(ctx, service)
}

var _ cron.Executor = (*Executor)(nil)
