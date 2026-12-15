package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"shelton/internal/approval"
	"shelton/internal/command"
	"shelton/internal/gateway"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/session"
)

// localCommandEffect carries per-call results from command handlers back to the
// transport adapter. Each Command call installs its own effect in the context,
// so concurrent clients never observe each other's session id or queue mode.
type localCommandEffect struct {
	sessionID string
	queueMode *bool
	queued    bool
}

type localCommandEffectKey struct{}

func effectFromContext(ctx context.Context) *localCommandEffect {
	effect, _ := ctx.Value(localCommandEffectKey{}).(*localCommandEffect)
	return effect
}

// localCommandPlane is the composition root for the Local API control plane.
// It converts an authenticated local transport submission into the same
// Envelope/Principal/Binding/CommandService path used by external channels, so
// local commands cannot drift from gateway semantics.
//
// A local HTTP request never supplies identity: the LocalChannel records only
// AuthLocalToken, and StorePrincipalResolver maps that proof to the canonical
// local_owner principal. The requested session key is preserved by the binding
// policy and re-checked after resolution.
type localCommandPlane struct {
	runtime    *Runtime
	channel    *gateway.LocalChannel
	principals gateway.PrincipalResolver
	bindings   gateway.BindingResolver
	gate       *runtimeApprovalGate
	service    *gateway.CommandService
	limiter    *gateway.InboundRateLimiter
}

// newLocalCommandPlane assembles the local channel, resolvers and unified
// command service for the resident runtime.
func newLocalCommandPlane(runtime *Runtime) (*localCommandPlane, error) {
	if runtime == nil {
		return nil, model.NewError(model.CodeInternal, "app.local_command", "runtime is nil")
	}
	channel, err := gateway.NewLocalChannel(gateway.LocalChannelOptions{})
	if err != nil {
		return nil, gatewayToModelError("app.local_command", err)
	}
	principals, err := gateway.NewStorePrincipalResolver(gateway.StorePrincipalResolverOptions{
		Store: runtime.store,
	})
	if err != nil {
		return nil, gatewayToModelError("app.local_command", err)
	}
	workspace := strings.TrimSpace(runtime.cfg.Agent.Workspace)
	bindings, err := gateway.NewStoreBindingResolver(gateway.StoreBindingResolverOptions{
		Store: runtime.store,
		Policy: func(_ gateway.Principal, origin gateway.Origin) (gateway.BindingPolicy, error) {
			// The local client's requested key is the route peer. Using it as
			// the new binding's session key keeps attach/CLI keys stable; a
			// resolved binding that would move the key is rejected below.
			return gateway.BindingPolicy{
				SessionKey:   origin.Peer,
				AgentProfile: "default",
				Workspace:    workspace,
			}, nil
		},
	})
	if err != nil {
		return nil, gatewayToModelError("app.local_command", err)
	}

	limits := runtime.controlPlaneLimits()
	limiter, err := gateway.NewInboundRateLimiter(limits.limiterOptions())
	if err != nil {
		return nil, gatewayToModelError("app.local_command", err)
	}

	plane := &localCommandPlane{
		runtime:    runtime,
		channel:    channel,
		principals: principals,
		bindings:   bindings,
		limiter:    limiter,
	}
	plane.gate = &runtimeApprovalGate{runtime: runtime}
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
			command.NameModel:    gateway.CommandHandlerFunc(plane.handleModel),
			command.NameSkills:   gateway.CommandHandlerFunc(plane.handleSkills),
			command.NameMemory:   gateway.CommandHandlerFunc(plane.handleMemory),
		},
		Skills:     localSkillExpander{runtime: runtime},
		Approvals:  plane.gate,
		State:      localCommandState{runtime: runtime},
		Limiter:    limiter,
		Audit:      runtime.audit,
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
		return nil, gatewayToModelError("app.local_command", err)
	}
	plane.service = service
	return plane, nil
}

// Command implements localapi.CommandRuntime. Infrastructure failures are
// returned as typed model errors; semantic refusals travel in the response so
// every frontend renders the same text.
func (p *localCommandPlane) Command(ctx context.Context, key, text string, queue bool) (localapi.CommandResponse, error) {
	if ctx == nil {
		return localapi.CommandResponse{}, model.NewError(model.CodeInternal,
			"app.local_command", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return localapi.CommandResponse{}, model.WrapError(model.CodeCanceled,
			"app.local_command", err)
	}
	// Refuse before binding resolution can recreate rows for a key whose
	// conversation is being cascaded away.
	if p.runtime.sessionDeleting(key) {
		return localapi.CommandResponse{}, sessionDeletingError()
	}
	inbound, err := p.channel.Inbound(gateway.LocalInbound{SessionKey: key, Text: text})
	if err != nil {
		return localapi.CommandResponse{}, gatewayToModelError("app.local_command", err)
	}
	principal, err := p.principals.Resolve(ctx, inbound.Claims, inbound.Origin)
	if err != nil {
		return localapi.CommandResponse{}, gatewayToModelError("app.local_command", err)
	}
	binding, err := p.bindings.Resolve(ctx, principal, inbound.Origin)
	if err != nil {
		return localapi.CommandResponse{}, gatewayToModelError("app.local_command", err)
	}
	if binding.SessionKey != inbound.Origin.Peer {
		return localapi.CommandResponse{}, model.NewError(model.CodeForbidden,
			"app.local_command", "resolved binding would change the requested local session key")
	}
	if p.runtime.sessionDeleting(binding.SessionKey) {
		return localapi.CommandResponse{}, sessionDeletingError()
	}
	envelope, err := gateway.NewInboundEnvelope(inbound, principal, binding)
	if err != nil {
		return localapi.CommandResponse{}, gatewayToModelError("app.local_command", err)
	}

	effect := &localCommandEffect{}
	result, err := p.execute(ctx,
		gateway.CommandRequest{Envelope: envelope, Principal: principal, Binding: binding}, effect)
	if err != nil {
		return localapi.CommandResponse{}, gatewayToModelError("app.local_command", err)
	}

	response := localapi.CommandResponse{
		Key:       binding.SessionKey,
		Outcome:   string(result.Outcome),
		Name:      string(result.Name),
		Text:      result.Text,
		Rejection: string(result.Rejection),
		ErrorCode: string(result.ErrorCode),
	}
	if result.RetryAfter > 0 {
		response.RetryAfterMS = result.RetryAfter.Milliseconds()
	}
	switch result.Outcome {
	case gateway.CommandOutcomeMessage, gateway.CommandOutcomeSkill:
		submitted, err := p.runtime.Submit(ctx, binding.SessionKey, result.Text, queue)
		if err != nil {
			return localapi.CommandResponse{}, err
		}
		response.SessionID = submitted.SessionID
		response.Queued = submitted.Queued
	case gateway.CommandOutcomeHandled:
		response.SessionID = effect.sessionID
		response.Queued = effect.queued
	}
	if managed := p.runtime.lookupSession(binding.SessionKey); managed != nil {
		response.QueueMode = managed.actor.QueueMode()
	}
	if effect.queueMode != nil {
		response.QueueMode = *effect.queueMode
	}
	if publicID := p.runtime.publicSessionID(ctx, binding.SessionKey); publicID != "" {
		response.SessionID = publicID
	} else if response.SessionID == "" && response.Outcome != string(gateway.CommandOutcomeRejected) {
		if managed := p.runtime.lookupSession(binding.SessionKey); managed != nil {
			response.SessionID = managed.actor.SessionID()
		}
	}
	return response, nil
}

// execute runs the shared command service with the verified identity and a
// per-call effect. The approval principal travels in the context, so concurrent
// local and external commands never share mutable identity state.
func (p *localCommandPlane) execute(ctx context.Context, request gateway.CommandRequest,
	effect *localCommandEffect,
) (gateway.CommandResult, error) {
	if effect == nil {
		effect = &localCommandEffect{}
	}
	ctx = context.WithValue(ctx, localCommandEffectKey{}, effect)
	ctx = withApprovalPrincipal(ctx, request.Principal.ID)
	return p.service.Execute(ctx, request)
}

func (p *localCommandPlane) handleNew(ctx context.Context, request gateway.CommandRequest, invocation command.Invocation) (string, error) {
	if len(invocation.Args) > 0 {
		return "usage: /new", nil
	}
	sessionID, err := p.runtime.NewSession(ctx, request.Binding.SessionKey)
	if err != nil {
		return "", err
	}
	if effect := effectFromContext(ctx); effect != nil {
		effect.sessionID = sessionID
	}
	return "new session: " + sessionID, nil
}

func (p *localCommandPlane) handleStop(ctx context.Context, request gateway.CommandRequest, _ command.Invocation) (string, error) {
	stopped, err := p.runtime.Interrupt(ctx, request.Binding.SessionKey)
	if err != nil {
		return "", err
	}
	if managed := p.runtime.lookupSession(request.Binding.SessionKey); managed != nil {
		if effect := effectFromContext(ctx); effect != nil {
			effect.sessionID = managed.actor.SessionID()
		}
	}
	if stopped {
		return "stopping the current turn...", nil
	}
	return "nothing is running", nil
}

func (p *localCommandPlane) handleStatus(ctx context.Context, request gateway.CommandRequest, _ command.Invocation) (string, error) {
	status, err := p.runtime.SessionStatus(ctx, request.Binding.SessionKey)
	if err != nil {
		return "", err
	}
	if effect := effectFromContext(ctx); effect != nil {
		effect.sessionID = status.SessionID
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

func (p *localCommandPlane) handleDoctor(ctx context.Context, request gateway.CommandRequest, invocation command.Invocation) (string, error) {
	if len(invocation.Args) > 0 {
		return "usage: /doctor", nil
	}
	if !privateOnlyAllowed(request) {
		return "/doctor is only available in private chats.", nil
	}
	report, err := RunDoctor(ctx, DoctorOptions{
		Home: p.runtime.paths.HomeDir, Profile: p.runtime.paths.Profile,
	})
	if err != nil {
		return "", err
	}
	var out strings.Builder
	fmt.Fprintf(&out, "doctor: profile=%s checks=%d\n", report.Profile, len(report.Checks))
	for _, check := range report.Checks {
		fmt.Fprintf(&out, "  %-16s %-5s %s\n", check.Name, check.Status, check.Detail)
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

func (p *localCommandPlane) handleLogs(ctx context.Context, request gateway.CommandRequest, invocation command.Invocation) (string, error) {
	if !privateOnlyAllowed(request) {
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
	path := runtimeLogPath(p.runtime.paths.HomeDir, p.runtime.cfg.Logging.File)
	lines, err := readLogTail(path, limit)
	if err != nil {
		return "logs unavailable: " + err.Error(), nil
	}
	if len(lines) == 0 {
		return "logs: (empty)", nil
	}
	return "logs: " + path + "\n" + strings.Join(lines, "\n"), nil
}

func (p *localCommandPlane) handleFind(ctx context.Context, request gateway.CommandRequest, invocation command.Invocation) (string, error) {
	query := strings.TrimSpace(invocation.RawArgs)
	if query == "" {
		return "usage: /find <query>", nil
	}
	if !privateOnlyAllowed(request) {
		return "/find is only available in private chats.", nil
	}
	result, err := p.runtime.store.SearchSessionMessages(ctx, model.SessionSearchQuery{
		Query: query, Limit: 10,
	})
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
		fmt.Fprintf(&out, "  session=%s conversation=%s source=%s\n",
			hit.SessionID, hit.ConversationID, hit.Source)
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

func (p *localCommandPlane) handleSessions(ctx context.Context, request gateway.CommandRequest, invocation command.Invocation) (string, error) {
	if len(invocation.Args) > 1 {
		return "usage: /sessions [limit]", nil
	}
	if !privateOnlyAllowed(request) {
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
	result, err := p.runtime.store.ListSessionSummaries(ctx, model.SessionListQuery{Limit: limit})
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
		fmt.Fprintf(&out, "  %s status=%s source=%s title=%s\n",
			item.ID, item.Status, item.Source, title)
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

func (p *localCommandPlane) handleResume(ctx context.Context, request gateway.CommandRequest, invocation command.Invocation) (string, error) {
	if len(invocation.Args) != 1 {
		return "usage: /resume <session-id>", nil
	}
	if !privateOnlyAllowed(request) {
		return "/resume is only available in private chats.", nil
	}
	resolved, err := p.runtime.ResolveSession(ctx, invocation.Args[0])
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("resume target: session=%s key=%s status=%s\n"+
		"ACP: use the editor's session/load; attach: shelton attach --resume %s",
		resolved.SessionID, resolved.SessionKey, resolved.Status, resolved.SessionID), nil
}

func (p *localCommandPlane) handleSession(ctx context.Context, request gateway.CommandRequest, invocation command.Invocation) (string, error) {
	if len(invocation.Args) > 0 {
		return "usage: /session", nil
	}
	if !privateOnlyAllowed(request) {
		return "/session is only available in private chats.", nil
	}
	status, err := p.runtime.SessionStatus(ctx, request.Binding.SessionKey)
	if err != nil {
		return "", err
	}
	contextInfo := ""
	activeID := status.SessionID
	if managed := p.runtime.lookupSession(request.Binding.SessionKey); managed != nil {
		activeID = managed.actor.SessionID()
	}
	if detail, showErr := p.runtime.store.ShowSession(ctx, activeID); showErr == nil {
		if fillErr := fillSessionContext(ctx, p.runtime.store, &detail); fillErr == nil && detail.Context != nil {
			contextInfo = fmt.Sprintf("%d / %d (%.1f%%)", detail.Context.EstimatedTokens,
				detail.Context.ContextWindow, detail.Context.Percent)
		}
	}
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

func (p *localCommandPlane) handleBudget(ctx context.Context, request gateway.CommandRequest, invocation command.Invocation) (string, error) {
	if len(invocation.Args) > 0 {
		return "usage: /budget", nil
	}
	if !privateOnlyAllowed(request) {
		return "/budget is only available in private chats.", nil
	}
	status, err := p.runtime.BudgetStatus(ctx, request.Binding.SessionKey)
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

func (p *localCommandPlane) handleQueue(ctx context.Context, request gateway.CommandRequest, invocation command.Invocation) (string, error) {
	managed, err := p.runtime.session(ctx, request.Binding.SessionKey)
	if err != nil {
		return "", err
	}
	// A model switch or skills reload owns the lifecycle write lock; queue
	// mutations either finish first (so the switch sees pending work and
	// refuses) or wait and land on the rebuilt runner.
	managed.lifecycle.RLock()
	defer managed.lifecycle.RUnlock()
	if err := p.runtime.checkSessionOperation("app.local_command.queue", request.Binding.SessionKey, managed); err != nil {
		return "", err
	}
	if strings.TrimSpace(invocation.RawArgs) == "" {
		enabled := !managed.actor.QueueMode()
		managed.actor.SetQueueMode(enabled)
		if effect := effectFromContext(ctx); effect != nil {
			effect.queueMode = &enabled
		}
		if enabled {
			return "queue mode on: new messages wait for the current turn", nil
		}
		return "queue mode off: new messages interrupt the current turn", nil
	}
	text, err := p.runtime.expandSkillCommand(ctx, invocation.RawArgs)
	if err != nil {
		return "", err
	}
	if err := managed.actor.SubmitQueued(ctx, text); err != nil {
		return "", err
	}
	if effect := effectFromContext(ctx); effect != nil {
		effect.queued = true
		effect.sessionID = managed.actor.SessionID()
	}
	return fmt.Sprintf("queued (%d pending)", managed.actor.Pending()), nil
}

// handleCompact runs manual compaction through the live Actor, so idle-only
// policy and mailbox serialisation match every other entry point. The Actor
// owns the active segment; CompactSession redirects the binding, and the
// response carries the new session id back to the client.
func (p *localCommandPlane) handleCompact(ctx context.Context, request gateway.CommandRequest, invocation command.Invocation) (string, error) {
	if len(invocation.Args) > 0 {
		return "usage: /compact", nil
	}
	managed, err := p.runtime.session(ctx, request.Binding.SessionKey)
	if err != nil {
		return "", err
	}
	// Compaction and runner mutations both need the idle actor; the reader
	// lock makes the ordering deterministic instead of racing the swap.
	managed.lifecycle.RLock()
	defer managed.lifecycle.RUnlock()
	if err := p.runtime.checkSessionOperation("app.local_command.compact", request.Binding.SessionKey, managed); err != nil {
		return "", err
	}
	before, _ := managed.runner.ContextEstimate(ctx, managed.actor.SessionID())
	result, err := managed.actor.Compact(ctx)
	if err != nil {
		return "", err
	}
	// Grants made for the previous segment do not carry into the new one.
	if result.PreviousSessionID != "" && result.PreviousSessionID != result.SessionID {
		p.runtime.approvals.ClearSession(result.PreviousSessionID)
	}
	if effect := effectFromContext(ctx); effect != nil {
		effect.sessionID = managed.actor.SessionID()
	}
	text, note := compactSummaryText(result)
	if result.Compressed {
		after, _ := managed.runner.ContextEstimate(ctx, managed.actor.SessionID())
		if before.EstimatedTokens > 0 || after.EstimatedTokens > 0 {
			text += fmt.Sprintf("\ncontext: %d -> %d tokens", before.EstimatedTokens, after.EstimatedTokens)
		}
	}
	if note != "" {
		text += "\n" + note
	}
	return text, nil
}

// handleModel shows or switches the session's model. Switching reconstructs
// the runner while idle and persists the model on the active segment; the next
// turn uses it. Display is read-only. Errors are returned as reply text so a
// bad model name never turns into an infrastructure failure.
func (p *localCommandPlane) handleModel(ctx context.Context, request gateway.CommandRequest, invocation command.Invocation) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", model.WrapError(model.CodeCanceled, "app.local_command.model", err)
	}
	if !privateOnlyAllowed(request) {
		return "/model is only available in private chats.", nil
	}
	if len(invocation.Args) > 1 {
		return "usage: /model [name]", nil
	}
	if len(invocation.Args) == 0 {
		managed, err := p.runtime.session(ctx, request.Binding.SessionKey)
		if err != nil {
			return "", err
		}
		return "model: " + managed.currentModel(), nil
	}
	spec, err := p.runtime.SwitchModel(ctx, request.Binding.SessionKey, invocation.RawArgs)
	if err != nil {
		return "cannot switch model: " + err.Error(), nil
	}
	return "model: " + spec, nil
}

// handleSkills returns the frozen-snapshot skill index. `reload` rebuilds the
// prompt snapshot through the same idle-only path as standalone chat.
func (p *localCommandPlane) handleSkills(ctx context.Context, request gateway.CommandRequest, invocation command.Invocation) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", model.WrapError(model.CodeCanceled, "app.local_command.skills", err)
	}
	if !privateOnlyAllowed(request) {
		return "/skills is only available in private chats.", nil
	}
	if len(invocation.Args) == 0 {
		return skillsListText(p.runtime.skills)
	}
	if len(invocation.Args) != 1 || !strings.EqualFold(invocation.Args[0], "reload") {
		return "usage: /skills", nil
	}
	sessionID, err := p.runtime.ReloadSkills(ctx, request.Binding.SessionKey)
	if err != nil {
		return "cannot reload skills: " + err.Error(), nil
	}
	text, listErr := skillsListText(p.runtime.skills)
	if listErr != nil {
		return "", listErr
	}
	return fmt.Sprintf("skills reloaded: prompt snapshot rebuilt for session %s\n%s", sessionID, text), nil
}

// handleMemory returns the current MEMORY.md/USER.md usage and entries. It is
// read-only and, like standalone chat, ignores arguments.
func (p *localCommandPlane) handleMemory(ctx context.Context, request gateway.CommandRequest, _ command.Invocation) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", model.WrapError(model.CodeCanceled, "app.local_command.memory", err)
	}
	if !privateOnlyAllowed(request) {
		return "/memory is only available in private chats.", nil
	}
	text, _, err := memorySummaryText(p.runtime.memories)
	if err != nil {
		return "", err
	}
	return text, nil
}

// privateOnlyAllowed decides whether a content-bearing command may run on this
// channel. Local, ACP and Web chat events are not external; external channels
// must prove a private chat through the gateway-normalized metadata. A missing
// or malformed chat type fails closed.
func privateOnlyAllowed(request gateway.CommandRequest) bool {
	origin := request.Envelope.Origin
	if origin.ChannelKind != gateway.ChannelExternal {
		return origin.ChannelKind == gateway.ChannelLocal
	}
	var metadata struct {
		ChatType gateway.ChatType `json:"chat_type"`
	}
	if err := json.Unmarshal(request.Envelope.Content.Metadata, &metadata); err != nil {
		return false
	}
	return metadata.ChatType == gateway.ChatPrivate
}

// localSkillExpander resolves /<skill> for the command service.
type localSkillExpander struct{ runtime *Runtime }

func (e localSkillExpander) ExpandSkill(ctx context.Context, name, args string) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, model.WrapError(model.CodeCanceled, "app.local_command.skill", err)
	}
	if e.runtime.skills == nil {
		return "", false, nil
	}
	return e.runtime.skills.Command(name, args)
}

// localCommandState resolves idle-only policy against the live actor.
type localCommandState struct{ runtime *Runtime }

func (s localCommandState) CommandSessionState(_ context.Context, sessionKey string) (gateway.CommandSessionState, error) {
	managed := s.runtime.lookupSession(sessionKey)
	if managed == nil {
		return gateway.CommandSessionState{}, nil
	}
	busy := managed.actor.State() != session.StateIdle
	return gateway.CommandSessionState{Running: busy, Queued: managed.actor.Pending()}, nil
}

// approvalPrincipalKey carries the verified principal for one command call.
// The gate never stores identity in a shared field: local and external planes
// share one gate, and concurrent approvals must stay isolated.
type approvalPrincipalKey struct{}

func withApprovalPrincipal(ctx context.Context, principalID string) context.Context {
	return context.WithValue(ctx, approvalPrincipalKey{}, principalID)
}

func approvalPrincipalFromContext(ctx context.Context) string {
	principalID, _ := ctx.Value(approvalPrincipalKey{}).(string)
	return principalID
}

// runtimeApprovalGate binds approval decisions to a session key and the
// verified principal. approval.Broker remains the only decision point; this
// gate is the session/principal membership check in front of it.
type runtimeApprovalGate struct {
	runtime *Runtime
}

// PendingApprovals lists only approvals whose session segment belongs to the
// requested local session key.
func (g *runtimeApprovalGate) PendingApprovals(ctx context.Context, sessionKey string) ([]gateway.CommandApproval, error) {
	if err := ctx.Err(); err != nil {
		return nil, gateway.WrapError(gateway.ErrorCodeInternal, "app.local_command.approval",
			"context ended before listing approvals", err)
	}
	principalID := approvalPrincipalFromContext(ctx)
	if principalID == "" {
		return nil, gateway.NewError(gateway.ErrorCodeUnauthorized, "app.local_command.approval",
			"principal has not been verified for this call")
	}
	managed := g.runtime.lookupSession(sessionKey)
	if managed == nil {
		return nil, nil
	}
	known := managed.knownSessionIDs()
	pending := g.runtime.approvals.Pending()
	approvals := make([]gateway.CommandApproval, 0, len(pending))
	for _, request := range pending {
		if _, ok := known[request.SessionID]; !ok {
			continue
		}
		approvals = append(approvals, gateway.CommandApproval{
			ID:          request.ID,
			SessionKey:  sessionKey,
			PrincipalID: principalID,
			ToolName:    request.ToolName,
			Command:     request.Command,
		})
	}
	return approvals, nil
}

// ResolveApproval verifies that the approval still belongs to this session and
// principal before touching the Broker. A stale pending list cannot approve
// another session's request.
func (g *runtimeApprovalGate) ResolveApproval(ctx context.Context, sessionKey, principalID, approvalID, decision string) (gateway.CommandApprovalDecision, error) {
	const op = "app.local_command.approval"
	if err := ctx.Err(); err != nil {
		return gateway.CommandApprovalDecision{}, gateway.WrapError(gateway.ErrorCodeInternal, op,
			"context ended before resolving the approval", err)
	}
	if principalID == "" || principalID != approvalPrincipalFromContext(ctx) {
		return gateway.CommandApprovalDecision{}, gateway.NewError(gateway.ErrorCodeUnauthorized, op,
			"approval does not belong to the verified principal")
	}
	managed := g.runtime.lookupSession(sessionKey)
	if managed == nil {
		return gateway.CommandApprovalDecision{}, gateway.NewError(gateway.ErrorCodeNotFound, op,
			"no such session")
	}
	known := managed.knownSessionIDs()
	request, found := findPendingApproval(g.runtime.approvals.Pending(), approvalID)
	if !found {
		return gateway.CommandApprovalDecision{}, gateway.NewError(gateway.ErrorCodeNotFound, op,
			"approval is no longer pending")
	}
	if _, ok := known[request.SessionID]; !ok {
		return gateway.CommandApprovalDecision{}, gateway.NewError(gateway.ErrorCodeUnauthorized, op,
			"approval does not belong to this session")
	}

	decision = strings.ToLower(strings.TrimSpace(decision))
	switch decision {
	case string(approval.DecisionOnce), string(approval.DecisionSession), string(approval.DecisionDeny):
		if err := g.runtime.approvals.Resolve(approvalID, approval.Decision(decision)); err != nil {
			return gateway.CommandApprovalDecision{}, mapApprovalGatewayError(err)
		}
		return gateway.CommandApprovalDecision{ApprovalID: approvalID, Decision: decision}, nil
	case string(approval.DecisionAlways):
		err := g.runtime.approvals.Resolve(approvalID, approval.DecisionAlways)
		if errors.Is(err, approval.ErrConfirmationRequired) {
			return gateway.CommandApprovalDecision{
				ApprovalID: approvalID, Decision: decision, ConfirmationRequired: true,
			}, nil
		}
		if err != nil {
			return gateway.CommandApprovalDecision{}, mapApprovalGatewayError(err)
		}
		return gateway.CommandApprovalDecision{ApprovalID: approvalID, Decision: decision}, nil
	case "confirm":
		if err := g.runtime.approvals.ConfirmAlways(ctx, approvalID); err != nil {
			return gateway.CommandApprovalDecision{}, mapApprovalGatewayError(err)
		}
		return gateway.CommandApprovalDecision{
			ApprovalID: approvalID, Decision: string(approval.DecisionAlways),
		}, nil
	default:
		return gateway.CommandApprovalDecision{}, gateway.NewError(gateway.ErrorCodeInvalidEnvelope, op,
			fmt.Sprintf("unsupported approval decision %q", decision))
	}
}

func findPendingApproval(pending []approval.Request, id string) (approval.Request, bool) {
	for _, request := range pending {
		if request.ID == id {
			return request, true
		}
	}
	return approval.Request{}, false
}

func mapApprovalGatewayError(err error) error {
	const op = "app.local_command.approval"
	switch {
	case err == nil:
		return nil
	case errors.Is(err, approval.ErrUnknownRequest):
		return gateway.WrapError(gateway.ErrorCodeNotFound, op, "approval not found", err)
	case errors.Is(err, approval.ErrAlreadyResolved),
		errors.Is(err, approval.ErrConfirmationPending),
		errors.Is(err, approval.ErrDuplicateRequest):
		return gateway.WrapError(gateway.ErrorCodeInvalidTransition, op,
			"approval is no longer pending", err)
	case errors.Is(err, approval.ErrSessionRequired),
		errors.Is(err, approval.ErrInvalidDecision),
		errors.Is(err, approval.ErrInvalidRequest):
		return gateway.WrapError(gateway.ErrorCodeInvalidEnvelope, op,
			"approval decision is invalid", err)
	default:
		return gateway.WrapError(gateway.ErrorCodeInternal, op, "approval resolution failed", err)
	}
}

// gatewayToModelError maps gateway error codes to model codes the transport,
// cron and outbox layers know how to translate. Callers pass their own
// operation name so startup and request failures stay attributable.
func gatewayToModelError(op string, err error) error {
	if err == nil {
		return nil
	}
	code := gateway.CodeOf(err)
	modelCode := model.CodeInternal
	switch code {
	case gateway.ErrorCodeInvalidEnvelope:
		modelCode = model.CodeInvalidInput
	case gateway.ErrorCodeUnauthorized:
		modelCode = model.CodeForbidden
	case gateway.ErrorCodeNotFound:
		modelCode = model.CodeNotFound
	case gateway.ErrorCodeUnsupported:
		modelCode = model.CodeInvalidInput
	case gateway.ErrorCodeRateLimited:
		modelCode = model.CodeRateLimited
	case gateway.ErrorCodeQueueFull, gateway.ErrorCodeChannelUnavailable:
		modelCode = model.CodeUnavailable
	case gateway.ErrorCodeInvalidTransition, gateway.ErrorCodeLeaseLost,
		gateway.ErrorCodeDuplicate, gateway.ErrorCodeExpired:
		modelCode = model.CodeConflict
	}
	return model.NewError(modelCode, op, err.Error())
}
