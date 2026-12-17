package gateway

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"shelton/internal/command"
)

// CommandOutcome tells the gateway what to do with an envelope after the
// command service has inspected it. Exactly one outcome is produced, so a line
// can never be executed both as a command and as a user message.
type CommandOutcome string

const (
	// CommandOutcomeMessage means the envelope is an ordinary user message and
	// must go through admission and the Runtime.
	CommandOutcomeMessage CommandOutcome = "message"
	// CommandOutcomeSkill means an unknown slash line resolved to an installed
	// skill. Text is the expanded message to submit through admission.
	CommandOutcomeSkill CommandOutcome = "skill"
	// CommandOutcomeHandled means the command service executed the command.
	CommandOutcomeHandled CommandOutcome = "handled"
	// CommandOutcomeRejected means the command was refused without effects.
	CommandOutcomeRejected CommandOutcome = "rejected"
)

// CommandRejection is the stable rejection vocabulary shared by CLI, Telegram
// and the Local API. Frontends map it to the same user-visible message and
// structured error code everywhere.
type CommandRejection string

const (
	CommandRejectionUnknownCommand   CommandRejection = "unknown_command"
	CommandRejectionAmbiguousCommand CommandRejection = "ambiguous_command"
	CommandRejectionInvalidArguments CommandRejection = "invalid_arguments"
	CommandRejectionInvalidEnvelope  CommandRejection = "invalid_envelope"
	CommandRejectionUnauthorized     CommandRejection = "unauthorized"
	CommandRejectionSessionBusy      CommandRejection = "session_busy"
	CommandRejectionUnsupported      CommandRejection = "unsupported"
	CommandRejectionNotFound         CommandRejection = "not_found"
	CommandRejectionRateLimited      CommandRejection = "rate_limited"
)

// CommandRequest is one verified envelope plus the principal and binding the
// gateway resolved for it. The envelope's own identity fields are treated as a
// claim that must agree with these verified values, never as authority.
type CommandRequest struct {
	Envelope  Envelope
	Principal Principal
	Binding   Binding
}

// CommandResult is the single action the caller should take. Message and Skill
// results are submitted as user messages; Handled carries the reply text;
// Rejected carries a stable reason and error code and must not be executed.
type CommandResult struct {
	Outcome     CommandOutcome
	Name        command.Name
	Invocation  command.Invocation
	Text        string
	Priority    int
	Bypass      bool
	Policy      command.RunningPolicy
	Rejection   CommandRejection
	ErrorCode   ErrorCode
	SessionKey  string
	PrincipalID string
	// RetryAfter is set only for a rate-limited rejection and tells the
	// frontend how long the sender should wait.
	RetryAfter time.Duration
}

// CommandHandler executes one registered command. It performs the effect and
// returns the reply text; policy, prioritisation and approval gating stay in the
// command service so every entry point behaves identically.
type CommandHandler interface {
	HandleCommand(ctx context.Context, request CommandRequest, invocation command.Invocation) (string, error)
}

// CommandHandlerFunc adapts a function to CommandHandler.
type CommandHandlerFunc func(ctx context.Context, request CommandRequest, invocation command.Invocation) (string, error)

// HandleCommand implements CommandHandler.
func (f CommandHandlerFunc) HandleCommand(ctx context.Context, request CommandRequest, invocation command.Invocation) (string, error) {
	return f(ctx, request, invocation)
}

// SkillExpander expands /<skill> [args] into a user message. found=false means
// the name is not an installed skill; the command service then rejects the line
// instead of letting it reach the model.
type SkillExpander interface {
	ExpandSkill(ctx context.Context, name, args string) (text string, found bool, err error)
}

// CommandSessionState is the runtime projection the command service needs to
// enforce idle-only policy.
type CommandSessionState struct {
	Running bool
	Queued  int
}

// Busy reports whether a turn or queued message makes the session non-idle.
func (s CommandSessionState) Busy() bool {
	return s.Running || s.Queued > 0
}

// CommandStateReader reads live session state. A nil reader makes idle-only
// commands fail closed instead of risking a mutation while a turn is running.
type CommandStateReader interface {
	CommandSessionState(ctx context.Context, sessionKey string) (CommandSessionState, error)
}

// InboundLimiter bounds ordinary user messages and skill expansions. It is
// consulted after the command has been classified, so registered commands and
// approval decisions are never throttled by message traffic.
type InboundLimiter interface {
	AllowInbound(channel, principalID string) InboundRateLimitDecision
}

// CommandAuditEvent is the redacted record of a security-relevant command
// refusal. It deliberately carries no message text, arguments or approval
// identifiers.
type CommandAuditEvent struct {
	Type        string
	Channel     string
	SessionKey  string
	PrincipalID string
	Rejection   CommandRejection
	ErrorCode   ErrorCode
}

// CommandAuditSink persists command refusals worth investigating. Implementations
// must be best-effort and must not block or fail the command path.
type CommandAuditSink interface {
	RecordCommandAudit(ctx context.Context, event CommandAuditEvent)
}

// CommandApproval is one pending approval bound to a session and principal.
// Both bindings are mandatory: an approval is never transferable to another
// chat or user.
type CommandApproval struct {
	ID          string
	SessionKey  string
	PrincipalID string
	ToolName    string
	Command     string
}

// CommandApprovalDecision is the result reported by approval.Service. The
// command service never decides an approval itself.
type CommandApprovalDecision struct {
	ApprovalID           string
	Decision             string
	ConfirmationRequired bool
}

// ApprovalGate is the consumer-side view of approval.Service. ResolveApproval
// receives the verified session key and principal id so the implementation can
// reject a decision that does not belong to them atomically, even if a pending
// list was stale.
type ApprovalGate interface {
	PendingApprovals(ctx context.Context, sessionKey string) ([]CommandApproval, error)
	ResolveApproval(ctx context.Context, sessionKey, principalID, approvalID, decision string) (CommandApprovalDecision, error)
}

// ApprovalPrompt is the display data for one approval request.
type ApprovalPrompt struct {
	ApprovalID  string
	SessionKey  string
	PrincipalID string
	ToolName    string
	Command     string
}

// ApprovalPresenter formats approval prompts and resolutions for a channel. It
// is presentation only: it never decides, mutates or interprets an approval.
type ApprovalPresenter interface {
	FormatApprovalRequest(prompt ApprovalPrompt) string
	FormatApprovalResolution(decision CommandApprovalDecision) string
}

// DefaultApprovalPresenter renders the channel-neutral approval text. Channels
// with richer capabilities may substitute their own presenter without changing
// any command or approval semantics.
type DefaultApprovalPresenter struct{}

// FormatApprovalRequest implements ApprovalPresenter.
func (DefaultApprovalPresenter) FormatApprovalRequest(prompt ApprovalPrompt) string {
	var out strings.Builder
	fmt.Fprintf(&out, "Approval %s requested", prompt.ApprovalID)
	if tool := strings.TrimSpace(prompt.ToolName); tool != "" {
		fmt.Fprintf(&out, " for %s", sanitizeInboxText(tool, 64))
	}
	if cmd := strings.TrimSpace(prompt.Command); cmd != "" {
		fmt.Fprintf(&out, ": %s", truncateRunes(sanitizeInboxText(cmd, 1024), 200))
	}
	return out.String()
}

// FormatApprovalResolution implements ApprovalPresenter.
func (DefaultApprovalPresenter) FormatApprovalResolution(decision CommandApprovalDecision) string {
	if decision.ConfirmationRequired {
		return fmt.Sprintf("Reply /approve %s confirm to persist this command.",
			decision.ApprovalID)
	}
	return fmt.Sprintf("Approval %s: %s.", decision.ApprovalID, decision.Decision)
}

// CommandServiceOptions configures the unified command layer.
type CommandServiceOptions struct {
	// Registry defaults to command.Default().
	Registry *command.Registry
	// Handlers implements commands that need runtime effects. The service owns
	// /help, /approve and /deny so their semantics cannot fork per channel.
	Handlers map[command.Name]CommandHandler
	// Skills enables /<skill> fallback for unknown slash commands.
	Skills SkillExpander
	// Approvals is the only path to approval.Service.
	Approvals ApprovalGate
	// Presenter defaults to DefaultApprovalPresenter.
	Presenter ApprovalPresenter
	// State is required for idle-only commands; nil fails them closed.
	State CommandStateReader
	// Limiter bounds ordinary messages and skills. Nil disables rate limiting.
	Limiter InboundLimiter
	// Audit records unauthorized and rate-limited refusals. Nil disables the
	// audit hook; command semantics are unchanged.
	Audit CommandAuditSink
	// HelpSuffix is appended to /help after the shared command list. Channels
	// use it to explain command differences without forking the registry; it
	// never changes which commands exist.
	HelpSuffix string
	// AvailableCommands optionally limits /help to commands this channel can
	// execute. Empty keeps the full registry for compatibility.
	AvailableCommands []command.Name
}

// CommandService parses and dispatches commands for every frontend. It owns
// running policy, priority and approval binding, but not execution: handlers
// call the runtime, and approvals remain authoritative in approval.Service.
type CommandService struct {
	registry   *command.Registry
	handlers   map[command.Name]CommandHandler
	skills     SkillExpander
	approvals  ApprovalGate
	presenter  ApprovalPresenter
	state      CommandStateReader
	limiter    InboundLimiter
	audit      CommandAuditSink
	helpSuffix string
	available  map[command.Name]bool
}

// NewCommandService validates options and applies channel-neutral defaults.
func NewCommandService(options CommandServiceOptions) (*CommandService, error) {
	const op = "gateway.command_service"
	registry := options.Registry
	if registry == nil {
		registry = command.Default()
	}
	presenter := options.Presenter
	if presenter == nil {
		presenter = DefaultApprovalPresenter{}
	}
	handlers := make(map[command.Name]CommandHandler, len(options.Handlers))
	for name, handler := range options.Handlers {
		if handler == nil {
			return nil, NewError(ErrorCodeInternal, op,
				fmt.Sprintf("command handler for %q is nil", name))
		}
		handlers[name] = handler
	}
	var available map[command.Name]bool
	if len(options.AvailableCommands) > 0 {
		available = make(map[command.Name]bool, len(options.AvailableCommands))
		for _, name := range options.AvailableCommands {
			available[name] = true
		}
	}
	return &CommandService{
		registry:   registry,
		handlers:   handlers,
		skills:     options.Skills,
		approvals:  options.Approvals,
		presenter:  presenter,
		state:      options.State,
		limiter:    options.Limiter,
		audit:      options.Audit,
		helpSuffix: strings.TrimSpace(options.HelpSuffix),
		available:  available,
	}, nil
}

// PresentApprovalRequest formats one approval request with the configured
// presenter. It does not record or decide anything.
func (s *CommandService) PresentApprovalRequest(prompt ApprovalPrompt) string {
	return s.presenter.FormatApprovalRequest(prompt)
}

// HelpText renders the shared help output from the registry. Every channel
// shows the same command list and usage.
func (s *CommandService) HelpText() string {
	var out strings.Builder
	out.WriteString("Shelton commands:")
	for _, spec := range s.registry.Specs() {
		if s.available != nil && !s.available[spec.Name] {
			continue
		}
		fmt.Fprintf(&out, "\n%s - %s", spec.Usage, spec.Summary)
	}
	out.WriteString("\n/<skill> [args] - apply an installed skill")
	if s.helpSuffix != "" {
		out.WriteString("\n\n")
		out.WriteString(s.helpSuffix)
	}
	return out.String()
}

// Execute classifies one verified envelope and performs at most one action.
// Semantic refusals are returned as CommandOutcomeRejected results so callers
// can reply identically; infrastructure failures are returned as errors.
func (s *CommandService) Execute(ctx context.Context, request CommandRequest) (CommandResult, error) {
	result, err := s.execute(ctx, request)
	if err == nil && ctx != nil && s.audit != nil &&
		result.Outcome == CommandOutcomeRejected {
		switch result.Rejection {
		case CommandRejectionUnauthorized, CommandRejectionRateLimited:
			s.audit.RecordCommandAudit(ctx, CommandAuditEvent{
				Type:        "gateway.command.rejected",
				Channel:     request.Envelope.Origin.Channel,
				SessionKey:  result.SessionKey,
				PrincipalID: result.PrincipalID,
				Rejection:   result.Rejection,
				ErrorCode:   result.ErrorCode,
			})
		}
	}
	return result, err
}

func (s *CommandService) execute(ctx context.Context, request CommandRequest) (CommandResult, error) {
	const op = "gateway.command_service"
	if ctx == nil {
		return CommandResult{}, NewError(ErrorCodeInternal, op, "context is nil")
	}
	if err := request.Envelope.Validate(); err != nil {
		return CommandResult{}, err
	}
	if err := request.Principal.Validate(); err != nil {
		return CommandResult{}, err
	}
	if err := request.Binding.Validate(); err != nil {
		return CommandResult{}, err
	}
	base := CommandResult{
		SessionKey:  request.Binding.SessionKey,
		PrincipalID: request.Principal.ID,
		Priority:    InboxPriorityCommand,
		Bypass:      true,
	}
	if result, ok := rejectCommandIdentity(request, base); !ok {
		return result, nil
	}

	text := strings.TrimSpace(request.Envelope.Content.Text)
	invocation, err := s.registry.Parse(text)
	if err != nil {
		var unknown *command.UnknownCommandError
		var ambiguous *command.AmbiguousCommandError
		switch {
		case errors.Is(err, command.ErrNotCommand):
			if request.Envelope.Kind == KindCommand ||
				request.Envelope.Kind == KindApprovalDecision {
				base.Outcome = CommandOutcomeRejected
				base.Rejection = CommandRejectionInvalidEnvelope
				base.ErrorCode = ErrorCodeInvalidEnvelope
				base.Text = "A command envelope must contain a slash command."
				return base, nil
			}
			base.Outcome = CommandOutcomeMessage
			base.Text = text
			base.Priority = InboxPriorityMessage
			base.Bypass = false
			return s.limitInbound(request, base), nil
		case errors.As(err, &unknown):
			return s.expandSkill(ctx, request, text, unknown.Name, base)
		case errors.As(err, &ambiguous):
			base.Outcome = CommandOutcomeRejected
			base.Name = command.Name(ambiguous.Prefix)
			base.Rejection = CommandRejectionAmbiguousCommand
			base.ErrorCode = ErrorCodeInvalidEnvelope
			base.Text = fmt.Sprintf("Command /%s is ambiguous.", ambiguous.Prefix)
			return base, nil
		default:
			return CommandResult{}, WrapError(ErrorCodeInternal, op,
				"parse command", err)
		}
	}

	base.Name = invocation.Name
	base.Invocation = invocation
	base.Policy = invocation.Spec.Policy
	base.Priority = CommandInboxPriority(invocation.Name)

	if invocation.Spec.Policy == command.PolicyIdleOnly {
		if result, ok, err := s.checkIdle(ctx, request, invocation, base); err != nil {
			return CommandResult{}, err
		} else if !ok {
			return result, nil
		}
	}

	switch invocation.Name {
	case command.NameHelp:
		base.Outcome = CommandOutcomeHandled
		base.Text = s.HelpText()
		return base, nil
	case command.NameApprove, command.NameDeny:
		return s.handleApproval(ctx, request, invocation, base)
	}

	handler := s.handlers[invocation.Name]
	if handler == nil {
		base.Outcome = CommandOutcomeRejected
		base.Rejection = CommandRejectionUnsupported
		base.ErrorCode = ErrorCodeUnsupported
		base.Text = fmt.Sprintf("/%s is not available on this channel.", invocation.Name)
		return base, nil
	}
	reply, err := handler.HandleCommand(ctx, request, invocation)
	if err != nil {
		return CommandResult{}, commandDependencyError("command handler failed", err)
	}
	base.Outcome = CommandOutcomeHandled
	base.Text = reply
	return base, nil
}

// rejectCommandIdentity checks that the envelope agrees with the verified
// principal and binding. ok=false means a rejection result was produced.
func rejectCommandIdentity(request CommandRequest, base CommandResult) (CommandResult, bool) {
	envelope := request.Envelope
	mismatch := ""
	internalOrigin := envelope.Origin.ChannelKind == ChannelInternal
	switch {
	case envelope.Direction == DirectionOutbound:
		mismatch = "outbound envelopes do not carry commands"
	case request.Binding.Status != BindingActive:
		mismatch = "binding is not active"
	case request.Principal.Status != "" && request.Principal.Status != PrincipalActive:
		mismatch = "principal is not active"
	case envelope.Principal.ID != request.Principal.ID:
		mismatch = "envelope principal does not match the verified principal"
	case envelope.Target.BindingID != request.Binding.ID &&
		!(internalOrigin && envelope.Target.BindingID == ""):
		mismatch = "envelope binding does not match the resolved binding"
	case envelope.Target.SessionKey != request.Binding.SessionKey:
		mismatch = "envelope session does not match the resolved binding"
	case !internalOrigin && envelope.Origin.Channel != request.Binding.Channel:
		mismatch = "envelope channel does not match the resolved binding"
	case request.Binding.Mode == BindingIsolated &&
		request.Binding.PrincipalID != request.Principal.ID:
		mismatch = "binding belongs to another principal"
	}
	if mismatch == "" {
		if err := validatePrincipalForOrigin(request.Principal, envelope.Origin); err != nil {
			mismatch = "principal is not valid for this origin"
		}
	}
	if mismatch == "" {
		return base, true
	}
	base.Outcome = CommandOutcomeRejected
	base.Rejection = CommandRejectionUnauthorized
	base.ErrorCode = ErrorCodeUnauthorized
	base.Text = "Command is not authorized for this session."
	return base, false
}

func (s *CommandService) checkIdle(ctx context.Context, request CommandRequest,
	invocation command.Invocation, base CommandResult,
) (CommandResult, bool, error) {
	if s.state == nil {
		base.Outcome = CommandOutcomeRejected
		base.Rejection = CommandRejectionUnsupported
		base.ErrorCode = ErrorCodeUnsupported
		base.Text = fmt.Sprintf("/%s is not available because session state is unavailable.",
			invocation.Name)
		return base, false, nil
	}
	state, err := s.state.CommandSessionState(ctx, request.Binding.SessionKey)
	if err != nil {
		return CommandResult{}, false, commandDependencyError("read session state", err)
	}
	if state.Busy() {
		base.Outcome = CommandOutcomeRejected
		base.Rejection = CommandRejectionSessionBusy
		base.ErrorCode = ErrorCodeInvalidTransition
		base.Text = fmt.Sprintf("The session is busy. Send /stop before /%s.",
			invocation.Name)
		return base, false, nil
	}
	return base, true, nil
}

func (s *CommandService) expandSkill(ctx context.Context, request CommandRequest,
	text, unknownName string, base CommandResult,
) (CommandResult, error) {
	name, args, ok := splitSkill(text)
	if !ok || name == "" {
		name = unknownName
	}
	if s.skills == nil || name == "" {
		return rejectUnknownCommand(name, base), nil
	}
	expanded, found, err := s.skills.ExpandSkill(ctx, name, args)
	if err != nil {
		return CommandResult{}, commandDependencyError("expand skill command", err)
	}
	if !found {
		return rejectUnknownCommand(name, base), nil
	}
	base.Outcome = CommandOutcomeSkill
	base.Name = command.Name(name)
	base.Text = expanded
	base.Priority = InboxPriorityMessage
	base.Bypass = false
	return s.limitInbound(request, base), nil
}

// limitInbound applies the per-principal/per-channel budget to ordinary
// messages and skills only. The caller has already verified the identity and
// binding, so channel and principal come from trusted values.
func (s *CommandService) limitInbound(request CommandRequest, base CommandResult) CommandResult {
	if s.limiter == nil {
		return base
	}
	decision := s.limiter.AllowInbound(request.Envelope.Origin.Channel,
		request.Principal.ID)
	if decision.Allowed {
		return base
	}
	retryAfter := decision.RetryAfter
	if retryAfter < time.Second {
		retryAfter = time.Second
	}
	retryAfter = retryAfter.Round(time.Second)
	base.Outcome = CommandOutcomeRejected
	base.Rejection = CommandRejectionRateLimited
	base.ErrorCode = ErrorCodeRateLimited
	base.Text = fmt.Sprintf("Too many messages. Try again in %s.", retryAfter)
	base.Priority = InboxPriorityMessage
	base.Bypass = false
	base.RetryAfter = retryAfter
	return base
}

func rejectUnknownCommand(name string, base CommandResult) CommandResult {
	base.Outcome = CommandOutcomeRejected
	base.Name = command.Name(name)
	base.Rejection = CommandRejectionUnknownCommand
	base.ErrorCode = ErrorCodeNotFound
	base.Text = fmt.Sprintf("Unknown command /%s. Send /help for available commands.", name)
	return base
}

// commandDependencyError preserves structured gateway errors returned by
// handlers, state readers and approval gates (for example a Broker refusal),
// and wraps anything else as an internal failure.
func commandDependencyError(message string, err error) error {
	var gatewayErr *Error
	if errors.As(err, &gatewayErr) {
		return err
	}
	return WrapError(ErrorCodeInternal, "gateway.command_service", message, err)
}

// CommandInboxPriority maps a command to the documented inbox priority:
// approvals and stop first, read-only status/help next, other commands after.
func CommandInboxPriority(name command.Name) int {
	switch name {
	case command.NameApprove, command.NameDeny, command.NameStop:
		return InboxPriorityApproval
	case command.NameStatus, command.NameHelp:
		return InboxPriorityStatus
	default:
		return InboxPriorityCommand
	}
}

func (s *CommandService) handleApproval(ctx context.Context, request CommandRequest,
	invocation command.Invocation, base CommandResult,
) (CommandResult, error) {
	if s.approvals == nil {
		base.Outcome = CommandOutcomeRejected
		base.Rejection = CommandRejectionUnsupported
		base.ErrorCode = ErrorCodeUnsupported
		base.Text = fmt.Sprintf("/%s is not available on this channel.", invocation.Name)
		return base, nil
	}
	pending, err := s.approvals.PendingApprovals(ctx, request.Binding.SessionKey)
	if err != nil {
		return CommandResult{}, commandDependencyError("load pending approvals", err)
	}

	deny := invocation.Name == command.NameDeny
	id, decision, problem := parseApprovalArgs(invocation.RawArgs, deny)
	if problem != "" {
		base.Outcome = CommandOutcomeRejected
		base.Rejection = CommandRejectionInvalidArguments
		base.ErrorCode = ErrorCodeInvalidEnvelope
		base.Text = problem
		return base, nil
	}

	eligible := make([]CommandApproval, 0, len(pending))
	for _, item := range pending {
		if strings.TrimSpace(item.ID) == "" {
			continue
		}
		if item.SessionKey != request.Binding.SessionKey ||
			item.PrincipalID != request.Principal.ID {
			continue
		}
		eligible = append(eligible, item)
	}
	if len(eligible) == 0 {
		base.Outcome = CommandOutcomeRejected
		base.Rejection = CommandRejectionNotFound
		base.ErrorCode = ErrorCodeNotFound
		base.Text = "There is no pending approval for this session."
		return base, nil
	}
	if id == "" {
		if len(eligible) != 1 {
			base.Outcome = CommandOutcomeRejected
			base.Rejection = CommandRejectionInvalidArguments
			base.ErrorCode = ErrorCodeInvalidEnvelope
			base.Text = "More than one approval is pending; include the approval id."
			return base, nil
		}
		id = eligible[0].ID
	} else if !containsApprovalID(eligible, id) {
		base.Outcome = CommandOutcomeRejected
		base.Rejection = CommandRejectionNotFound
		base.ErrorCode = ErrorCodeNotFound
		base.Text = "No pending approval with that id belongs to this session."
		if containsApprovalID(pending, id) {
			// The id exists but is bound to another session or principal.
			// Keep the user-facing text identical to avoid enumeration while
			// recording the security-relevant code for logs and metrics.
			base.Rejection = CommandRejectionUnauthorized
			base.ErrorCode = ErrorCodeUnauthorized
		}
		return base, nil
	}

	resolved, err := s.approvals.ResolveApproval(ctx, request.Binding.SessionKey,
		request.Principal.ID, id, decision)
	if err != nil {
		return CommandResult{}, commandDependencyError("resolve approval", err)
	}
	if strings.TrimSpace(resolved.ApprovalID) == "" {
		resolved.ApprovalID = id
	}
	if strings.TrimSpace(resolved.Decision) == "" {
		resolved.Decision = decision
	}
	base.Outcome = CommandOutcomeHandled
	base.Text = s.presenter.FormatApprovalResolution(resolved)
	return base, nil
}

// parseApprovalArgs mirrors the documented CLI grammar. It returns a
// user-facing problem message instead of an error for invalid input so every
// channel renders the same refusal.
func parseApprovalArgs(rawArgs string, deny bool) (id, decision, problem string) {
	fields := strings.Fields(rawArgs)
	if deny {
		if len(fields) > 1 {
			return "", "", "usage: /deny [id]"
		}
		if len(fields) == 1 {
			id = fields[0]
		}
		return id, "deny", ""
	}
	if len(fields) > 2 {
		return "", "", "usage: /approve [id] [once|session|always|confirm]"
	}
	decision = "once"
	switch len(fields) {
	case 1:
		if isApprovalDecision(fields[0]) {
			decision = strings.ToLower(fields[0])
		} else {
			id = fields[0]
		}
	case 2:
		id = fields[0]
		decision = strings.ToLower(fields[1])
	}
	if !isApprovalDecision(decision) {
		return "", "", fmt.Sprintf("Unsupported approval decision %q.", decision)
	}
	return id, decision, ""
}

func containsApprovalID(pending []CommandApproval, id string) bool {
	for _, item := range pending {
		if item.ID == id {
			return true
		}
	}
	return false
}
