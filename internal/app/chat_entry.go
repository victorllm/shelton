package app

import (
	"shelton/internal/app/localplane"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"shelton/internal/app/agentops"
	"shelton/internal/app/chatrt"
	"shelton/internal/app/ops"
	"strings"
	"time"

	"shelton/internal/agent"
	agentevent "shelton/internal/agent/event"
	"shelton/internal/app/sessiontitles"
	"shelton/internal/approval"
	"shelton/internal/command"
	"shelton/internal/config"
	"shelton/internal/curator"
	memorystore "shelton/internal/memory"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/provider/factory"
	skillstore "shelton/internal/skill"
	"shelton/internal/store/sqlite"
)

const (
	// maxLineBytes bounds one interactive input line.
	maxLineBytes = 1 << 20
	// maxOneShotBytes bounds piped input in -q mode.
	maxOneShotBytes = 1 << 20
)

// ChatOptions configures a standalone chat process.
type ChatOptions struct {
	// Home, Profile and ConfigFile follow the same precedence as
	// config.LoadAndValidate.
	Home       string
	Profile    string
	ConfigFile string
	// Resume opens an existing session instead of creating one.
	Resume string
	// OneShot reads all input as one user turn and exits.
	OneShot bool
	// Images and Files are attachment paths imported before the first turn.
	Images []string
	Files  []string
	// Version is recorded in the runtime lock for diagnostics.
	Version string
	// In, Out and Err default to the process standard streams.
	In  io.Reader
	Out io.Writer
	Err io.Writer

	// forceTTY treats the input as a terminal, enabling the asynchronous
	// interrupt/queue REPL. Tests use it with a pipe-backed reader.
	forceTTY bool
}

// ChatResult is the outcome of a standalone chat process.
type ChatResult = chatrt.Result

// chatStore is the persistence subset the CLI needs on top of the agent
// history interface.
type chatStore interface {
	agent.Store
	CreateConversation(ctx context.Context, conversation model.Conversation) error
	CreateSession(ctx context.Context, session model.Session) error
	GetSession(ctx context.Context, id string) (model.Session, error)
	ActiveSession(ctx context.Context, conversationID string) (model.Session, error)
	Recover(ctx context.Context, now time.Time) (sqlite.Recovery, error)
	ReactivateSession(ctx context.Context, sessionID string) (model.Session, error)
	MarkTurnRunning(ctx context.Context, turnID, sessionID string) error
	ClearTurnRunning(ctx context.Context, turnID string) error
}

// Chat runs the standalone chat frontend. It holds the profile runtime lock,
// opens the profile database, and serves one CLI session without starting
// gateway, cron or local API components (design.md §2.2).
func Chat(parent context.Context, opts ChatOptions) (ChatResult, error) {
	var result ChatResult
	if parent == nil {
		return result, model.NewError(model.CodeInvalidInput, "app.chat", "context is nil")
	}
	ctx, stop := signal.NotifyContext(parent, os.Interrupt)
	defer stop()
	if err := ctx.Err(); err != nil {
		return result, canceledChatError(ctx, nil)
	}

	in := opts.In
	if in == nil {
		in = os.Stdin
	}
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	errOut := opts.Err
	if errOut == nil {
		errOut = os.Stderr
	}

	interactive := opts.forceTTY || isTerminalInput(in)

	res, err := config.LoadAndValidate(config.Options{
		Home:       opts.Home,
		Profile:    opts.Profile,
		ConfigFile: opts.ConfigFile,
	})
	if err != nil {
		return result, err
	}
	cfg := res.Config
	if strings.TrimSpace(cfg.Model.Default) == "" {
		return result, model.NewError(model.CodeInvalidInput, "app.chat",
			fmt.Sprintf("model.default is not configured in %s; see config.example.yaml", res.ConfigPath))
	}
	if len(cfg.Providers) == 0 {
		return result, model.NewError(model.CodeInvalidInput, "app.chat",
			fmt.Sprintf("no providers are configured in %s; see config.example.yaml", res.ConfigPath))
	}

	if err := res.Paths.EnsureDirs(); err != nil {
		return result, model.WrapError(model.CodeInternal, "app.chat", err)
	}
	attachmentStore, err := newAttachmentStore(cfg, res.Paths)
	if err != nil {
		return result, model.WrapError(model.CodeInternal, "app.chat", err)
	}
	lock, err := acquireProfileLock(res.Paths, opts.Version)
	if err != nil {
		return result, err
	}
	defer func() { _ = lock.Close() }()

	logger, logCloser, err := observability.NewLogger(observability.LoggerOptions{
		Level:  cfg.Logging.Level,
		Format: cfg.Logging.Format,
		File:   cfg.Logging.File,
	})
	if err != nil {
		return result, model.WrapError(model.CodeInternal, "app.chat", err)
	}
	if logCloser != nil {
		defer func() { _ = logCloser.Close() }()
	}

	store, err := sqlite.Open(ctx, res.Paths.StateDB())
	if err != nil {
		return result, err
	}
	defer func() {
		if err := store.Close(); err != nil {
			logger.Warn("close store", observability.Component("app"), observability.Err(err))
		}
	}()

	if pruned, pruneErr := pruneAttachmentRetention(ctx, cfg, store, attachmentStore); pruneErr != nil {
		logger.Warn("attachment retention cleanup failed",
			observability.Component("app.chat"),
			observability.Err(pruneErr))
	} else if pruned.Removed > 0 {
		logger.Info("attachment retention cleanup",
			observability.Component("app.chat"),
			slog.Int("removed", pruned.Removed),
			slog.Int64("bytes", pruned.Bytes))
	}

	recovery, err := store.Recover(ctx, time.Now().UTC())
	if err != nil {
		return result, err
	}
	if len(recovery.InterruptedSessions) > 0 {
		logger.Warn("marked sessions interrupted after an unclean shutdown",
			observability.Component("app.chat"),
			slog.Int("count", len(recovery.InterruptedSessions)))
	}

	router, err := factory.NewRouter(cfg, func(key string) string {
		return res.Env[key]
	})
	if err != nil {
		return result, err
	}
	events := agentevent.NewBus(agentevent.Options{Buffer: 256})
	defer events.Close()

	audit, err := newAuditSink(cfg.Logging.AuditFile, res.Paths, store, logger)
	if err != nil {
		return result, err
	}
	// Standalone chat also owns this profile while it runs, so it performs the
	// same startup retention pass as serve.
	janitor := newRetentionJanitor(retentionJanitorOptions{
		Store:           store,
		Audit:           audit,
		Logger:          logger,
		ArtifactsDir:    res.Paths.ArtifactsDir(),
		ArtifactTTLDays: cfg.Context.ArtifactTTLDays,
		AuditFile:       cfg.Logging.AuditFile,
		AuditKeepDays:   cfg.Logging.AuditRetentionDays,
		CronRunKeepDays: cfg.Cron.RunRetentionDays,
	})
	janitor.start()
	defer janitor.stop()
	approvalSink := &agentops.AuditEventSink{Next: events, Audit: audit}
	approvals, err := newChatApprovalBroker(cfg, approvalSink, audit,
		newFileSessionGrantStore(res.Paths.RunDir()), localplane.AlwaysGrantStoreFor(cfg, res.Paths.RunDir()),
		logger, interactive && !opts.OneShot)
	if err != nil {
		return result, err
	}

	memories, err := memorystore.New(memorystore.Options{
		Dir:         res.Paths.MemoriesDir(),
		MemoryLimit: cfg.Memory.MemoryLimitChars,
		UserLimit:   cfg.Memory.UserLimitChars,
	})
	if err != nil {
		return result, model.WrapError(model.CodeInternal, "app.chat", err)
	}
	// Standalone chat records skill usage for the curator but does not run
	// background reviews; the resident runtime owns idle review scheduling.
	curatorService, err := curator.New(curator.Options{
		Dir:      res.Paths.CuratorDir(),
		Memories: memories,
		Logger:   logger,
	})
	if err != nil {
		return result, model.WrapError(model.CodeInternal, "app.chat.curator", err)
	}
	defer func() {
		flushCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := curatorService.FlushUsage(flushCtx); err != nil {
			logger.Warn("flush curator usage",
				observability.Component("app.chat"),
				observability.Err(err))
		}
	}()

	cronService, err := newCronService(store)
	if err != nil {
		return result, err
	}

	composed, err := agentops.NewChatTools(ctx, cfg, res.Paths, memories, approvals, cronService, store,
		res.Env, opts.Version, logger, agentops.ChatToolsConfig{Workspace: cfg.Agent.Workspace})
	if err != nil {
		return result, err
	}
	defer composed.Close()

	skills, err := skillstore.New(skillstore.Options{
		Dir:              res.Paths.SkillsDir(),
		ExternalDirs:     cfg.Skills.ExternalDirs,
		BundleDir:        res.Paths.SkillBundlesDir(),
		IndexTokenBudget: cfg.Skills.IndexTokenBudget,
		AllowAgentCreate: cfg.Skills.AllowAgentCreate,
		Availability:     composed.Availability(),
		Usage:            curatorService,
	})
	if err != nil {
		return result, model.WrapError(model.CodeInternal, "app.chat", err)
	}
	if err := composed.RegisterSkills(skills); err != nil {
		return result, err
	}
	budgetCounters := &agent.BudgetCounters{}
	subagents, err := setupSubagentDelegation(cfg, res.Paths, store, router, memories, skills,
		logger, composed.Registry(), composed.MCP(), audit, budgetCounters, nil)
	if err != nil {
		return result, err
	}
	if subagents != nil {
		defer func() {
			closeCtx, cancel := context.WithTimeout(context.Background(), subagentToolCleanupTimeout)
			defer cancel()
			if closeErr := subagents.Close(closeCtx); closeErr != nil {
				logger.Warn("close subagent manager",
					observability.Component("app.chat"), observability.Err(closeErr))
			}
		}()
	}
	availableTools, err := composed.Freeze(ctx)
	if err != nil {
		return result, err
	}

	buildRunner := func(modelSpec string) (*agent.Runner, error) {
		target, err := router.Resolve(modelSpec)
		if err != nil {
			return nil, err
		}
		summaryTarget, err := factory.AuxiliaryTarget(router, cfg.Auxiliary["compression"])
		if err != nil {
			return nil, model.WrapError(model.CodeInvalidInput, "app.chat.auxiliary", err)
		}
		temperature := cfg.Model.Temperature
		return agent.NewRunner(store, target, agent.Options{
			MaxIterations: cfg.Agent.MaxIterations,
			MaxTokens:     cfg.Model.MaxOutputTokens,
			Temperature:   &temperature,
			Logger:        logger,
			EventSink:     &agentops.AuditEventSink{Next: &turnStateSink{next: events, store: store, logger: logger}, Audit: audit},
			Workspace:     cfg.Agent.Workspace,
			Home:          res.Paths.Home(),
			Memory:        memories,
			Skills:        skills,
			Notices:       subagents,
			Attachments:   attachmentResolver{store: attachmentStore},

			ProtectLastN:           cfg.Context.ProtectLastN,
			PreflightThreshold:     cfg.Context.PreflightThreshold,
			MicroCompactChars:      cfg.Context.MicroCompactChars,
			ArtifactsDir:           res.Paths.ArtifactsDir(),
			Tools:                  availableTools,
			ToolAudit:              audit,
			SummaryTarget:          summaryTarget,
			MaxTokensPerTurn:       cfg.Agent.MaxTokensPerTurn,
			MaxConversationCostUSD: cfg.Agent.MaxCostPerSessionUSD,
			ConversationUsage:      store,
			BudgetCounters:         budgetCounters,
		})
	}
	runner, err := buildRunner(cfg.Model.Default)
	if err != nil {
		return result, err
	}

	sessionID, resumed, err := resolveChatSession(ctx, store, opts.Resume, cfg.Model.Default)
	if err != nil {
		return result, err
	}
	result.SessionID = sessionID
	conversationID := ""
	if session, sessionErr := store.GetSession(ctx, sessionID); sessionErr == nil {
		conversationID = session.ConversationID
		if !resumed {
			audit.SessionStarted(session)
		}
	}
	titleTarget, err := factory.AuxiliaryTarget(router, cfg.Auxiliary["title"])
	if err != nil {
		return result, model.WrapError(model.CodeInvalidInput, "app.chat.auxiliary", err)
	}
	titles := sessiontitles.New(sessiontitles.Options{
		Store:      store,
		Target:     titleTarget,
		Logger:     logger,
		Budgets:    budgetCounters,
		CostCapUSD: cfg.Agent.MaxCostPerSessionUSD,
	})
	defer titles.Close()
	runtime := chatrt.NewRuntime(chatrt.Options{
		Runner: runner, AttachmentStore: attachmentStore,
		AttachmentMax: effectiveAttachmentMaxPerMessage(cfg),
		AttachmentsOn: cfg.Attachments.Enabled,
		Store:         store, Events: events, Audit: audit,
		Skills: skills, Memories: memories, Subagents: subagents,
		Broker: approvals, Commands: command.Default(), NewRunner: buildRunner,
		Logger: logger, SessionID: sessionID, ConversationID: conversationID,
		Titles: titles, ModelSpec: cfg.Model.Default,
		In: in, Out: out, ErrOut: errOut, ForceTTY: opts.forceTTY,
		QueueMode:         cfg.Agent.InterruptBehavior == "queue",
		MaxTokensPerTurn:  cfg.Agent.MaxTokensPerTurn,
		MaxCostPerSession: cfg.Agent.MaxCostPerSessionUSD,
		Workspace:         cfg.Agent.Workspace,
		HomeDir:           res.Paths.Home(), Profile: res.Paths.Profile,
		LogFile: cfg.Logging.File, RunDoctor: RunDoctor,
	})
	if err := runtime.ConfigureCommandPlane(ops.LimitsFrom(cfg.Gateway.ControlPlane.Limits)); err != nil {
		return result, model.WrapError(model.CodeInternal, "app.chat.control_plane", err)
	}

	if err := runtime.ImportAttachmentPaths(ctx, opts.Images, opts.Files); err != nil {
		return result, err
	}
	if opts.OneShot {
		return runtime.RunOneShot(ctx)
	}

	writeBanner(out, opts.Version, res.Paths.Profile, res.Paths.Home(), cfg.Model.Default, sessionID, resumed)
	return runtime.RunInteractive(ctx)
}

func newChatApprovalBroker(cfg *config.Config, sink approval.EventSink, audit approval.AuditSink, grants approval.SessionGrantStore, always approval.AlwaysGrantStore, logger *slog.Logger, interactive bool) (*approval.Broker, error) {
	mode := approval.Mode(strings.ToLower(strings.TrimSpace(cfg.Approvals.Mode)))
	if mode == "" {
		mode = approval.ModeManual
	}
	if !interactive && mode != approval.ModeOff {
		return nil, nil
	}
	broker, err := approval.New(approval.Options{
		Mode: mode, Timeout: time.Duration(cfg.Approvals.TimeoutSeconds) * time.Second,
		Allowlist: cfg.Approvals.CommandAllowlist, Policy: localplane.ApprovalPolicyRules(cfg),
		SessionGrantStore: grants, AlwaysGrantStore: always, AlwaysGrantTTL: localplane.AlwaysGrantTTL(cfg),
		EventSink: sink, Audit: audit, Logger: logger,
	})
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "app.chat.approval", err)
	}
	return broker, nil
}

func newChatSession(ctx context.Context, store chatrt.Store, modelSpec string) (string, error) {
	return chatrt.NewChatSession(ctx, store, modelSpec)
}
func resolveChatSession(ctx context.Context, store chatrt.Store, resume, modelSpec string) (string, bool, error) {
	return chatrt.ResolveChatSession(ctx, store, resume, modelSpec)
}

const (
	commandSummaryRunes = 400
	statusMemoryEntry   = 200
)

func readLines(ctx context.Context, in io.Reader) <-chan chatrt.LineResult {
	return chatrt.ReadLines(ctx, in)
}
func readLimitedContext(ctx context.Context, r io.Reader, limit int64) ([]byte, error) {
	return chatrt.ReadLimitedContext(ctx, r, limit)
}
func readLimited(r io.Reader, limit int64) ([]byte, error) { return chatrt.ReadLimited(r, limit) }
func canceledChatError(ctx context.Context, err error) error {
	return chatrt.CanceledChatError(ctx, err)
}
func writeBanner(w io.Writer, version, profile, home, modelSpec, sessionID string, resumed bool) {
	chatrt.WriteBanner(w, version, profile, home, modelSpec, sessionID, resumed)
}
func writeAssistant(w io.Writer, message model.Message) { chatrt.WriteAssistant(w, message) }
func writeUsage(w io.Writer, usage model.Usage)         { chatrt.WriteUsage(w, usage) }
func isTerminalInput(r io.Reader) bool                  { return chatrt.IsTerminalInput(r) }

func splitSlashCommand(line string) (name, args string, ok bool) {
	return chatrt.SplitSlashCommand(line)
}

func newID(prefix string) (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", model.WrapError(model.CodeInternal, "app.id", err)
	}
	return prefix + "-" + hex.EncodeToString(raw[:]), nil
}
