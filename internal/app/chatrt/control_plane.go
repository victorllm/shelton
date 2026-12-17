package chatrt

import (
	"context"
	"errors"
	"fmt"
	"shelton/internal/approval"
	"shelton/internal/command"
	"shelton/internal/gateway"
	"strings"

	"shelton/internal/app/localplane"
	"shelton/internal/app/ops"
	"shelton/internal/model"
	"shelton/internal/session"
)

// chatCommandEnv carries the REPL state one command handler needs. A fresh
// value is installed per call, so handlers never retain a stale actor after
// /new, /resume or /model replaced it.
type chatCommandEnv struct {
	actor         *session.Actor
	renderer      *Renderer
	switchSession func(context.Context, string) error
	restartActor  func(context.Context) error
	// submitText lets a handler turn the command into an ordinary user turn,
	// matching /queue <message> in sequential (actor-less) mode.
	submitText string
}

type chatCommandEnvKey struct{}

func chatEnvFromContext(ctx context.Context) *chatCommandEnv {
	env, _ := ctx.Value(chatCommandEnvKey{}).(*chatCommandEnv)
	return env
}

// chatCommandPlane is the embedded Gateway for standalone chat. It has no
// listener and no persistence: the process itself is the local transport, so
// the principal and binding are fixed for its lifetime. Commands still travel
// through gateway.LocalChannel and gateway.CommandService, which keeps chat
// semantics aligned with attach, the Local API and external channels.
type chatCommandPlane struct {
	channel   *gateway.LocalChannel
	principal gateway.Principal
	binding   gateway.Binding
	service   *gateway.CommandService
}

// newChatCommandPlane builds the embedded command service for interactive
// chat. It is only constructed when gateway.control_plane.enabled is true.
func newChatCommandPlane(chat *Runtime, limits ops.ControlPlaneLimits) (*chatCommandPlane, error) {
	channel, err := gateway.NewLocalChannel(gateway.LocalChannelOptions{})
	if err != nil {
		return nil, err
	}
	principalID, err := gateway.NewPrincipalID()
	if err != nil {
		return nil, err
	}
	bindingID, err := gateway.NewBindingID()
	if err != nil {
		return nil, err
	}
	key, err := session.LocalCLIKey("standalone")
	if err != nil {
		return nil, err
	}
	principal := gateway.Principal{
		ID:         principalID,
		Kind:       gateway.PrincipalLocalOwner,
		Channel:    gateway.LocalChannelName,
		ExternalID: "local_owner",
		Trust:      gateway.TrustTrustedLocal,
		Scopes:     []string{},
		Status:     gateway.PrincipalActive,
	}
	binding := gateway.Binding{
		ID:           bindingID,
		Channel:      gateway.LocalChannelName,
		PeerID:       key,
		PrincipalID:  principalID,
		SessionKey:   key,
		AgentProfile: "default",
		Mode:         gateway.BindingIsolated,
		Status:       gateway.BindingActive,
	}

	handlers := map[command.Name]gateway.CommandHandler{}
	dispatcher := chatCommandDispatcher{chat: chat}
	for _, name := range []command.Name{
		command.NameNew,
		command.NameStop,
		command.NameStatus,
		command.NameSession,
		command.NameBudget,
		command.NameDoctor,
		command.NameLogs,
		command.NameQueue,
		command.NameModel,
		command.NameSkills,
		command.NameMemory,
		command.NameCompact,
		command.NameResume,
	} {
		handlers[name] = dispatcher
	}

	var approvals gateway.ApprovalGate
	if chat.broker != nil {
		approvals = &chatApprovalGate{
			broker:      chat.broker,
			chat:        chat,
			principalID: principalID,
		}
	}
	effective := limits
	limiter, err := gateway.NewInboundRateLimiter(effective.LimiterOptions())
	if err != nil {
		return nil, err
	}
	service, err := gateway.NewCommandService(gateway.CommandServiceOptions{
		Handlers:  handlers,
		Skills:    chatSkillExpander{chat: chat},
		Approvals: approvals,
		State:     chatCommandState{},
		Limiter:   limiter,
		Audit:     chat.audit,
		AvailableCommands: []command.Name{
			command.NameNew, command.NameStop, command.NameStatus, command.NameSession,
			command.NameBudget, command.NameDoctor, command.NameLogs, command.NameQueue,
			command.NameModel, command.NameSkills, command.NameMemory, command.NameCompact,
			command.NameApprove, command.NameDeny, command.NameResume,
			command.NameHelp, command.NameExit,
		},
	})
	if err != nil {
		return nil, err
	}
	return &chatCommandPlane{
		channel:   channel,
		principal: principal,
		binding:   binding,
		service:   service,
	}, nil
}

// handleControlPlaneCommand maps one REPL line through the embedded command
// service. /exit stays client-side so it never reaches the runtime.
func (c *Runtime) handleControlPlaneCommand(ctx context.Context, line string,
	env *chatCommandEnv,
) (commandResult, error) {
	if invocation, err := c.commands.Parse(strings.TrimSpace(line)); err == nil &&
		invocation.Name == command.NameExit {
		return commandResult{action: commandExit}, nil
	}
	result, err := c.controlPlane.execute(ctx, line, env)
	if err != nil {
		if ctx.Err() != nil || model.IsCode(err, model.CodeCanceled) {
			return commandResult{}, CanceledChatError(ctx, err)
		}
		fmt.Fprintf(c.errOut, "error: %v\n", err)
		return commandResult{action: commandHandled}, nil
	}
	switch result.Outcome {
	case gateway.CommandOutcomeMessage:
		return commandResult{action: commandNotCommand, text: result.Text}, nil
	case gateway.CommandOutcomeSkill:
		return commandResult{action: commandSubmit, text: result.Text}, nil
	case gateway.CommandOutcomeHandled:
		if env.submitText != "" {
			return commandResult{action: commandSubmit, text: env.submitText}, nil
		}
		if text := strings.TrimSpace(result.Text); text != "" {
			fmt.Fprintln(c.out, text)
		}
		return commandResult{action: commandHandled}, nil
	case gateway.CommandOutcomeRejected:
		if text := strings.TrimSpace(result.Text); text != "" {
			fmt.Fprintln(c.errOut, text)
		}
		return commandResult{action: commandHandled}, nil
	default:
		fmt.Fprintf(c.errOut, "error: unrecognized command outcome %q\n", result.Outcome)
		return commandResult{action: commandHandled}, nil
	}
}

// execute runs one input line through the embedded command service.
func (p *chatCommandPlane) execute(ctx context.Context, line string,
	env *chatCommandEnv,
) (gateway.CommandResult, error) {
	inbound, err := p.channel.Inbound(gateway.LocalInbound{
		SessionKey: p.binding.SessionKey,
		Text:       line,
	})
	if err != nil {
		return gateway.CommandResult{}, err
	}
	envelope, err := gateway.NewInboundEnvelope(inbound, p.principal, p.binding)
	if err != nil {
		return gateway.CommandResult{}, err
	}
	return p.service.Execute(context.WithValue(ctx, chatCommandEnvKey{}, env),
		gateway.CommandRequest{Envelope: envelope, Principal: p.principal, Binding: p.binding})
}

// chatCommandDispatcher adapts the existing chat command methods to the shared
// handler contract. Methods keep printing their user-facing output; the
// dispatcher returns no duplicate text except error propagation.
type chatCommandDispatcher struct{ chat *Runtime }

func (d chatCommandDispatcher) HandleCommand(ctx context.Context,
	_ gateway.CommandRequest, invocation command.Invocation,
) (string, error) {
	env := chatEnvFromContext(ctx)
	if env == nil {
		return "", fmt.Errorf("chat command environment is missing")
	}
	switch invocation.Name {
	case command.NameNew:
		if env.switchSession == nil {
			return "", nil
		}
		_, err := d.chat.commandNew(ctx, invocation, env.switchSession)
		return "", err
	case command.NameStop:
		d.chat.commandStop(ctx, env.actor)
		return "", nil
	case command.NameStatus:
		d.chat.commandStatus(ctx, env.actor, env.renderer)
		return "", nil
	case command.NameSession:
		d.chat.commandSession(ctx, env.actor)
		return "", nil
	case command.NameBudget:
		d.chat.commandBudget(ctx)
		return "", nil
	case command.NameDoctor:
		d.chat.commandDoctor(ctx)
		return "", nil
	case command.NameLogs:
		d.chat.commandLogs(ctx, invocation)
		return "", nil
	case command.NameQueue:
		result, err := d.chat.commandQueue(ctx, invocation, env.actor)
		if err != nil {
			return "", err
		}
		if result.action == commandSubmit {
			env.submitText = result.text
		}
		return "", nil
	case command.NameModel:
		_, err := d.chat.commandModel(ctx, invocation, env.restartActor)
		return "", err
	case command.NameSkills:
		_, err := d.chat.commandSkills(ctx, invocation, env.actor)
		return "", err
	case command.NameMemory:
		d.chat.commandMemory()
		return "", nil
	case command.NameCompact:
		_, err := d.chat.commandCompact(ctx, env.actor)
		return "", err
	case command.NameResume:
		_, err := d.chat.commandResume(ctx, invocation, env.switchSession)
		return "", err
	default:
		return "", nil
	}
}

// chatCommandState resolves idle-only policy against the REPL's current actor.
type chatCommandState struct{}

func (chatCommandState) CommandSessionState(ctx context.Context, _ string) (gateway.CommandSessionState, error) {
	env := chatEnvFromContext(ctx)
	if env == nil || env.actor == nil {
		return gateway.CommandSessionState{}, nil
	}
	busy := env.actor.State() != session.StateIdle
	return gateway.CommandSessionState{Running: busy, Queued: env.actor.Pending()}, nil
}

// chatSkillExpander expands /<skill> through the chat skill manager.
type chatSkillExpander struct{ chat *Runtime }

func (e chatSkillExpander) ExpandSkill(ctx context.Context, name, args string) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, model.WrapError(model.CodeCanceled, "app.chat.skill", err)
	}
	if e.chat.skills == nil {
		return "", false, nil
	}
	return e.chat.skills.Command(name, args)
}

// chatApprovalGate scopes approvals to the session the REPL currently shows.
// approval.Service remains the only decision point; this gate rejects stale or
// foreign ids before they can reach it.
type chatApprovalGate struct {
	broker      *approval.Service
	chat        *Runtime
	principalID string
}

func (g *chatApprovalGate) PendingApprovals(ctx context.Context, sessionKey string) ([]gateway.CommandApproval, error) {
	if err := ctx.Err(); err != nil {
		return nil, gateway.WrapError(gateway.ErrorCodeInternal, "app.chat.approval",
			"context ended before listing approvals", err)
	}
	pending := g.broker.Pending()
	approvals := make([]gateway.CommandApproval, 0, len(pending))
	for _, request := range pending {
		if request.SessionID != g.chat.sessionID {
			continue
		}
		approvals = append(approvals, gateway.CommandApproval{
			ID:          request.ID,
			SessionKey:  sessionKey,
			PrincipalID: g.principalID,
			ToolName:    request.ToolName,
			Command:     request.Command,
		})
	}
	return approvals, nil
}

func (g *chatApprovalGate) ResolveApproval(ctx context.Context, sessionKey, principalID, approvalID, decision string) (gateway.CommandApprovalDecision, error) {
	const op = "app.chat.approval"
	if err := ctx.Err(); err != nil {
		return gateway.CommandApprovalDecision{}, gateway.WrapError(gateway.ErrorCodeInternal, op,
			"context ended before resolving the approval", err)
	}
	if principalID == "" || principalID != g.principalID {
		return gateway.CommandApprovalDecision{}, gateway.NewError(gateway.ErrorCodeUnauthorized, op,
			"approval does not belong to the embedded local principal")
	}
	request, found := localplane.FindPendingApproval(g.broker.Pending(), approvalID)
	if !found {
		return gateway.CommandApprovalDecision{}, gateway.NewError(gateway.ErrorCodeNotFound, op,
			"approval is no longer pending")
	}
	if request.SessionID != g.chat.sessionID {
		return gateway.CommandApprovalDecision{}, gateway.NewError(gateway.ErrorCodeUnauthorized, op,
			"approval does not belong to this session")
	}

	decision = strings.ToLower(strings.TrimSpace(decision))
	switch decision {
	case string(approval.DecisionOnce), string(approval.DecisionSession), string(approval.DecisionDeny):
		if err := g.broker.Resolve(approvalID, approval.Decision(decision)); err != nil {
			return gateway.CommandApprovalDecision{}, localplane.MapApprovalGatewayError(err)
		}
		return gateway.CommandApprovalDecision{ApprovalID: approvalID, Decision: decision}, nil
	case string(approval.DecisionAlways):
		err := g.broker.Resolve(approvalID, approval.DecisionAlways)
		if err == nil {
			return gateway.CommandApprovalDecision{ApprovalID: approvalID, Decision: decision}, nil
		}
		if errors.Is(err, approval.ErrConfirmationRequired) {
			return gateway.CommandApprovalDecision{
				ApprovalID: approvalID, Decision: decision, ConfirmationRequired: true,
			}, nil
		}
		return gateway.CommandApprovalDecision{}, localplane.MapApprovalGatewayError(err)
	case "confirm":
		if err := g.broker.ConfirmAlways(ctx, approvalID); err != nil {
			return gateway.CommandApprovalDecision{}, localplane.MapApprovalGatewayError(err)
		}
		return gateway.CommandApprovalDecision{
			ApprovalID: approvalID, Decision: string(approval.DecisionAlways),
		}, nil
	default:
		return gateway.CommandApprovalDecision{}, gateway.NewError(gateway.ErrorCodeInvalidEnvelope, op,
			fmt.Sprintf("unsupported approval decision %q", decision))
	}
}

// ConfigureCommandPlane builds and attaches the embedded command service.
func (c *Runtime) ConfigureCommandPlane(limits ops.ControlPlaneLimits) error {
	plane, err := newChatCommandPlane(c, limits)
	if err != nil {
		return err
	}
	c.controlPlane = plane
	return nil
}
