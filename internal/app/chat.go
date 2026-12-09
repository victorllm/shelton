package app

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"time"

	"shelton/internal/agent"
	agentevent "shelton/internal/agent/event"
	"shelton/internal/approval"
	"shelton/internal/attachment"
	"shelton/internal/command"
	"shelton/internal/config"
	"shelton/internal/curator"
	memorystore "shelton/internal/memory"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/provider/factory"
	"shelton/internal/session"
	skillstore "shelton/internal/skill"
	"shelton/internal/store/sqlite"
	"shelton/internal/subagent"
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
type ChatResult struct {
	// SessionID is the session active when the process exited.
	SessionID string
	// Turns is the number of completed user turns.
	Turns int
}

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
	approvalSink := &auditEventSink{next: events, audit: audit}
	approvals, err := newChatApprovalBroker(cfg, approvalSink, audit,
		newFileSessionGrantStore(res.Paths.RunDir()), alwaysGrantStoreFor(cfg, res.Paths.RunDir()),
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

	composed, err := newChatTools(ctx, cfg, res.Paths, memories, approvals, cronService, store,
		res.Env, opts.Version, logger, chatToolsConfig{workspace: cfg.Agent.Workspace})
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
		logger, composed.registry, composed.MCP(), audit, budgetCounters, nil)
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
			EventSink:     &auditEventSink{next: &turnStateSink{next: events, store: store, logger: logger}, audit: audit},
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
	titles := newTitleGenerator(titleGeneratorOptions{
		Store:      store,
		Target:     titleTarget,
		Logger:     logger,
		Budgets:    budgetCounters,
		CostCapUSD: cfg.Agent.MaxCostPerSessionUSD,
	})
	defer titles.Close()
	runtime := &chatRuntime{
		runner:            runner,
		attachmentStore:   attachmentStore,
		attachmentMax:     effectiveAttachmentMaxPerMessage(cfg),
		attachmentsOn:     cfg.Attachments.Enabled,
		store:             store,
		events:            events,
		audit:             audit,
		skills:            skills,
		memories:          memories,
		subagents:         subagents,
		broker:            approvals,
		commands:          command.Default(),
		newRunner:         buildRunner,
		logger:            logger,
		sessionID:         sessionID,
		conversationID:    conversationID,
		titles:            titles,
		modelSpec:         cfg.Model.Default,
		in:                in,
		out:               out,
		errOut:            errOut,
		forceTTY:          opts.forceTTY,
		queueMode:         cfg.Agent.InterruptBehavior == "queue",
		maxTokensPerTurn:  cfg.Agent.MaxTokensPerTurn,
		maxCostPerSession: cfg.Agent.MaxCostPerSessionUSD,
		workspace:         cfg.Agent.Workspace,
	}
	if cfg.Gateway.ControlPlane.Enabled {
		plane, err := newChatCommandPlane(runtime, cfg.Gateway.ControlPlane.Limits)
		if err != nil {
			return result, model.WrapError(model.CodeInternal, "app.chat.control_plane", err)
		}
		runtime.controlPlane = plane
	}

	if err := runtime.importAttachmentPaths(ctx, opts.Images, opts.Files); err != nil {
		return result, err
	}
	if opts.OneShot {
		return runtime.runOneShot(ctx)
	}

	writeBanner(out, opts.Version, res.Paths.Profile, res.Paths.Home(), cfg.Model.Default, sessionID, resumed)
	return runtime.runInteractive(ctx)
}

type chatRuntime struct {
	runner          *agent.Runner
	attachmentStore *attachment.Store
	attachmentMax   int
	attachmentsOn   bool
	pending         []model.ContentPart
	store           chatStore
	events          *agentevent.Bus
	audit           *auditSink
	skills          *skillstore.Manager
	memories        *memorystore.Manager
	subagents       *subagent.Manager
	broker          *approval.Broker
	commands        *command.Registry
	newRunner       func(modelSpec string) (*agent.Runner, error)
	logger          *slog.Logger
	sessionID       string
	// conversationID and titles drive automatic session titles for the
	// standalone chat session.
	conversationID    string
	titles            *titleGenerator
	modelSpec         string
	in                io.Reader
	out               io.Writer
	errOut            io.Writer
	forceTTY          bool
	queueMode         bool
	maxTokensPerTurn  int
	maxCostPerSession float64
	workspace         string
	homeDir           string
	profile           string
	logFile           string
	// controlPlane, when set, routes slash commands through the embedded
	// gateway command service instead of the legacy client-side switch.
	controlPlane *chatCommandPlane
}

func (c *chatRuntime) runOneShot(ctx context.Context) (ChatResult, error) {
	result := ChatResult{SessionID: c.sessionID}
	data, err := readLimitedContext(ctx, c.in, maxOneShotBytes)
	if err != nil {
		return result, err
	}
	text := strings.TrimSpace(string(data))
	if text == "" && len(c.pending) == 0 {
		return result, model.NewError(model.CodeInvalidInput, "app.chat.input",
			"no input on stdin; pipe a prompt or omit -q for interactive mode")
	}
	// A /<skill> invocation is expanded into a normal user message. Unknown
	// slash text is preserved for backward compatibility in one-shot mode.
	text, _, err = c.expandSkillCommand(ctx, text)
	if err != nil {
		return result, err
	}

	fmt.Fprintf(c.errOut, "session: %s\n", c.sessionID)
	turn, streamed, err := c.runTurn(ctx, text)
	result.SessionID = c.sessionID
	if err != nil {
		if ctx.Err() != nil || model.IsCode(err, model.CodeCanceled) {
			return result, canceledChatError(ctx, err)
		}
		return result, err
	}
	if turn.Status != agent.TurnStatusCompleted && turn.Status != agent.TurnStatusBudgetExceeded {
		return result, model.NewError(model.CodeInternal, "app.chat",
			fmt.Sprintf("turn ended in unexpected state %q", turn.Status))
	}

	if !streamed || turn.Status == agent.TurnStatusBudgetExceeded {
		writeAssistant(c.out, turn.Message)
	}
	writeUsage(c.errOut, turn.Usage)
	if turn.Status == agent.TurnStatusBudgetExceeded {
		fmt.Fprintln(c.errOut, "note: budget reached before a final answer")
	}
	result.Turns = 1
	return result, nil
}

// runInteractive dispatches between the asynchronous terminal REPL (where
// input stays readable while a turn runs) and the sequential piped/scripted
// REPL, which must not let input overtake the turn it follows.
func (c *chatRuntime) runInteractive(ctx context.Context) (ChatResult, error) {
	if c.forceTTY || isTerminalInput(c.in) {
		return c.runInteractiveAsync(ctx)
	}
	return c.runInteractiveSequential(ctx)
}

func (c *chatRuntime) runInteractiveSequential(ctx context.Context) (ChatResult, error) {
	result := ChatResult{SessionID: c.sessionID}
	lines := readLines(ctx, c.in)
	switchSession := func(sessionCtx context.Context, sessionID string) error {
		c.cancelSubagents(sessionCtx, c.sessionID)
		c.clearApprovalSession(c.sessionID)
		c.clearApprovalSession(sessionID)
		c.sessionID = sessionID
		result.SessionID = sessionID
		return nil
	}
	restartActor := func(context.Context) error { return nil }

	for {
		select {
		case <-ctx.Done():
			return result, canceledChatError(ctx, nil)
		case item, ok := <-lines:
			if !ok {
				return result, nil
			}
			if item.err != nil {
				return result, item.err
			}
			line := strings.TrimSpace(item.line)
			if line == "" {
				continue
			}

			commandOutcome, err := c.handleSlashCommand(ctx, line, nil, nil, switchSession, restartActor)
			if err != nil {
				return result, err
			}
			switch commandOutcome.action {
			case commandExit:
				return result, nil
			case commandHandled:
				result.SessionID = c.sessionID
				continue
			case commandSubmit:
				line = commandOutcome.text
			case commandNotCommand:
			}
			result.SessionID = c.sessionID

			turn, streamed, err := c.runTurn(ctx, line)
			result.SessionID = c.sessionID
			if err != nil {
				if ctx.Err() != nil || model.IsCode(err, model.CodeCanceled) {
					return result, canceledChatError(ctx, err)
				}
				fmt.Fprintf(c.errOut, "error: %v\n", err)
				continue
			}
			if turn.Status != agent.TurnStatusCompleted && turn.Status != agent.TurnStatusBudgetExceeded {
				fmt.Fprintf(c.errOut, "error: turn ended in unexpected state %q\n", turn.Status)
				continue
			}

			result.Turns++
			if !streamed || turn.Status == agent.TurnStatusBudgetExceeded {
				writeAssistant(c.out, turn.Message)
			}
			// Usage is diagnostic output; keep stdout limited to the
			// conversation so interactive pipes stay readable.
			writeUsage(c.errOut, turn.Usage)
			if turn.Status == agent.TurnStatusBudgetExceeded {
				fmt.Fprintln(c.errOut, "note: budget reached before a final answer")
			}
		}
	}
}

// runInteractiveAsync keeps reading input while a turn runs. Input, events and
// turn outcomes are all handled on this goroutine, so streamed text, prompts
// and final messages never race each other.
func (c *chatRuntime) runInteractiveAsync(ctx context.Context) (ChatResult, error) {
	result := ChatResult{SessionID: c.sessionID}
	actor, err := c.newActor()
	if err != nil {
		return result, err
	}
	outcomes := actor.Outcomes()
	activeClosed := false
	closeActive := func() error {
		if activeClosed {
			return nil
		}
		activeClosed = true
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return actor.Close(closeCtx)
	}
	defer func() { _ = closeActive() }()

	switchSession := func(sessionCtx context.Context, sessionID string) error {
		c.cancelSubagents(sessionCtx, c.sessionID)
		if err := closeActive(); err != nil {
			return err
		}
		previous := c.sessionID
		c.clearApprovalSession(previous)
		c.clearApprovalSession(sessionID)
		newActor, newErr := c.actorFor(sessionID)
		if newErr != nil {
			return newErr
		}
		actor = newActor
		outcomes = actor.Outcomes()
		activeClosed = false
		c.sessionID = sessionID
		result.SessionID = sessionID
		return nil
	}
	restartActor := func(context.Context) error {
		if err := closeActive(); err != nil {
			return err
		}
		newActor, newErr := c.actorFor(c.sessionID)
		if newErr != nil {
			return newErr
		}
		actor = newActor
		outcomes = actor.Outcomes()
		activeClosed = false
		return nil
	}

	renderer := &streamRenderer{out: c.out, errOut: c.errOut}
	var eventsCh <-chan model.Event
	if c.events != nil {
		sub := c.events.Subscribe()
		defer sub.Close()
		eventsCh = sub.Events()
	}
	lines := readLines(ctx, c.in)
	c.printPrompt()
	// The main select usually consumes turn.finished before the matching
	// outcome arrives. Remember which turns already rendered their terminal
	// event so renderOutcome does not wait for it a second time.
	renderedTurns := make(map[string]bool)

	for {
		select {
		case <-ctx.Done():
			if err := closeActive(); err != nil {
				return result, err
			}
			return result, canceledChatError(ctx, nil)
		case event, ok := <-eventsCh:
			if !ok {
				eventsCh = nil
				continue
			}
			renderer.handle(event)
			if event.Type == model.EventTurnFinished {
				renderedTurns[event.TurnID] = true
			}
		case item, ok := <-lines:
			if !ok {
				if err := closeActive(); err != nil {
					return result, err
				}
				return result, nil
			}
			if item.err != nil {
				_ = closeActive()
				return result, item.err
			}
			line := strings.TrimSpace(item.line)
			if line == "" {
				c.printPromptIfIdle(actor)
				continue
			}

			commandOutcome, commandErr := c.handleSlashCommand(ctx, line, actor, renderer, switchSession, restartActor)
			if commandErr != nil {
				_ = closeActive()
				return result, commandErr
			}
			switch commandOutcome.action {
			case commandExit:
				if err := closeActive(); err != nil {
					return result, err
				}
				return result, nil
			case commandHandled:
				result.SessionID = c.sessionID
				c.printPromptIfIdle(actor)
				continue
			case commandSubmit:
				line = commandOutcome.text
			case commandNotCommand:
			}
			result.SessionID = c.sessionID

			if submitErr := actor.Submit(ctx, line); submitErr != nil {
				if ctx.Err() != nil || model.IsCode(submitErr, model.CodeCanceled) {
					_ = closeActive()
					return result, canceledChatError(ctx, submitErr)
				}
				fmt.Fprintf(c.errOut, "error: %v\n", submitErr)
				c.printPromptIfIdle(actor)
			}
		case outcome, ok := <-outcomes:
			if !ok {
				outcomes = nil
				continue
			}
			c.renderOutcome(ctx, renderer, &eventsCh, renderedTurns, outcome, &result)
			c.printPromptIfIdle(actor)
		}
	}
}

func (c *chatRuntime) newActor() (*session.Actor, error) {
	return c.actorFor(c.sessionID)
}

func (c *chatRuntime) actorFor(sessionID string) (*session.Actor, error) {
	actor, err := session.New(session.Options{
		SessionID:        sessionID,
		Runner:           c.runner,
		QueueWhenRunning: c.queueMode,
		Logger:           c.logger,
	})
	if err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.chat.actor", err)
	}
	return actor, nil
}

func (c *chatRuntime) printPrompt() {
	fmt.Fprint(c.out, "> ")
}

func (c *chatRuntime) printPromptIfIdle(actor *session.Actor) {
	if actor == nil || actor.State() != session.StateIdle || actor.Pending() > 0 {
		return
	}
	c.printPrompt()
}

// renderOutcome waits for the turn's terminal event so streamed text and the
// final message are ordered, then reports the turn. An interrupted turn is a
// normal REPL event, not a process-ending error.
func (c *chatRuntime) renderOutcome(ctx context.Context, renderer *streamRenderer, eventsCh *<-chan model.Event, rendered map[string]bool, outcome session.Outcome, result *ChatResult) {
	turn := outcome.Turn
	if eventsCh != nil && *eventsCh != nil && turn.TurnID != "" && !rendered[turn.TurnID] {
		timer := time.NewTimer(5 * time.Second)
	drain:
		for {
			select {
			case event, ok := <-*eventsCh:
				if !ok {
					*eventsCh = nil
					break drain
				}
				renderer.handle(event)
				if event.Type == model.EventTurnFinished && event.TurnID == turn.TurnID {
					rendered[event.TurnID] = true
					break drain
				}
			case <-timer.C:
				break drain
			case <-ctx.Done():
				timer.Stop()
				return
			}
		}
		timer.Stop()
	}
	delete(rendered, turn.TurnID)

	c.adoptTurnSession(turn)
	result.SessionID = c.sessionID
	if outcome.Err != nil {
		renderer.reset()
		if model.IsCode(outcome.Err, model.CodeCanceled) {
			fmt.Fprintln(c.errOut, "turn canceled")
			return
		}
		fmt.Fprintf(c.errOut, "error: %v\n", outcome.Err)
		return
	}
	if turn.Status != agent.TurnStatusCompleted && turn.Status != agent.TurnStatusBudgetExceeded {
		renderer.reset()
		fmt.Fprintf(c.errOut, "error: turn ended in unexpected state %q\n", turn.Status)
		return
	}

	result.Turns++
	if !renderer.wroteText || turn.Status == agent.TurnStatusBudgetExceeded {
		writeAssistant(c.out, turn.Message)
	}
	writeUsage(c.errOut, turn.Usage)
	if turn.Status == agent.TurnStatusBudgetExceeded {
		fmt.Fprintln(c.errOut, "note: budget reached before a final answer")
	}
	renderer.reset()
}

// expandSkillCommand turns a /<skill> [args] line into the user message that
// carries the skill body. Expansion never touches the system prompt, so the
// prompt cache stays valid across ordinary and skill-invoked turns.
func (c *chatRuntime) expandSkillCommand(ctx context.Context, line string) (string, bool, error) {
	name, args, ok := splitSlashCommand(line)
	if !ok || c.skills == nil {
		return line, false, nil
	}
	if err := ctx.Err(); err != nil {
		return "", false, canceledChatError(ctx, err)
	}
	text, found, err := c.skills.Command(name, args)
	if err != nil {
		return "", false, model.WrapError(model.CodeInternal, "app.chat.skill", err)
	}
	if !found {
		return line, false, nil
	}
	return text, true, nil
}

func splitSlashCommand(line string) (name, args string, ok bool) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "/") {
		return "", "", false
	}
	rest := strings.TrimSpace(strings.TrimPrefix(line, "/"))
	if rest == "" {
		return "", "", false
	}
	if index := strings.IndexAny(rest, " \t"); index >= 0 {
		return rest[:index], strings.TrimSpace(rest[index:]), true
	}
	return rest, "", true
}

func resolveChatSession(ctx context.Context, store chatStore, resume, modelSpec string) (string, bool, error) {
	resume = strings.TrimSpace(resume)
	if resume != "" {
		session, err := store.GetSession(ctx, resume)
		if err != nil {
			code := model.CodeOf(err)
			if code == "" || code == model.CodeUnknown {
				code = model.CodeStore
			}
			return "", false, model.WrapErrorf(code, "app.chat.resume", err,
				"session %q", resume)
		}
		if session.Status == model.SessionActive {
			return session.ID, true, nil
		}
		if session.Status == model.SessionInterrupted {
			reactivated, reactivateErr := store.ReactivateSession(ctx, session.ID)
			if reactivateErr != nil {
				code := model.CodeOf(reactivateErr)
				if code == "" || code == model.CodeUnknown {
					code = model.CodeStore
				}
				return "", false, model.WrapErrorf(code, "app.chat.resume", reactivateErr,
					"session %q is interrupted", resume)
			}
			return reactivated.ID, true, nil
		}
		// A compressed segment is ended; resumes follow the conversation to
		// its current active child so the next turn does not fail.
		active, activeErr := store.ActiveSession(ctx, session.ConversationID)
		if activeErr != nil {
			return "", false, model.WrapErrorf(model.CodeConflict, "app.chat.resume", activeErr,
				"session %q has no active segment", resume)
		}
		return active.ID, true, nil
	}
	sessionID, err := newChatSession(ctx, store, modelSpec)
	if err != nil {
		return "", false, err
	}
	return sessionID, false, nil
}

func newChatSession(ctx context.Context, store chatStore, modelSpec string) (string, error) {
	now := time.Now().UTC()
	conversationID, err := newID("conv")
	if err != nil {
		return "", err
	}
	conversation := model.Conversation{
		ID:        conversationID,
		Kind:      model.ConversationCLI,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.CreateConversation(ctx, conversation); err != nil {
		return "", err
	}

	sessionID, err := newID("sess")
	if err != nil {
		return "", err
	}
	session := model.Session{
		ID:             sessionID,
		ConversationID: conversationID,
		Source:         model.SourceCLI,
		Model:          modelSpec,
		Status:         model.SessionActive,
		StartedAt:      now,
	}
	if err := store.CreateSession(ctx, session); err != nil {
		return "", err
	}
	return sessionID, nil
}

type lineResult struct {
	line string
	err  error
}

// readLines scans input on a goroutine so a canceled context can end the REPL
// while the process is blocked on a terminal read. The goroutine may remain
// blocked until the process exits; that is acceptable for a one-shot CLI
// process and avoids closing caller-owned stdin.
func readLines(ctx context.Context, in io.Reader) <-chan lineResult {
	lines := make(chan lineResult)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(in)
		scanner.Buffer(make([]byte, 64*1024), maxLineBytes)
		for scanner.Scan() {
			select {
			case lines <- lineResult{line: scanner.Text()}:
			case <-ctx.Done():
				return
			}
		}
		if err := scanner.Err(); err != nil {
			select {
			case lines <- lineResult{err: model.WrapErrorf(model.CodeInvalidInput, "app.chat.input", err, "read input")}:
			case <-ctx.Done():
			}
		}
	}()
	return lines
}

type readResult struct {
	data []byte
	err  error
}

// readLimitedContext reads one-shot stdin on a goroutine so Ctrl-C can end the
// process while the read is blocked. The goroutine may remain blocked until
// the process exits; that is acceptable for a CLI process.
func readLimitedContext(ctx context.Context, r io.Reader, limit int64) ([]byte, error) {
	result := make(chan readResult, 1)
	go func() {
		data, err := readLimited(r, limit)
		result <- readResult{data: data, err: err}
	}()
	select {
	case <-ctx.Done():
		return nil, canceledChatError(ctx, nil)
	case res := <-result:
		return res.data, res.err
	}
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "app.chat.input", err)
	}
	if int64(len(data)) > limit {
		return nil, model.NewError(model.CodeInvalidInput, "app.chat.input",
			fmt.Sprintf("input exceeds %d bytes", limit))
	}
	return data, nil
}

func canceledChatError(ctx context.Context, err error) error {
	if model.IsCode(err, model.CodeCanceled) {
		return err
	}
	if ctx.Err() != nil {
		return model.WrapError(model.CodeCanceled, "app.chat", ctx.Err())
	}
	if err != nil {
		return err
	}
	return model.NewError(model.CodeCanceled, "app.chat", "canceled")
}

func newID(prefix string) (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", model.WrapError(model.CodeInternal, "app.id", err)
	}
	return prefix + "-" + hex.EncodeToString(raw[:]), nil
}

func writeBanner(w io.Writer, version, profile, home, modelSpec, sessionID string, resumed bool) {
	label := "Shelton"
	if version = strings.TrimSpace(version); version != "" {
		label += " " + version
	}
	fmt.Fprintf(w, "%s (standalone)\n", label)
	fmt.Fprintf(w, "profile: %s\n", profile)
	fmt.Fprintf(w, "home:    %s\n", home)
	fmt.Fprintf(w, "model:   %s\n", modelSpec)
	if resumed {
		fmt.Fprintf(w, "session: %s (resumed)\n", sessionID)
	} else {
		fmt.Fprintf(w, "session: %s\n", sessionID)
	}
	fmt.Fprintln(w, "Type /help for commands, /exit to quit.")
}

func writeAssistant(w io.Writer, message model.Message) {
	text := strings.TrimRight(message.Text(), "\n")
	if strings.TrimSpace(text) == "" {
		fmt.Fprintln(w, "(empty response)")
		return
	}
	fmt.Fprintln(w, text)
}

func writeUsage(w io.Writer, usage model.Usage) {
	fmt.Fprintf(w, "usage: input=%d output=%d cache_read=%d cache_write=%d reasoning=%d\n",
		usage.InputTokens,
		usage.OutputTokens,
		usage.CacheReadTokens,
		usage.CacheWriteTokens,
		usage.ReasoningTokens,
	)
}

func isTerminalInput(r io.Reader) bool {
	file, ok := r.(*os.File)
	if !ok {
		return false
	}
	info, err := file.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}
