package chatrt

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"shelton/internal/agent"
	agentevent "shelton/internal/agent/event"
	"shelton/internal/app/ops"
	"shelton/internal/app/ops/telemetry"
	"shelton/internal/app/sessiontitles"
	"shelton/internal/approval"
	"shelton/internal/attachment"
	"shelton/internal/command"
	memorystore "shelton/internal/memory"
	"shelton/internal/model"
	"shelton/internal/session"
	skillstore "shelton/internal/skill"
	"shelton/internal/subagent"
)

const (
	maxOneShotBytes = 1 << 20
)

// Result is the outcome of a standalone chat process.
type Result struct {
	SessionID string
	Turns     int
}

// Options configures a standalone chat Runtime.
type Options struct {
	Runner            *agent.Runner
	AttachmentStore   *attachment.Store
	AttachmentMax     int
	AttachmentsOn     bool
	Store             Store
	Events            *agentevent.Bus
	Audit             *telemetry.AuditSink
	Skills            *skillstore.Manager
	Memories          *memorystore.Manager
	Subagents         *subagent.Manager
	Broker            *approval.Service
	Commands          *command.Registry
	NewRunner         func(string) (*agent.Runner, error)
	Logger            *slog.Logger
	SessionID         string
	ConversationID    string
	Titles            *sessiontitles.Generator
	ModelSpec         string
	In                io.Reader
	Out               io.Writer
	ErrOut            io.Writer
	ForceTTY          bool
	QueueMode         bool
	MaxTokensPerTurn  int
	MaxCostPerSession float64
	Workspace         string
	HomeDir           string
	Profile           string
	LogFile           string
	RunDoctor         func(context.Context, ops.DoctorOptions) (ops.DoctorReport, error)
}

// NewRuntime creates a standalone chat runtime from the composition-root deps.
func NewRuntime(o Options) *Runtime {
	return &Runtime{
		runner: o.Runner, attachmentStore: o.AttachmentStore, attachmentMax: o.AttachmentMax,
		attachmentsOn: o.AttachmentsOn, store: o.Store, events: o.Events, audit: o.Audit,
		skills: o.Skills, memories: o.Memories, subagents: o.Subagents, broker: o.Broker,
		commands: o.Commands, newRunner: o.NewRunner, logger: o.Logger, sessionID: o.SessionID,
		conversationID: o.ConversationID, titles: o.Titles, modelSpec: o.ModelSpec,
		in: o.In, out: o.Out, errOut: o.ErrOut, forceTTY: o.ForceTTY, queueMode: o.QueueMode,
		maxTokensPerTurn: o.MaxTokensPerTurn, maxCostPerSession: o.MaxCostPerSession,
		workspace: o.Workspace, homeDir: o.HomeDir, profile: o.Profile, logFile: o.LogFile,
		runDoctor: o.RunDoctor,
	}
}

// Store is the persistence surface needed by standalone chat.
type Store interface {
	agent.Store
	CreateConversation(ctx context.Context, conversation model.Conversation) error
	CreateSession(ctx context.Context, session model.Session) error
	ActiveSession(ctx context.Context, conversationID string) (model.Session, error)
	ReactivateSession(ctx context.Context, sessionID string) (model.Session, error)
}

type Runtime struct {
	runner          *agent.Runner
	attachmentStore *attachment.Store
	attachmentMax   int
	attachmentsOn   bool
	pending         []model.ContentPart
	store           Store
	events          *agentevent.Bus
	audit           *telemetry.AuditSink
	skills          *skillstore.Manager
	memories        *memorystore.Manager
	subagents       *subagent.Manager
	broker          *approval.Service
	commands        *command.Registry
	newRunner       func(modelSpec string) (*agent.Runner, error)
	logger          *slog.Logger
	sessionID       string
	// conversationID and titles drive automatic session titles for the
	// standalone chat session.
	conversationID    string
	titles            *sessiontitles.Generator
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
	runDoctor    func(context.Context, ops.DoctorOptions) (ops.DoctorReport, error)
}

func (c *Runtime) RunOneShot(ctx context.Context) (Result, error) {
	result := Result{SessionID: c.sessionID}
	data, err := ReadLimitedContext(ctx, c.in, maxOneShotBytes)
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
			return result, CanceledChatError(ctx, err)
		}
		return result, err
	}
	if turn.Status != agent.TurnStatusCompleted && turn.Status != agent.TurnStatusBudgetExceeded {
		return result, model.NewError(model.CodeInternal, "app.chat",
			fmt.Sprintf("turn ended in unexpected state %q", turn.Status))
	}

	if !streamed || turn.Status == agent.TurnStatusBudgetExceeded {
		WriteAssistant(c.out, turn.Message)
	}
	WriteUsage(c.errOut, turn.Usage)
	if turn.Status == agent.TurnStatusBudgetExceeded {
		fmt.Fprintln(c.errOut, "note: budget reached before a final answer")
	}
	result.Turns = 1
	return result, nil
}

// runInteractive dispatches between the asynchronous terminal REPL (where
// input stays readable while a turn runs) and the sequential piped/scripted
// REPL, which must not let input overtake the turn it follows.
func (c *Runtime) RunInteractive(ctx context.Context) (Result, error) {
	if c.forceTTY || IsTerminalInput(c.in) {
		return c.runInteractiveAsync(ctx)
	}
	return c.runInteractiveSequential(ctx)
}

func (c *Runtime) runInteractiveSequential(ctx context.Context) (Result, error) {
	result := Result{SessionID: c.sessionID}
	lines := ReadLines(ctx, c.in)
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
			return result, CanceledChatError(ctx, nil)
		case item, ok := <-lines:
			if !ok {
				return result, nil
			}
			if item.Err != nil {
				return result, item.Err
			}
			line := strings.TrimSpace(item.Line)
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
					return result, CanceledChatError(ctx, err)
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
				WriteAssistant(c.out, turn.Message)
			}
			// Usage is diagnostic output; keep stdout limited to the
			// conversation so interactive pipes stay readable.
			WriteUsage(c.errOut, turn.Usage)
			if turn.Status == agent.TurnStatusBudgetExceeded {
				fmt.Fprintln(c.errOut, "note: budget reached before a final answer")
			}
		}
	}
}

// runInteractiveAsync keeps reading input while a turn runs. Input, events and
// turn outcomes are all handled on this goroutine, so streamed text, prompts
// and final messages never race each other.
func (c *Runtime) runInteractiveAsync(ctx context.Context) (Result, error) {
	result := Result{SessionID: c.sessionID}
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

	renderer := NewRenderer(c.out, c.errOut)
	var eventsCh <-chan model.Event
	if c.events != nil {
		sub := c.events.Subscribe()
		defer sub.Close()
		eventsCh = sub.Events()
	}
	lines := ReadLines(ctx, c.in)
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
			return result, CanceledChatError(ctx, nil)
		case event, ok := <-eventsCh:
			if !ok {
				eventsCh = nil
				continue
			}
			renderer.Handle(event)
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
			if item.Err != nil {
				_ = closeActive()
				return result, item.Err
			}
			line := strings.TrimSpace(item.Line)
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
					return result, CanceledChatError(ctx, submitErr)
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

func (c *Runtime) newActor() (*session.Actor, error) {
	return c.actorFor(c.sessionID)
}

func (c *Runtime) actorFor(sessionID string) (*session.Actor, error) {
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

func (c *Runtime) printPrompt() {
	fmt.Fprint(c.out, "> ")
}

func (c *Runtime) printPromptIfIdle(actor *session.Actor) {
	if actor == nil || actor.State() != session.StateIdle || actor.Pending() > 0 {
		return
	}
	c.printPrompt()
}

// renderOutcome waits for the turn's terminal event so streamed text and the
// final message are ordered, then reports the turn. An interrupted turn is a
// normal REPL event, not a process-ending error.
func (c *Runtime) renderOutcome(ctx context.Context, renderer *Renderer, eventsCh *<-chan model.Event, rendered map[string]bool, outcome session.Outcome, result *Result) {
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
				renderer.Handle(event)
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
		renderer.Reset()
		if model.IsCode(outcome.Err, model.CodeCanceled) {
			fmt.Fprintln(c.errOut, "turn canceled")
			return
		}
		fmt.Fprintf(c.errOut, "error: %v\n", outcome.Err)
		return
	}
	if turn.Status != agent.TurnStatusCompleted && turn.Status != agent.TurnStatusBudgetExceeded {
		renderer.Reset()
		fmt.Fprintf(c.errOut, "error: turn ended in unexpected state %q\n", turn.Status)
		return
	}

	result.Turns++
	if !renderer.WroteText() || turn.Status == agent.TurnStatusBudgetExceeded {
		WriteAssistant(c.out, turn.Message)
	}
	WriteUsage(c.errOut, turn.Usage)
	if turn.Status == agent.TurnStatusBudgetExceeded {
		fmt.Fprintln(c.errOut, "note: budget reached before a final answer")
	}
	renderer.Reset()
}

// expandSkillCommand turns a /<skill> [args] line into the user message that
// carries the skill body. Expansion never touches the system prompt, so the
// prompt cache stays valid across ordinary and skill-invoked turns.
func (c *Runtime) expandSkillCommand(ctx context.Context, line string) (string, bool, error) {
	name, args, ok := SplitSlashCommand(line)
	if !ok || c.skills == nil {
		return line, false, nil
	}
	if err := ctx.Err(); err != nil {
		return "", false, CanceledChatError(ctx, err)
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

func ResolveChatSession(ctx context.Context, store Store, resume, modelSpec string) (string, bool, error) {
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
	sessionID, err := NewChatSession(ctx, store, modelSpec)
	if err != nil {
		return "", false, err
	}
	return sessionID, false, nil
}

func NewChatSession(ctx context.Context, store Store, modelSpec string) (string, error) {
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

func newID(prefix string) (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", model.WrapError(model.CodeInternal, "app.id", err)
	}
	return prefix + "-" + hex.EncodeToString(raw[:]), nil
}
