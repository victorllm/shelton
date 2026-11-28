package app

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"

	"shelton/internal/agent"
	agentevent "shelton/internal/agent/event"
	"shelton/internal/config"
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
	// Version is recorded in the runtime lock for diagnostics.
	Version string
	// In, Out and Err default to the process standard streams.
	In  io.Reader
	Out io.Writer
	Err io.Writer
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

	router, err := factory.NewRouter(cfg, func(key string) string {
		return res.Env[key]
	})
	if err != nil {
		return result, err
	}
	target, err := router.Resolve(cfg.Model.Default)
	if err != nil {
		return result, err
	}

	events := agentevent.NewBus(agentevent.Options{Buffer: 256})
	defer events.Close()

	memories, err := memorystore.New(memorystore.Options{
		Dir:         res.Paths.MemoriesDir(),
		MemoryLimit: cfg.Memory.MemoryLimitChars,
		UserLimit:   cfg.Memory.UserLimitChars,
	})
	if err != nil {
		return result, model.WrapError(model.CodeInternal, "app.chat", err)
	}

	// No tools are registered in the M1 chat runtime yet. Skills that require
	// tools or toolsets are therefore hidden; conditional filtering starts
	// reflecting live availability when the tool loop is wired in.
	skills, err := skillstore.New(skillstore.Options{
		Dir:              res.Paths.SkillsDir(),
		ExternalDirs:     cfg.Skills.ExternalDirs,
		IndexTokenBudget: cfg.Skills.IndexTokenBudget,
		AllowAgentCreate: cfg.Skills.AllowAgentCreate,
		Availability:     skillstore.Availability{},
	})
	if err != nil {
		return result, model.WrapError(model.CodeInternal, "app.chat", err)
	}

	temperature := cfg.Model.Temperature
	runner, err := agent.NewRunner(store, target, agent.Options{
		MaxIterations: cfg.Agent.MaxIterations,
		MaxTokens:     cfg.Model.MaxOutputTokens,
		Temperature:   &temperature,
		Logger:        logger,
		EventSink:     events,
		Workspace:     cfg.Agent.Workspace,
		Home:          res.Paths.Home(),
		Memory:        memories,
		Skills:        skills,

		ProtectLastN:       cfg.Context.ProtectLastN,
		PreflightThreshold: cfg.Context.PreflightThreshold,
		MicroCompactChars:  cfg.Context.MicroCompactChars,
		ArtifactsDir:       res.Paths.ArtifactsDir(),
	})
	if err != nil {
		return result, err
	}

	sessionID, resumed, err := resolveChatSession(ctx, store, opts.Resume, cfg.Model.Default)
	if err != nil {
		return result, err
	}
	result.SessionID = sessionID
	runtime := &chatRuntime{
		runner:    runner,
		store:     store,
		events:    events,
		skills:    skills,
		sessionID: sessionID,
		modelSpec: cfg.Model.Default,
		in:        in,
		out:       out,
		errOut:    errOut,
	}

	if opts.OneShot {
		return runtime.runOneShot(ctx)
	}

	writeBanner(out, opts.Version, res.Paths.Profile, res.Paths.Home(), cfg.Model.Default, sessionID, resumed)
	return runtime.runInteractive(ctx)
}

type chatRuntime struct {
	runner    *agent.Runner
	store     chatStore
	events    *agentevent.Bus
	skills    *skillstore.Manager
	sessionID string
	modelSpec string
	in        io.Reader
	out       io.Writer
	errOut    io.Writer
}

func (c *chatRuntime) runOneShot(ctx context.Context) (ChatResult, error) {
	result := ChatResult{SessionID: c.sessionID}
	data, err := readLimitedContext(ctx, c.in, maxOneShotBytes)
	if err != nil {
		return result, err
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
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
		fmt.Fprintln(c.errOut, "note: iteration limit reached before a final answer")
	}
	result.Turns = 1
	return result, nil
}

func (c *chatRuntime) runInteractive(ctx context.Context) (ChatResult, error) {
	result := ChatResult{SessionID: c.sessionID}
	lines := readLines(ctx, c.in)
	terminal := isTerminalInput(c.in)

	for {
		if terminal {
			fmt.Fprint(c.out, "> ")
		}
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

			switch line {
			case "/exit":
				return result, nil
			case "/help":
				writeHelp(c.out)
				continue
			case "/new":
				sessionID, err := newChatSession(ctx, c.store, c.modelSpec)
				if err != nil {
					if ctx.Err() != nil {
						return result, canceledChatError(ctx, err)
					}
					fmt.Fprintf(c.errOut, "error: %v\n", err)
					continue
				}
				c.sessionID = sessionID
				result.SessionID = sessionID
				fmt.Fprintf(c.out, "session: %s\n", sessionID)
				continue
			case "/compact":
				compacted, err := c.runner.Compact(ctx, c.sessionID)
				if err != nil {
					if ctx.Err() != nil || model.IsCode(err, model.CodeCanceled) {
						return result, canceledChatError(ctx, err)
					}
					fmt.Fprintf(c.errOut, "error: %v\n", err)
					continue
				}
				if compacted.SessionID != "" {
					c.sessionID = compacted.SessionID
					result.SessionID = c.sessionID
				}
				if !compacted.Compressed {
					fmt.Fprintln(c.out, "nothing to compact")
					continue
				}
				fmt.Fprintf(c.out, "compacted: session %s (summarized %d messages)\n",
					c.sessionID, compacted.MessagesSummarized)
				if compacted.SummaryFallback {
					fmt.Fprintln(c.errOut, "note: summary model unavailable; used deterministic fallback")
				}
				continue
			}
			if strings.HasPrefix(line, "/") {
				expanded, found, err := c.expandSkillCommand(ctx, line)
				if err != nil {
					if ctx.Err() != nil || model.IsCode(err, model.CodeCanceled) {
						return result, canceledChatError(ctx, err)
					}
					fmt.Fprintf(c.errOut, "error: %v\n", err)
					continue
				}
				if !found {
					fmt.Fprintf(c.errOut, "unknown command %q; use /help\n", line)
					continue
				}
				line = expanded
			}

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
				fmt.Fprintln(c.errOut, "note: iteration limit reached before a final answer")
			}
		}
	}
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

func writeHelp(w io.Writer) {
	fmt.Fprint(w, `Commands:
  /help            Show this help
  /new             Start a new conversation session
  /compact         Summarize earlier history into a new session segment
  /<skill> [args]  Apply an installed skill to this request
  /exit            Quit

Anything else is sent to the agent.
`)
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
