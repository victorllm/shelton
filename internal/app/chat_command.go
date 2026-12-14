package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"shelton/internal/agent"
	"shelton/internal/approval"
	"shelton/internal/command"
	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/session"
)

const (
	commandSummaryRunes = 400
	statusMemoryEntry   = 200
)

type commandAction int

const (
	commandNotCommand commandAction = iota
	commandHandled
	commandSubmit
	commandExit
)

type commandResult struct {
	action commandAction
	text   string
}

// newChatApprovalBroker constructs the interactive approval frontend. Piped
// and one-shot modes without approvals.mode=off keep a nil broker so dangerous
// commands fail closed instead of waiting for a decision nobody can provide.
func newChatApprovalBroker(cfg *config.Config, sink approval.EventSink, audit approval.AuditSink, grants approval.SessionGrantStore, always approval.AlwaysGrantStore, logger *slog.Logger, interactive bool) (*approval.Broker, error) {
	mode := approval.Mode(strings.ToLower(strings.TrimSpace(cfg.Approvals.Mode)))
	if mode == "" {
		mode = approval.ModeManual
	}
	if !interactive && mode != approval.ModeOff {
		return nil, nil
	}
	broker, err := approval.New(approval.Options{
		Mode:              mode,
		Timeout:           time.Duration(cfg.Approvals.TimeoutSeconds) * time.Second,
		Allowlist:         cfg.Approvals.CommandAllowlist,
		Policy:            approvalPolicyRules(cfg),
		SessionGrantStore: grants,
		AlwaysGrantStore:  always,
		AlwaysGrantTTL:    alwaysGrantTTL(cfg),
		EventSink:         sink,
		Audit:             audit,
		Logger:            logger,
	})
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "app.chat.approval", err)
	}
	return broker, nil
}

// handleSlashCommand parses and executes one slash command. switchSession and
// restartActor are supplied by the REPL loop because they must replace that
// loop's actor/outcome channels. The handler prints user-facing, recoverable
// errors itself; a returned error ends the REPL (cancellation or a broken
// session actor).
// Deprecated: standalone chat still owns this entry-local command path. Route it
// through contract.CommandService when the chat runtime moves onto the shared
// contract (v1.17+).
func (c *chatRuntime) handleSlashCommand(
	ctx context.Context,
	line string,
	actor *session.Actor,
	renderer *streamRenderer,
	switchSession func(context.Context, string) error,
	restartActor func(context.Context) error,
) (commandResult, error) {
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "/attach") &&
		(trimmed == "/attach" || strings.HasPrefix(trimmed, "/attach ")) {
		return c.commandAttach(ctx, trimmed)
	}
	if c.commands == nil {
		return commandResult{action: commandNotCommand}, nil
	}
	if c.controlPlane != nil {
		return c.handleControlPlaneCommand(ctx, line, &chatCommandEnv{
			actor:         actor,
			renderer:      renderer,
			switchSession: switchSession,
			restartActor:  restartActor,
		})
	}
	invocation, err := c.commands.Parse(line)
	if err != nil {
		var unknown *command.UnknownCommandError
		var ambiguous *command.AmbiguousCommandError
		switch {
		case errors.Is(err, command.ErrNotCommand):
			return commandResult{action: commandNotCommand}, nil
		case errors.As(err, &ambiguous):
			names := make([]string, len(ambiguous.Candidates))
			for i, name := range ambiguous.Candidates {
				names[i] = "/" + string(name)
			}
			fmt.Fprintf(c.errOut, "ambiguous command %q; matches %s\n",
				"/"+ambiguous.Prefix, strings.Join(names, ", "))
			return commandResult{action: commandHandled}, nil
		case errors.As(err, &unknown):
			expanded, found, expandErr := c.expandSkillCommand(ctx, line)
			if expandErr != nil {
				return commandResult{}, c.printCommandError(ctx, expandErr)
			}
			if found {
				return commandResult{action: commandSubmit, text: expanded}, nil
			}
			name := "/" + unknown.Name
			if unknown.Name == "" {
				name = "/"
			}
			fmt.Fprintf(c.errOut, "unknown command %q; use /help\n", name)
			return commandResult{action: commandHandled}, nil
		default:
			fmt.Fprintf(c.errOut, "error: %v\n", err)
			return commandResult{action: commandHandled}, nil
		}
	}

	if actor != nil && invocation.Spec.Policy == command.PolicyIdleOnly &&
		(actor.State() != session.StateIdle || actor.Pending() > 0) {
		fmt.Fprintf(c.errOut, "error: /%s is only available while idle; use /stop first\n", invocation.Name)
		return commandResult{action: commandHandled}, nil
	}

	switch invocation.Name {
	case command.NameExit:
		return commandResult{action: commandExit}, nil
	case command.NameHelp:
		writeHelp(c.out)
	case command.NameStop:
		c.commandStop(ctx, actor)
	case command.NameQueue:
		return c.commandQueue(ctx, invocation, actor)
	case command.NameStatus:
		c.commandStatus(ctx, actor, renderer)
	case command.NameModel:
		return c.commandModel(ctx, invocation, restartActor)
	case command.NameApprove:
		c.commandApprove(ctx, invocation)
	case command.NameDeny:
		c.commandDeny(invocation)
	case command.NameSkills:
		return c.commandSkills(ctx, invocation, actor)
	case command.NameMemory:
		c.commandMemory()
	case command.NameCompact:
		return c.commandCompact(ctx, actor)
	case command.NameResume:
		return c.commandResume(ctx, invocation, switchSession)
	case command.NameNew:
		return c.commandNew(ctx, invocation, switchSession)
	default:
		fmt.Fprintf(c.errOut, "unknown command %q; use /help\n", "/"+string(invocation.Name))
	}
	return commandResult{action: commandHandled}, nil
}

// printCommandError reports a recoverable command error and preserves context
// cancellation so the REPL can shut down cleanly.
func (c *chatRuntime) printCommandError(ctx context.Context, err error) error {
	if ctx.Err() != nil || model.IsCode(err, model.CodeCanceled) {
		return canceledChatError(ctx, err)
	}
	fmt.Fprintf(c.errOut, "error: %v\n", err)
	return nil
}

func (c *chatRuntime) writeUsage(invocation command.Invocation) {
	fmt.Fprintf(c.out, "usage: %s\n", invocation.Spec.Usage)
}

func (c *chatRuntime) commandStop(ctx context.Context, actor *session.Actor) {
	if actor == nil {
		fmt.Fprintln(c.out, "nothing is running")
		return
	}
	if actor.Interrupt() {
		c.cancelSubagents(ctx, c.sessionID)
		fmt.Fprintln(c.out, "stopping the current turn...")
		return
	}
	fmt.Fprintln(c.out, "nothing is running")
}

// cancelSubagents stops every child batch owned by the conversation that
// contains sessionID. Queue-only children are marked cancelled synchronously;
// running children observe the cancellation through their turn context.
func (c *chatRuntime) cancelSubagents(ctx context.Context, sessionID string) {
	if c.subagents == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	stored, err := c.store.GetSession(ctx, sessionID)
	if err != nil {
		if ctx.Err() == nil {
			c.logger.Warn("resolve conversation for subagent cancellation",
				observability.Component("app.chat"),
				observability.SessionID(sessionID),
				observability.Err(err))
		}
		return
	}
	c.subagents.CancelParent(stored.ConversationID)
}

func (c *chatRuntime) commandQueue(ctx context.Context, invocation command.Invocation, actor *session.Actor) (commandResult, error) {
	if invocation.RawArgs == "" {
		if actor == nil {
			fmt.Fprintln(c.out, "usage: /queue <message>")
			return commandResult{action: commandHandled}, nil
		}
		enabled := !actor.QueueMode()
		actor.SetQueueMode(enabled)
		c.queueMode = enabled
		if enabled {
			fmt.Fprintln(c.out, "queue mode on: new messages wait for the current turn")
		} else {
			fmt.Fprintln(c.out, "queue mode off: new messages interrupt the current turn")
		}
		return commandResult{action: commandHandled}, nil
	}

	text := invocation.RawArgs
	expanded, found, err := c.expandSkillCommand(ctx, text)
	if err != nil {
		return commandResult{}, c.printCommandError(ctx, err)
	}
	if found {
		text = expanded
	}
	if actor == nil {
		return commandResult{action: commandSubmit, text: text}, nil
	}
	if err := actor.SubmitQueued(ctx, text); err != nil {
		if ctx.Err() != nil || model.IsCode(err, model.CodeCanceled) {
			return commandResult{}, canceledChatError(ctx, err)
		}
		fmt.Fprintf(c.errOut, "error: %v\n", err)
		return commandResult{action: commandHandled}, nil
	}
	fmt.Fprintf(c.out, "queued (%d pending)\n", actor.Pending())
	return commandResult{action: commandHandled}, nil
}

func (c *chatRuntime) commandDoctor(ctx context.Context) {
	report, err := RunDoctor(ctx, DoctorOptions{Home: c.homeDir, Profile: c.profile})
	if err != nil {
		fmt.Fprintf(c.errOut, "error: %v\n", err)
		return
	}
	fmt.Fprintf(c.out, "doctor: profile=%s checks=%d\n", report.Profile, len(report.Checks))
	for _, check := range report.Checks {
		fmt.Fprintf(c.out, "  %-16s %-5s %s\n", check.Name, check.Status, check.Detail)
	}
}

func (c *chatRuntime) commandLogs(ctx context.Context, invocation command.Invocation) {
	if len(invocation.Args) > 1 {
		fmt.Fprintln(c.out, "usage: /logs [lines]")
		return
	}
	limit := 40
	if len(invocation.Args) == 1 {
		parsed, err := strconv.Atoi(invocation.Args[0])
		if err != nil || parsed <= 0 {
			fmt.Fprintln(c.out, "usage: /logs [lines]")
			return
		}
		limit = parsed
	}
	path := runtimeLogPath(c.homeDir, c.logFile)
	lines, err := readLogTail(path, limit)
	if err != nil {
		fmt.Fprintf(c.errOut, "logs unavailable: %v\n", err)
		return
	}
	if len(lines) == 0 {
		fmt.Fprintln(c.out, "logs: (empty)")
		return
	}
	fmt.Fprintf(c.out, "logs: %s\n%s\n", path, strings.Join(lines, "\n"))
}

func (c *chatRuntime) commandSession(ctx context.Context, actor *session.Actor) {
	state := "idle"
	if actor != nil {
		state = string(actor.State())
	}
	fmt.Fprintf(c.out, "session: %s\n", c.sessionID)
	fmt.Fprintf(c.out, "conversation: %s\n", c.conversationID)
	fmt.Fprintf(c.out, "model: %s\n", c.modelSpec)
	fmt.Fprintf(c.out, "workspace: %s\n", c.workspace)
	fmt.Fprintf(c.out, "state: %s\n", state)
	if stored, err := c.store.GetSession(ctx, c.sessionID); err == nil {
		fmt.Fprintf(c.out, "status: %s\n", stored.Status)
		fmt.Fprintf(c.out, "messages: %d\n", stored.MessageCount)
	}
}

func (c *chatRuntime) commandBudget(ctx context.Context) {
	stored, err := c.store.GetSession(ctx, c.sessionID)
	if err != nil {
		fmt.Fprintf(c.errOut, "error: budget status unavailable: %v\n", err)
		return
	}
	tokenLimit := "disabled"
	if c.maxTokensPerTurn > 0 {
		tokenLimit = fmt.Sprintf("%d", c.maxTokensPerTurn)
	}
	costLimit := "disabled"
	if c.maxCostPerSession > 0 {
		costLimit = fmt.Sprintf("$%.2f", c.maxCostPerSession)
	}
	fmt.Fprintf(c.out, "conversation tokens: input=%d output=%d total=%d\n",
		stored.Usage.InputTokens, stored.Usage.OutputTokens, stored.Usage.Total())
	fmt.Fprintf(c.out, "conversation cost: $%.6f\n", stored.Usage.CostUSD)
	fmt.Fprintf(c.out, "limits: tokens=%s cost=%s\n", tokenLimit, costLimit)
}

func (c *chatRuntime) commandStatus(ctx context.Context, actor *session.Actor, renderer *streamRenderer) {
	state := "idle"
	queueMode := c.queueMode
	queued := 0
	if actor != nil {
		state = string(actor.State())
		queueMode = actor.QueueMode()
		queued = actor.Pending()
	}
	fmt.Fprintf(c.out, "session: %s\n", c.sessionID)
	fmt.Fprintf(c.out, "state: %s\n", state)
	fmt.Fprintf(c.out, "queue mode: %s\n", onOff(queueMode))
	fmt.Fprintf(c.out, "queued: %d\n", queued)
	fmt.Fprintf(c.out, "model: %s\n", c.modelSpec)
	if stored, err := c.store.GetSession(ctx, c.sessionID); err != nil {
		if ctx.Err() == nil {
			fmt.Fprintf(c.errOut, "error: session status unavailable: %v\n", err)
		}
	} else {
		fmt.Fprintf(c.out, "session status: %s\n", stored.Status)
		fmt.Fprintf(c.out, "messages: %d, tool calls: %d\n", stored.MessageCount, stored.ToolCallCount)
		fmt.Fprintf(c.out, "usage: input=%d output=%d cache_read=%d cache_write=%d reasoning=%d\n",
			stored.Usage.InputTokens,
			stored.Usage.OutputTokens,
			stored.Usage.CacheReadTokens,
			stored.Usage.CacheWriteTokens,
			stored.Usage.ReasoningTokens)
	}

	pending := c.pendingApprovals()
	fmt.Fprintf(c.out, "pending approvals: %d\n", len(pending))
	for _, request := range pending {
		fmt.Fprintf(c.out, "  %s: %s: %s\n",
			request.ID, request.ToolName, summarizeForStatus(request.Command, commandSummaryRunes))
	}
	running := "none"
	if renderer != nil {
		if tools := renderer.activeTools(); len(tools) > 0 {
			running = strings.Join(tools, ", ")
		}
	}
	fmt.Fprintf(c.out, "running tools: %s\n", running)
}

func (c *chatRuntime) commandModel(ctx context.Context, invocation command.Invocation, restartActor func(context.Context) error) (commandResult, error) {
	if len(invocation.Args) == 0 {
		fmt.Fprintf(c.out, "model: %s\n", c.modelSpec)
		return commandResult{action: commandHandled}, nil
	}
	if len(invocation.Args) != 1 {
		c.writeUsage(invocation)
		return commandResult{action: commandHandled}, nil
	}
	modelSpec := strings.TrimSpace(invocation.RawArgs)
	if modelSpec == c.modelSpec {
		fmt.Fprintf(c.out, "model: %s\n", c.modelSpec)
		return commandResult{action: commandHandled}, nil
	}
	if c.newRunner == nil {
		fmt.Fprintln(c.errOut, "error: model switching is unavailable")
		return commandResult{action: commandHandled}, nil
	}
	runner, err := c.newRunner(modelSpec)
	if err != nil {
		fmt.Fprintf(c.errOut, "error: cannot switch model: %v\n", err)
		return commandResult{action: commandHandled}, nil
	}
	previousRunner := c.runner
	previousSpec := c.modelSpec
	c.runner = runner
	c.modelSpec = modelSpec
	if restartActor != nil {
		if err := restartActor(ctx); err != nil {
			c.runner = previousRunner
			c.modelSpec = previousSpec
			return commandResult{}, err
		}
	}
	fmt.Fprintf(c.out, "model: %s\n", modelSpec)
	return commandResult{action: commandHandled}, nil
}

func (c *chatRuntime) commandSkills(ctx context.Context, invocation command.Invocation, actor *session.Actor) (commandResult, error) {
	if c.skills == nil {
		fmt.Fprintln(c.errOut, "error: skills are unavailable")
		return commandResult{action: commandHandled}, nil
	}
	if len(invocation.Args) == 0 {
		c.writeSkills()
		return commandResult{action: commandHandled}, nil
	}
	if len(invocation.Args) != 1 || !strings.EqualFold(invocation.Args[0], "reload") {
		c.writeUsage(invocation)
		return commandResult{action: commandHandled}, nil
	}
	if actor != nil && (actor.State() != session.StateIdle || actor.Pending() > 0) {
		fmt.Fprintln(c.errOut, "error: /skills reload is only available while idle; use /stop first")
		return commandResult{action: commandHandled}, nil
	}
	if err := c.runner.ReloadPrompt(ctx, c.sessionID); err != nil {
		return commandResult{}, c.printCommandError(ctx, err)
	}
	fmt.Fprintf(c.out, "skills reloaded: prompt snapshot rebuilt for session %s\n", c.sessionID)
	c.writeSkills()
	return commandResult{action: commandHandled}, nil
}

func (c *chatRuntime) writeSkills() {
	text, err := skillsListText(c.skills)
	if err != nil {
		fmt.Fprintf(c.errOut, "error: %v\n", err)
		return
	}
	fmt.Fprintln(c.out, text)
}

func (c *chatRuntime) commandMemory() {
	text, problems, err := memorySummaryText(c.memories)
	for _, problem := range problems {
		fmt.Fprintf(c.errOut, "error: %v\n", problem)
	}
	if err != nil || text == "" {
		return
	}
	fmt.Fprintln(c.out, text)
}

func (c *chatRuntime) commandCompact(ctx context.Context, actor *session.Actor) (commandResult, error) {
	var (
		compacted agent.CompactResult
		err       error
	)
	if actor != nil {
		compacted, err = actor.Compact(ctx)
	} else {
		compacted, err = c.runner.Compact(ctx, c.sessionID)
	}
	if err != nil {
		return commandResult{}, c.printCommandError(ctx, err)
	}
	previousSessionID := c.sessionID
	if compacted.SessionID != "" {
		c.sessionID = compacted.SessionID
	}
	text, note := compactSummaryText(compacted)
	if compacted.Compressed && previousSessionID != c.sessionID {
		c.clearApprovalSession(previousSessionID)
	}
	fmt.Fprintln(c.out, text)
	if note != "" {
		fmt.Fprintln(c.errOut, note)
	}
	return commandResult{action: commandHandled}, nil
}

func (c *chatRuntime) commandResume(ctx context.Context, invocation command.Invocation, switchSession func(context.Context, string) error) (commandResult, error) {
	if len(invocation.Args) != 1 {
		c.writeUsage(invocation)
		return commandResult{action: commandHandled}, nil
	}
	if switchSession == nil {
		fmt.Fprintln(c.errOut, "error: resume is unavailable")
		return commandResult{action: commandHandled}, nil
	}
	sessionID, _, err := resolveChatSession(ctx, c.store, invocation.Args[0], c.modelSpec)
	if err != nil {
		return commandResult{}, c.printCommandError(ctx, err)
	}
	if err := switchSession(ctx, sessionID); err != nil {
		return commandResult{}, err
	}
	fmt.Fprintf(c.out, "session: %s (resumed)\n", sessionID)
	return commandResult{action: commandHandled}, nil
}

func (c *chatRuntime) commandNew(ctx context.Context, invocation command.Invocation, switchSession func(context.Context, string) error) (commandResult, error) {
	if len(invocation.Args) > 0 {
		c.writeUsage(invocation)
		return commandResult{action: commandHandled}, nil
	}
	if switchSession == nil {
		fmt.Fprintln(c.errOut, "error: /new is unavailable")
		return commandResult{action: commandHandled}, nil
	}
	sessionID, err := newChatSession(ctx, c.store, c.modelSpec)
	if err != nil {
		return commandResult{}, c.printCommandError(ctx, err)
	}
	if c.audit != nil {
		if session, sessionErr := c.store.GetSession(ctx, sessionID); sessionErr == nil {
			c.audit.SessionStarted(session)
		}
	}
	if err := switchSession(ctx, sessionID); err != nil {
		return commandResult{}, err
	}
	fmt.Fprintf(c.out, "session: %s\n", sessionID)
	return commandResult{action: commandHandled}, nil
}

func (c *chatRuntime) commandApprove(ctx context.Context, invocation command.Invocation) {
	if c.broker == nil {
		c.writeApprovalUnavailable()
		return
	}
	if len(invocation.Args) > 2 {
		c.writeUsage(invocation)
		return
	}
	id, mode := "", ""
	switch len(invocation.Args) {
	case 1:
		arg := strings.ToLower(invocation.Args[0])
		if isApprovalMode(arg) {
			mode = arg
		} else {
			id = invocation.Args[0]
		}
	case 2:
		id = invocation.Args[0]
		mode = strings.ToLower(invocation.Args[1])
	}
	if mode != "" && !isApprovalMode(mode) {
		c.writeUsage(invocation)
		return
	}

	pending := c.pendingApprovals()
	if id == "" {
		selected, ok := c.selectPendingApproval(pending)
		if !ok {
			return
		}
		id = selected
	} else if !hasPendingApproval(pending, id) {
		fmt.Fprintf(c.errOut, "error: no pending approval %q\n", id)
		return
	}
	if mode == "" {
		mode = string(approval.DecisionOnce)
	}

	var err error
	switch mode {
	case string(approval.DecisionOnce), string(approval.DecisionSession):
		err = c.broker.Resolve(id, approval.Decision(mode))
	case string(approval.DecisionAlways):
		err = c.broker.Resolve(id, approval.DecisionAlways)
		if errors.Is(err, approval.ErrConfirmationRequired) {
			fmt.Fprintf(c.errOut, "approval %s: run /approve %s confirm to allow it for this process\n", id, id)
			return
		}
	case "confirm":
		err = c.broker.ConfirmAlways(ctx, id)
	}
	if err != nil {
		fmt.Fprintf(c.errOut, "error: %v\n", err)
	}
}

func (c *chatRuntime) commandDeny(invocation command.Invocation) {
	if c.broker == nil {
		c.writeApprovalUnavailable()
		return
	}
	if len(invocation.Args) > 1 {
		c.writeUsage(invocation)
		return
	}
	pending := c.pendingApprovals()
	id := ""
	if len(invocation.Args) == 1 {
		id = invocation.Args[0]
		if !hasPendingApproval(pending, id) {
			fmt.Fprintf(c.errOut, "error: no pending approval %q\n", id)
			return
		}
	} else {
		selected, ok := c.selectPendingApproval(pending)
		if !ok {
			return
		}
		id = selected
	}
	if err := c.broker.Resolve(id, approval.DecisionDeny); err != nil {
		fmt.Fprintf(c.errOut, "error: %v\n", err)
	}
}

func (c *chatRuntime) writeApprovalUnavailable() {
	fmt.Fprintln(c.errOut, "error: no approval frontend is active in this mode; dangerous commands fail closed")
}

func (c *chatRuntime) pendingApprovals() []approval.Request {
	if c.broker == nil {
		return nil
	}
	return c.broker.Pending()
}

func (c *chatRuntime) selectPendingApproval(pending []approval.Request) (string, bool) {
	switch len(pending) {
	case 0:
		fmt.Fprintln(c.errOut, "no pending approvals")
		return "", false
	case 1:
		return pending[0].ID, true
	default:
		fmt.Fprintln(c.errOut, "multiple approvals are pending; specify an approval id:")
		for _, request := range pending {
			fmt.Fprintf(c.errOut, "  %s: %s: %s\n",
				request.ID, request.ToolName, summarizeForStatus(request.Command, commandSummaryRunes))
		}
		return "", false
	}
}

func hasPendingApproval(pending []approval.Request, id string) bool {
	for _, request := range pending {
		if request.ID == id {
			return true
		}
	}
	return false
}

func isApprovalMode(value string) bool {
	switch value {
	case string(approval.DecisionOnce), string(approval.DecisionSession),
		string(approval.DecisionAlways), "confirm":
		return true
	default:
		return false
	}
}

func (c *chatRuntime) clearApprovalSession(sessionID string) {
	if c.broker != nil {
		c.broker.ClearSession(sessionID)
	}
}

func summarizeForStatus(value string, limit int) string {
	value = strings.Join(strings.Fields(value), " ")
	runes := []rune(value)
	if limit > 0 && len(runes) > limit {
		return string(runes[:limit]) + "..."
	}
	return value
}

func onOff(value bool) string {
	if value {
		return "on"
	}
	return "off"
}

func writeHelp(w io.Writer) {
	fmt.Fprintln(w, "Commands:")
	for _, spec := range command.Default().Specs() {
		fmt.Fprintf(w, "  %-46s %s\n", spec.Usage, spec.Summary)
	}
	fmt.Fprintf(w, "  %-46s %s\n", "/attach <path>", "Attach an image or UTF-8 text file to the next message")
	fmt.Fprintf(w, "  %-46s %s\n", "/<skill> [args]", "Apply an installed skill to this request")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Anything else is sent to the agent.")
}
