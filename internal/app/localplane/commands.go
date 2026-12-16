package localplane

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"shelton/internal/app/ops"
	"shelton/internal/approval"
	"shelton/internal/command"
	"shelton/internal/config"
	"shelton/internal/gateway"
	memorystore "shelton/internal/memory"
	"shelton/internal/model"
	skillstore "shelton/internal/skill"
)

// SubmitResult is the stable identity returned after a message submission.
const commandSummaryRunes = 400

type SubmitResult struct {
	SessionID string
	Queued    bool
}

type PendingApprovalView struct {
	ID, ToolName, Command string
}

type StatusView struct {
	SessionID, Key, Workspace, State, Status, Model string
	Messages                                        int
	QueueMode                                       bool
	Queued                                          int
	PendingApprovals                                []PendingApprovalView
}

type ResolveView struct {
	SessionID, SessionKey, Status string
}

type BudgetView struct {
	MaxTokensPerTurn  int
	TokensDisabled    bool
	MaxCostPerSession float64
	CostDisabled      bool
	LastTurnStatus    string
	LastTurnUsage     model.Usage
	ConversationUsage model.Usage
	Context           *model.SessionContextInfo
}

// Host is the consumer-side port implemented by the composition root.
type Host struct {
	Config         func() *config.Config
	Paths          config.Paths
	PrincipalStore gateway.PrincipalStore
	BindingStore   gateway.BindingStore
	Limits         func() ops.ControlPlaneLimits
	Skills         func() *skillstore.Manager
	Memories       func() *memorystore.Manager
	Audit          gateway.CommandAuditSink

	SessionDeleting func(key string) bool
	LookupSession   func(key string) (running bool, pending int, queueMode bool, sessionID string, known map[string]struct{}, ok bool)
	PublicSessionID func(ctx context.Context, key string) string
	Submit          func(ctx context.Context, key, text string, queue bool) (SubmitResult, error)
	NewSession      func(ctx context.Context, key string) (string, error)
	Interrupt       func(ctx context.Context, key string) (bool, error)
	SessionStatus   func(ctx context.Context, key string) (StatusView, error)
	ResolveSession  func(ctx context.Context, id string) (ResolveView, error)
	BudgetStatus    func(ctx context.Context, key string) (BudgetView, error)
	SearchSessions  func(ctx context.Context, query model.SessionSearchQuery) (model.SessionSearchResult, error)
	ListSessions    func(ctx context.Context, query model.SessionListQuery) (model.SessionListResult, error)
	SessionContext  func(ctx context.Context, key string) (string, error)
	ExpandSkill     func(ctx context.Context, line string) (string, bool, error)
	QueueCommand    func(ctx context.Context, key, rawArgs string, effect *Effect) (string, error)
	CompactCommand  func(ctx context.Context, key string, effect *Effect) (string, error)
	SessionModel    func(ctx context.Context, key string) (string, error)
	SwitchModel     func(ctx context.Context, key, spec string) (string, error)
	ReloadSkills    func(ctx context.Context, key string) (string, error)
	RunDoctor       func(ctx context.Context, home, profile string) (ops.DoctorReport, error)
	ReadLogs        func(home, configured string, limit int) (string, []string, error)

	PendingApprovals       func() []approval.Request
	LookupApprovalSessions func(key string) (map[string]struct{}, bool)
	ResolveDecision        func(id string, decision approval.Decision) error
	ConfirmAlways          func(ctx context.Context, id string) error
	ClearSession           func(sessionID string)
}

type CommandResponse struct {
	Key          string
	SessionID    string
	Outcome      string
	Name         string
	Text         string
	Rejection    string
	ErrorCode    string
	QueueMode    bool
	Queued       bool
	RetryAfterMS int64
}

// CommandPlane converts a local input into the shared Envelope/CommandService path.
type CommandPlane struct {
	host       Host
	channel    *gateway.LocalChannel
	principals gateway.PrincipalResolver
	bindings   gateway.BindingResolver
	gate       gateway.ApprovalGate
	service    *gateway.CommandService
	limiter    *gateway.InboundRateLimiter
}

func NewCommandPlane(host Host) (*CommandPlane, error) {
	channel, err := gateway.NewLocalChannel(gateway.LocalChannelOptions{})
	if err != nil {
		return nil, GatewayToModelError("app.local_command", err)
	}
	principals, err := gateway.NewStorePrincipalResolver(gateway.StorePrincipalResolverOptions{Store: host.PrincipalStore})
	if err != nil {
		return nil, GatewayToModelError("app.local_command", err)
	}
	cfg := host.Config()
	workspace := ""
	if cfg != nil {
		workspace = strings.TrimSpace(cfg.Agent.Workspace)
	}
	bindings, err := gateway.NewStoreBindingResolver(gateway.StoreBindingResolverOptions{
		Store: host.BindingStore,
		Policy: func(_ gateway.Principal, origin gateway.Origin) (gateway.BindingPolicy, error) {
			return gateway.BindingPolicy{SessionKey: origin.Peer, AgentProfile: "default", Workspace: workspace}, nil
		},
	})
	if err != nil {
		return nil, GatewayToModelError("app.local_command", err)
	}
	limiter, err := gateway.NewInboundRateLimiter(host.Limits().LimiterOptions())
	if err != nil {
		return nil, GatewayToModelError("app.local_command", err)
	}
	plane := &CommandPlane{host: host, channel: channel, principals: principals, bindings: bindings, limiter: limiter}
	plane.gate = &ApprovalGate{
		Pending:         host.PendingApprovals,
		Lookup:          host.LookupApprovalSessions,
		ResolveDecision: host.ResolveDecision,
		ConfirmAlways:   host.ConfirmAlways,
	}
	service, err := gateway.NewCommandService(gateway.CommandServiceOptions{
		Handlers: map[command.Name]gateway.CommandHandler{
			command.NameNew:      gateway.CommandHandlerFunc(plane.handleNew),
			command.NameStop:     gateway.CommandHandlerFunc(plane.handleStop),
			command.NameStatus:   gateway.CommandHandlerFunc(plane.handleStatus),
			command.NameSession:  gateway.CommandHandlerFunc(plane.handleSession),
			command.NameBudget:   gateway.CommandHandlerFunc(plane.handleBudget),
			command.NameDoctor:   gateway.CommandHandlerFunc(plane.handleDoctor),
			command.NameLogs:     gateway.CommandHandlerFunc(plane.handleLogs),
			command.NameFind:     gateway.CommandHandlerFunc(plane.handleFind),
			command.NameSessions: gateway.CommandHandlerFunc(plane.handleSessions),
			command.NameResume:   gateway.CommandHandlerFunc(plane.handleResume),
			command.NameQueue:    gateway.CommandHandlerFunc(plane.handleQueue),
			command.NameCompact:  gateway.CommandHandlerFunc(plane.handleCompact),
			command.NameModel:    gateway.CommandHandlerFunc(plane.HandleModel),
			command.NameSkills:   gateway.CommandHandlerFunc(plane.HandleSkills),
			command.NameMemory:   gateway.CommandHandlerFunc(plane.HandleMemory),
		},
		Skills: SkillExpander{Expand: func(ctx context.Context, name, args string) (string, bool, error) {
			m := host.Skills()
			if m == nil {
				return "", false, nil
			}
			return m.Command(name, args)
		}},
		Approvals: plane.gate,
		State: CommandState{Lookup: func(key string) (bool, int, bool) {
			running, pending, _, _, _, ok := host.LookupSession(key)
			return running, pending, ok
		}},
		Limiter:    limiter,
		Audit:      host.Audit,
		HelpSuffix: "/resume and /exit are only available in standalone chat.",
		AvailableCommands: []command.Name{
			command.NameNew, command.NameStop, command.NameStatus, command.NameSession,
			command.NameBudget, command.NameDoctor, command.NameLogs, command.NameFind,
			command.NameSessions, command.NameResume, command.NameQueue,
			command.NameCompact, command.NameModel, command.NameSkills, command.NameMemory,
			command.NameApprove, command.NameDeny, command.NameHelp,
		},
	})
	if err != nil {
		return nil, GatewayToModelError("app.local_command", err)
	}
	plane.service = service
	return plane, nil
}

func (p *CommandPlane) Command(ctx context.Context, key, text string, queue bool) (CommandResponse, error) {
	if ctx == nil {
		return CommandResponse{}, model.NewError(model.CodeInternal, "app.local_command", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return CommandResponse{}, model.WrapError(model.CodeCanceled, "app.local_command", err)
	}
	if p.host.SessionDeleting(key) {
		return CommandResponse{}, sessionDeletingError()
	}
	inbound, err := p.channel.Inbound(gateway.LocalInbound{SessionKey: key, Text: text})
	if err != nil {
		return CommandResponse{}, GatewayToModelError("app.local_command", err)
	}
	principal, err := p.principals.Resolve(ctx, inbound.Claims, inbound.Origin)
	if err != nil {
		return CommandResponse{}, GatewayToModelError("app.local_command", err)
	}
	binding, err := p.bindings.Resolve(ctx, principal, inbound.Origin)
	if err != nil {
		return CommandResponse{}, GatewayToModelError("app.local_command", err)
	}
	if binding.SessionKey != inbound.Origin.Peer {
		return CommandResponse{}, model.NewError(model.CodeForbidden, "app.local_command", "resolved binding would change the requested local session key")
	}
	if p.host.SessionDeleting(binding.SessionKey) {
		return CommandResponse{}, sessionDeletingError()
	}
	envelope, err := gateway.NewInboundEnvelope(inbound, principal, binding)
	if err != nil {
		return CommandResponse{}, GatewayToModelError("app.local_command", err)
	}
	effect := &Effect{}
	result, err := p.Execute(ctx, gateway.CommandRequest{Envelope: envelope, Principal: principal, Binding: binding}, effect)
	if err != nil {
		return CommandResponse{}, GatewayToModelError("app.local_command", err)
	}
	response := CommandResponse{
		Key: binding.SessionKey, Outcome: string(result.Outcome), Name: string(result.Name),
		Text: result.Text, Rejection: string(result.Rejection), ErrorCode: string(result.ErrorCode),
	}
	if result.RetryAfter > 0 {
		response.RetryAfterMS = result.RetryAfter.Milliseconds()
	}
	switch result.Outcome {
	case gateway.CommandOutcomeMessage, gateway.CommandOutcomeSkill:
		submitted, err := p.host.Submit(ctx, binding.SessionKey, result.Text, queue)
		if err != nil {
			return CommandResponse{}, err
		}
		response.SessionID = submitted.SessionID
		response.Queued = submitted.Queued
	case gateway.CommandOutcomeHandled:
		response.SessionID = effect.SessionID
		response.Queued = effect.Queued
	}
	if _, _, queueMode, _, _, ok := p.host.LookupSession(binding.SessionKey); ok {
		response.QueueMode = queueMode
	}
	if effect.QueueMode != nil {
		response.QueueMode = *effect.QueueMode
	}
	if publicID := p.host.PublicSessionID(ctx, binding.SessionKey); publicID != "" {
		response.SessionID = publicID
	} else if response.SessionID == "" && response.Outcome != string(gateway.CommandOutcomeRejected) {
		if _, _, _, sid, _, ok := p.host.LookupSession(binding.SessionKey); ok {
			response.SessionID = sid
		}
	}
	return response, nil
}

// Execute runs the shared command service with verified identity and effect.
func (p *CommandPlane) Execute(ctx context.Context, request gateway.CommandRequest, effect *Effect) (gateway.CommandResult, error) {
	if effect == nil {
		effect = &Effect{}
	}
	ctx = WithEffect(ctx, effect)
	ctx = WithApprovalPrincipal(ctx, request.Principal.ID)
	return p.service.Execute(ctx, request)
}

func (p *CommandPlane) handleNew(ctx context.Context, request gateway.CommandRequest, invocation command.Invocation) (string, error) {
	if len(invocation.Args) > 0 {
		return "usage: /new", nil
	}
	sessionID, err := p.host.NewSession(ctx, request.Binding.SessionKey)
	if err != nil {
		return "", err
	}
	if effect := EffectFromContext(ctx); effect != nil {
		effect.SessionID = sessionID
	}
	return "new session: " + sessionID, nil
}

func (p *CommandPlane) handleStop(ctx context.Context, request gateway.CommandRequest, _ command.Invocation) (string, error) {
	stopped, err := p.host.Interrupt(ctx, request.Binding.SessionKey)
	if err != nil {
		return "", err
	}
	if _, _, _, sid, _, ok := p.host.LookupSession(request.Binding.SessionKey); ok {
		if effect := EffectFromContext(ctx); effect != nil {
			effect.SessionID = sid
		}
	}
	if stopped {
		return "stopping the current turn...", nil
	}
	return "nothing is running", nil
}

func (p *CommandPlane) handleStatus(ctx context.Context, request gateway.CommandRequest, _ command.Invocation) (string, error) {
	status, err := p.host.SessionStatus(ctx, request.Binding.SessionKey)
	if err != nil {
		return "", err
	}
	if effect := EffectFromContext(ctx); effect != nil {
		effect.SessionID = status.SessionID
	}
	var out strings.Builder
	fmt.Fprintf(&out, "session: %s\n", status.SessionID)
	fmt.Fprintf(&out, "state: %s\n", status.State)
	fmt.Fprintf(&out, "queue mode: %s\n", onOff(status.QueueMode))
	fmt.Fprintf(&out, "queued: %d\n", status.Queued)
	fmt.Fprintf(&out, "model: %s\n", status.Model)
	fmt.Fprintf(&out, "session status: %s\n", status.Status)
	fmt.Fprintf(&out, "messages: %d\n", status.Messages)
	fmt.Fprintf(&out, "pending approvals: %d\n", len(status.PendingApprovals))
	for _, pending := range status.PendingApprovals {
		fmt.Fprintf(&out, "  %s: %s: %s\n", pending.ID, pending.ToolName,
			summarizeForStatus(pending.Command, commandSummaryRunes))
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

func (p *CommandPlane) handleDoctor(ctx context.Context, request gateway.CommandRequest, invocation command.Invocation) (string, error) {
	if len(invocation.Args) > 0 {
		return "usage: /doctor", nil
	}
	if !PrivateOnlyAllowed(request) {
		return "/doctor is only available in private chats.", nil
	}
	cfg := p.host.Config()
	report, err := p.host.RunDoctor(ctx, p.host.Paths.HomeDir, p.host.Paths.Profile)
	if err != nil {
		return "", err
	}
	_ = cfg
	var out strings.Builder
	fmt.Fprintf(&out, "doctor: profile=%s checks=%d\n", report.Profile, len(report.Checks))
	for _, check := range report.Checks {
		fmt.Fprintf(&out, "  %-16s %-5s %s\n", check.Name, check.Status, check.Detail)
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

func (p *CommandPlane) handleLogs(ctx context.Context, request gateway.CommandRequest, invocation command.Invocation) (string, error) {
	if !PrivateOnlyAllowed(request) {
		return "/logs is only available in private chats.", nil
	}
	if len(invocation.Args) > 1 {
		return "usage: /logs [lines]", nil
	}
	limit := 40
	if len(invocation.Args) == 1 {
		parsed, err := strconv.Atoi(invocation.Args[0])
		if err != nil || parsed <= 0 {
			return "usage: /logs [lines]", nil
		}
		limit = parsed
	}
	cfg := p.host.Config()
	configured := ""
	if cfg != nil {
		configured = cfg.Logging.File
	}
	path, lines, err := p.host.ReadLogs(p.host.Paths.HomeDir, configured, limit)
	if err != nil {
		return "logs unavailable: " + err.Error(), nil
	}
	if len(lines) == 0 {
		return "logs: (empty)", nil
	}
	return "logs: " + path + "\n" + strings.Join(lines, "\n"), nil
}

func (p *CommandPlane) handleFind(ctx context.Context, request gateway.CommandRequest, invocation command.Invocation) (string, error) {
	query := strings.TrimSpace(invocation.RawArgs)
	if query == "" {
		return "usage: /find <query>", nil
	}
	if !PrivateOnlyAllowed(request) {
		return "/find is only available in private chats.", nil
	}
	result, err := p.host.SearchSessions(ctx, model.SessionSearchQuery{Query: query, Limit: 10})
	if err != nil {
		return "", err
	}
	if len(result.Hits) == 0 {
		return "no matches", nil
	}
	var out strings.Builder
	fmt.Fprintf(&out, "matches: %d (newest first)\n", len(result.Hits))
	seen := make(map[string]bool)
	for _, hit := range result.Hits {
		if seen[hit.ConversationID] {
			continue
		}
		seen[hit.ConversationID] = true
		fmt.Fprintf(&out, "  session=%s conversation=%s source=%s\n", hit.SessionID, hit.ConversationID, hit.Source)
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

func (p *CommandPlane) handleSessions(ctx context.Context, request gateway.CommandRequest, invocation command.Invocation) (string, error) {
	if len(invocation.Args) > 1 {
		return "usage: /sessions [limit]", nil
	}
	if !PrivateOnlyAllowed(request) {
		return "/sessions is only available in private chats.", nil
	}
	limit := 20
	if len(invocation.Args) == 1 {
		parsed, err := strconv.Atoi(invocation.Args[0])
		if err != nil || parsed <= 0 || parsed > 200 {
			return "usage: /sessions [limit]", nil
		}
		limit = parsed
	}
	result, err := p.host.ListSessions(ctx, model.SessionListQuery{Limit: limit})
	if err != nil {
		return "", err
	}
	if len(result.Sessions) == 0 {
		return "no sessions", nil
	}
	var out strings.Builder
	fmt.Fprintf(&out, "sessions: %d\n", len(result.Sessions))
	for _, item := range result.Sessions {
		title := strings.TrimSpace(item.Title)
		if title == "" {
			title = "-"
		}
		fmt.Fprintf(&out, "  %s status=%s source=%s title=%s\n", item.ID, item.Status, item.Source, title)
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

func (p *CommandPlane) handleResume(ctx context.Context, request gateway.CommandRequest, invocation command.Invocation) (string, error) {
	if len(invocation.Args) != 1 {
		return "usage: /resume <session-id>", nil
	}
	if !PrivateOnlyAllowed(request) {
		return "/resume is only available in private chats.", nil
	}
	resolved, err := p.host.ResolveSession(ctx, invocation.Args[0])
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("resume target: session=%s key=%s status=%s\n"+
		"ACP: use the editor's session/load; attach: shelton attach --resume %s",
		resolved.SessionID, resolved.SessionKey, resolved.Status, resolved.SessionID), nil
}

func (p *CommandPlane) handleSession(ctx context.Context, request gateway.CommandRequest, invocation command.Invocation) (string, error) {
	if len(invocation.Args) > 0 {
		return "usage: /session", nil
	}
	if !PrivateOnlyAllowed(request) {
		return "/session is only available in private chats.", nil
	}
	status, err := p.host.SessionStatus(ctx, request.Binding.SessionKey)
	if err != nil {
		return "", err
	}
	contextInfo, _ := p.host.SessionContext(ctx, request.Binding.SessionKey)
	var out strings.Builder
	fmt.Fprintf(&out, "session: %s\n", status.SessionID)
	fmt.Fprintf(&out, "key: %s\n", status.Key)
	fmt.Fprintf(&out, "workspace: %s\n", status.Workspace)
	fmt.Fprintf(&out, "state: %s\n", status.State)
	fmt.Fprintf(&out, "status: %s\n", status.Status)
	fmt.Fprintf(&out, "model: %s\n", status.Model)
	fmt.Fprintf(&out, "messages: %d\n", status.Messages)
	fmt.Fprintf(&out, "queued: %d\n", status.Queued)
	if contextInfo != "" {
		fmt.Fprintf(&out, "context: %s\n", contextInfo)
	} else {
		out.WriteString("context: unavailable\n")
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

func (p *CommandPlane) handleBudget(ctx context.Context, request gateway.CommandRequest, invocation command.Invocation) (string, error) {
	if len(invocation.Args) > 0 {
		return "usage: /budget", nil
	}
	if !PrivateOnlyAllowed(request) {
		return "/budget is only available in private chats.", nil
	}
	status, err := p.host.BudgetStatus(ctx, request.Binding.SessionKey)
	if err != nil {
		return "", err
	}
	tokenLimit := strconv.Itoa(status.MaxTokensPerTurn)
	if status.TokensDisabled {
		tokenLimit = "disabled"
	}
	costLimit := fmt.Sprintf("$%.2f", status.MaxCostPerSession)
	if status.CostDisabled {
		costLimit = "disabled"
	}
	var out strings.Builder
	if status.LastTurnStatus != "" {
		fmt.Fprintf(&out, "turn status: %s\n", status.LastTurnStatus)
	}
	fmt.Fprintf(&out, "turn tokens: input=%d output=%d cache_read=%d total=%d\n",
		status.LastTurnUsage.InputTokens, status.LastTurnUsage.OutputTokens,
		status.LastTurnUsage.CacheReadTokens, status.LastTurnUsage.Total())
	fmt.Fprintf(&out, "turn cost: $%.6f\n", status.LastTurnUsage.CostUSD)
	fmt.Fprintf(&out, "conversation tokens: input=%d output=%d total=%d\n",
		status.ConversationUsage.InputTokens, status.ConversationUsage.OutputTokens,
		status.ConversationUsage.Total())
	fmt.Fprintf(&out, "conversation cost: $%.6f\n", status.ConversationUsage.CostUSD)
	fmt.Fprintf(&out, "limits: tokens=%s cost=%s\n", tokenLimit, costLimit)
	if status.Context != nil {
		fmt.Fprintf(&out, "context: %d / %d (%.1f%%)\n", status.Context.EstimatedTokens,
			status.Context.ContextWindow, status.Context.Percent)
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

func (p *CommandPlane) handleQueue(ctx context.Context, request gateway.CommandRequest, invocation command.Invocation) (string, error) {
	return p.host.QueueCommand(ctx, request.Binding.SessionKey, invocation.RawArgs, EffectFromContext(ctx))
}

func (p *CommandPlane) handleCompact(ctx context.Context, request gateway.CommandRequest, invocation command.Invocation) (string, error) {
	if len(invocation.Args) > 0 {
		return "usage: /compact", nil
	}
	return p.host.CompactCommand(ctx, request.Binding.SessionKey, EffectFromContext(ctx))
}

func (p *CommandPlane) HandleModel(ctx context.Context, request gateway.CommandRequest, invocation command.Invocation) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", model.WrapError(model.CodeCanceled, "app.local_command.model", err)
	}
	if !PrivateOnlyAllowed(request) {
		return "/model is only available in private chats.", nil
	}
	if len(invocation.Args) > 1 {
		return "usage: /model [name]", nil
	}
	if len(invocation.Args) == 0 {
		modelName, err := p.host.SessionModel(ctx, request.Binding.SessionKey)
		if err != nil {
			return "", err
		}
		return "model: " + modelName, nil
	}
	spec, err := p.host.SwitchModel(ctx, request.Binding.SessionKey, invocation.RawArgs)
	if err != nil {
		return "cannot switch model: " + err.Error(), nil
	}
	return "model: " + spec, nil
}

func (p *CommandPlane) HandleSkills(ctx context.Context, request gateway.CommandRequest, invocation command.Invocation) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", model.WrapError(model.CodeCanceled, "app.local_command.skills", err)
	}
	if !PrivateOnlyAllowed(request) {
		return "/skills is only available in private chats.", nil
	}
	if len(invocation.Args) == 0 {
		return skillsListText(p.host.Skills())
	}
	if len(invocation.Args) != 1 || !strings.EqualFold(invocation.Args[0], "reload") {
		return "usage: /skills", nil
	}
	sessionID, err := p.host.ReloadSkills(ctx, request.Binding.SessionKey)
	if err != nil {
		return "cannot reload skills: " + err.Error(), nil
	}
	text, listErr := skillsListText(p.host.Skills())
	if listErr != nil {
		return "", listErr
	}
	return fmt.Sprintf("skills reloaded: prompt snapshot rebuilt for session %s\n%s", sessionID, text), nil
}

func (p *CommandPlane) HandleMemory(ctx context.Context, request gateway.CommandRequest, _ command.Invocation) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", model.WrapError(model.CodeCanceled, "app.local_command.memory", err)
	}
	if !PrivateOnlyAllowed(request) {
		return "/memory is only available in private chats.", nil
	}
	text, _, err := memorySummaryText(p.host.Memories())
	if err != nil {
		return "", err
	}
	return text, nil
}

func sessionDeletingError() error {
	return model.NewError(model.CodeConflict, "app.local_command", "session is being deleted")
}

func onOff(value bool) string {
	if value {
		return "on"
	}
	return "off"
}

func summarizeForStatus(value string, limit int) string {
	value = strings.Join(strings.Fields(value), " ")
	runes := []rune(value)
	if limit > 0 && len(runes) > limit {
		return string(runes[:limit]) + "..."
	}
	return value
}

func skillsListText(manager *skillstore.Manager) (string, error) {
	if manager == nil {
		return "", model.NewError(model.CodeUnavailable, "app.command.skills", "skills are unavailable")
	}
	entries, err := manager.List()
	if err != nil {
		return "", model.WrapErrorf(model.CodeInternal, "app.command.skills", err, "list skills")
	}
	var out strings.Builder
	fmt.Fprintf(&out, "skills: %d active\n", len(entries))
	for _, entry := range entries {
		fmt.Fprintf(&out, "  %s - %s\n", entry.Name, entry.Description)
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

func memorySummaryText(manager *memorystore.Manager) (string, []error, error) {
	if manager == nil {
		return "", nil, model.NewError(model.CodeUnavailable, "app.command.memory", "memory is unavailable")
	}
	var out strings.Builder
	var errs []error
	for _, target := range []memorystore.Target{memorystore.TargetMemory, memorystore.TargetUser} {
		state, err := manager.State(target)
		if err != nil {
			errs = append(errs, fmt.Errorf("read %s memory: %w", target, err))
			continue
		}
		fmt.Fprintf(&out, "%s: %d/%d chars (%d%%), %d entries\n",
			target, state.Usage.Chars, state.Usage.Limit, state.Usage.Percent, len(state.Entries))
		for _, entry := range state.Entries {
			fmt.Fprintf(&out, "  - %s\n", summarizeForStatus(entry, 200))
		}
	}
	text := strings.TrimRight(out.String(), "\n")
	if text == "" && len(errs) > 0 {
		return "", errs, errs[0]
	}
	return text, errs, nil
}

// Limiter exposes the inbound limiter for metrics wiring.
func (p *CommandPlane) Limiter() *gateway.InboundRateLimiter { return p.limiter }
