package app

import (
	"context"
	"fmt"
	"strings"

	"shelton/internal/app/chatrt"
	"shelton/internal/app/localplane"
	"shelton/internal/app/ops"
	"shelton/internal/app/ops/telemetry"
	"shelton/internal/approval"
	"shelton/internal/gateway"
	"shelton/internal/localapi"
	memorystore "shelton/internal/memory"
	"shelton/internal/model"
	"shelton/internal/session"
	skillstore "shelton/internal/skill"
)

// localCommandPlane is the composition-root adapter over localplane.CommandPlane.
type localCommandPlane struct {
	inner   *localplane.CommandPlane
	runtime *Runtime
	limiter *gateway.InboundRateLimiter
}

func newLocalCommandPlane(runtime *Runtime) (*localCommandPlane, error) {
	if runtime == nil {
		return nil, model.NewError(model.CodeInternal, "app.local_command", "runtime is nil")
	}
	host := localplane.Host{
		Config:          runtime.config,
		Paths:           runtime.paths,
		PrincipalStore:  runtime.store,
		BindingStore:    runtime.store,
		Limits:          runtime.controlPlaneLimits,
		Skills:          func() *skillstoreManager { return runtime.skills },
		Memories:        func() *memoryManager { return runtime.memories },
		Audit:           runtime.audit,
		SessionDeleting: runtime.sessionDeleting,
		LookupSession: func(key string) (bool, int, bool, string, map[string]struct{}, bool) {
			managed := runtime.lookupSession(key)
			if managed == nil {
				return false, 0, false, "", nil, false
			}
			return managed.state.Actor().State() != session.StateIdle, managed.state.Actor().Pending(), managed.state.Actor().QueueMode(), managed.state.Actor().SessionID(), managed.knownSessionIDs(), true
		},
		PublicSessionID: runtime.publicSessionID,
		Submit: func(ctx context.Context, key, text string, queue bool) (localplane.SubmitResult, error) {
			submitted, err := runtime.Submit(ctx, key, text, queue)
			if err != nil {
				return localplane.SubmitResult{}, err
			}
			return localplane.SubmitResult{SessionID: submitted.SessionID, Queued: submitted.Queued}, nil
		},
		NewSession: runtime.NewSession,
		Interrupt:  runtime.Interrupt,
		SessionStatus: func(ctx context.Context, key string) (localplane.StatusView, error) {
			s, err := runtime.SessionStatus(ctx, key)
			if err != nil {
				return localplane.StatusView{}, err
			}
			out := localplane.StatusView{
				SessionID: s.SessionID, Key: s.Key, Workspace: s.Workspace, State: s.State,
				Status: s.Status, Model: s.Model, Messages: s.Messages, QueueMode: s.QueueMode, Queued: s.Queued,
			}
			for _, p := range s.PendingApprovals {
				out.PendingApprovals = append(out.PendingApprovals, localplane.PendingApprovalView{ID: p.ID, ToolName: p.ToolName, Command: p.Command})
			}
			return out, nil
		},
		ResolveSession: func(ctx context.Context, id string) (localplane.ResolveView, error) {
			r, err := runtime.ResolveSession(ctx, id)
			if err != nil {
				return localplane.ResolveView{}, err
			}
			return localplane.ResolveView{SessionID: r.SessionID, SessionKey: r.SessionKey, Status: r.Status}, nil
		},
		BudgetStatus: func(ctx context.Context, key string) (localplane.BudgetView, error) {
			b, err := runtime.BudgetStatus(ctx, key)
			if err != nil {
				return localplane.BudgetView{}, err
			}
			return localplane.BudgetView{
				MaxTokensPerTurn: b.MaxTokensPerTurn, TokensDisabled: b.TokensDisabled,
				MaxCostPerSession: b.MaxCostPerSession, CostDisabled: b.CostDisabled,
				LastTurnStatus: b.LastTurnStatus, LastTurnUsage: b.LastTurnUsage,
				ConversationUsage: b.ConversationUsage, Context: b.Context,
			}, nil
		},
		SearchSessions: runtime.store.SearchSessionMessages,
		ListSessions:   runtime.store.ListSessionSummaries,
		SessionContext: func(ctx context.Context, key string) (string, error) {
			status, err := runtime.SessionStatus(ctx, key)
			if err != nil {
				return "", err
			}
			activeID := status.SessionID
			if managed := runtime.lookupSession(key); managed != nil {
				activeID = managed.state.Actor().SessionID()
			}
			detail, showErr := runtime.store.ShowSession(ctx, activeID)
			if showErr != nil {
				return "", nil
			}
			if fillErr := fillSessionContext(ctx, runtime.store, &detail); fillErr != nil || detail.Context == nil {
				return "", nil
			}
			return fmt.Sprintf("%d / %d (%.1f%%)", detail.Context.EstimatedTokens, detail.Context.ContextWindow, detail.Context.Percent), nil
		},
		ExpandSkill: func(ctx context.Context, line string) (string, bool, error) {
			expanded, err := runtime.expandSkillCommand(ctx, line)
			if err != nil {
				return "", false, err
			}
			return expanded, expanded != line, nil
		},
		QueueCommand: func(ctx context.Context, key, rawArgs string, effect *localplane.Effect) (string, error) {
			managed, err := runtime.session(ctx, key)
			if err != nil {
				return "", err
			}
			managed.lifecycle.RLock()
			defer managed.lifecycle.RUnlock()
			if err := runtime.checkSessionOperation("app.local_command.queue", key, managed); err != nil {
				return "", err
			}
			if strings.TrimSpace(rawArgs) == "" {
				enabled := !managed.state.Actor().QueueMode()
				managed.state.Actor().SetQueueMode(enabled)
				if effect != nil {
					effect.QueueMode = &enabled
				}
				if enabled {
					return "queue mode on: new messages wait for the current turn", nil
				}
				return "queue mode off: new messages interrupt the current turn", nil
			}
			text, err := runtime.expandSkillCommand(ctx, rawArgs)
			if err != nil {
				return "", err
			}
			if err := managed.state.Actor().SubmitQueued(ctx, text); err != nil {
				return "", err
			}
			if effect != nil {
				effect.Queued = true
				effect.SessionID = managed.state.Actor().SessionID()
			}
			return fmt.Sprintf("queued (%d pending)", managed.state.Actor().Pending()), nil
		},
		CompactCommand: func(ctx context.Context, key string, effect *localplane.Effect) (string, error) {
			managed, err := runtime.session(ctx, key)
			if err != nil {
				return "", err
			}
			managed.lifecycle.RLock()
			defer managed.lifecycle.RUnlock()
			if err := runtime.checkSessionOperation("app.local_command.compact", key, managed); err != nil {
				return "", err
			}
			before, _ := managed.state.Runner().ContextEstimate(ctx, managed.state.Actor().SessionID())
			result, err := managed.state.Actor().Compact(ctx)
			if err != nil {
				return "", err
			}
			if result.PreviousSessionID != "" && result.PreviousSessionID != result.SessionID {
				runtime.approvals.ClearSession(result.PreviousSessionID)
			}
			if effect != nil {
				effect.SessionID = managed.state.Actor().SessionID()
			}
			text, note := chatrt.CompactSummaryText(result)
			if result.Compressed {
				after, _ := managed.state.Runner().ContextEstimate(ctx, managed.state.Actor().SessionID())
				if before.EstimatedTokens > 0 || after.EstimatedTokens > 0 {
					text += fmt.Sprintf("\ncontext: %d -> %d tokens", before.EstimatedTokens, after.EstimatedTokens)
				}
			}
			if note != "" {
				text += "\n" + note
			}
			return text, nil
		},
		SessionModel: func(ctx context.Context, key string) (string, error) {
			managed, err := runtime.session(ctx, key)
			if err != nil {
				return "", err
			}
			return managed.currentModel(), nil
		},
		SwitchModel:  runtime.SwitchModel,
		ReloadSkills: runtime.ReloadSkills,
		RunDoctor: func(ctx context.Context, home, profile string) (ops.DoctorReport, error) {
			return RunDoctor(ctx, DoctorOptions{Home: home, Profile: profile})
		},
		ReadLogs: func(home, configured string, limit int) (string, []string, error) {
			path := telemetry.RuntimeLogPath(home, configured)
			lines, err := telemetry.ReadLogTail(path, limit)
			return path, lines, err
		},
		PendingApprovals: func() []approval.Request { return runtime.approvals.Pending() },
		LookupApprovalSessions: func(key string) (map[string]struct{}, bool) {
			managed := runtime.lookupSession(key)
			if managed == nil {
				return nil, false
			}
			return managed.knownSessionIDs(), true
		},
		ResolveDecision: func(id string, decision approval.Decision) error {
			return runtime.approvals.Resolve(id, decision)
		},
		ConfirmAlways: func(ctx context.Context, id string) error {
			return runtime.approvals.ConfirmAlways(ctx, id)
		},
		ClearSession: func(sessionID string) { runtime.approvals.ClearSession(sessionID) },
	}
	inner, err := localplane.NewCommandPlane(host)
	if err != nil {
		return nil, err
	}
	return &localCommandPlane{inner: inner, runtime: runtime, limiter: inner.Limiter()}, nil
}

func (p *localCommandPlane) Command(ctx context.Context, key, text string, queue bool) (localapi.CommandResponse, error) {
	resp, err := p.inner.Command(ctx, key, text, queue)
	if err != nil {
		return localapi.CommandResponse{}, err
	}
	return localapi.CommandResponse{
		Key: resp.Key, SessionID: resp.SessionID, Outcome: resp.Outcome, Name: resp.Name,
		Text: resp.Text, Rejection: resp.Rejection, ErrorCode: resp.ErrorCode,
		QueueMode: resp.QueueMode, Queued: resp.Queued, RetryAfterMS: resp.RetryAfterMS,
	}, nil
}

func (p *localCommandPlane) execute(ctx context.Context, request gateway.CommandRequest, effect *localplane.Effect) (gateway.CommandResult, error) {
	return p.inner.Execute(ctx, request, effect)
}

type skillstoreManager = skillstore.Manager
type memoryManager = memorystore.Manager

var _ = telemetry.ReadLogTail

func gatewayToModelError(op string, err error) error {
	return localplane.GatewayToModelError(op, err)
}

func findPendingApproval(pending []approval.Request, id string) (approval.Request, bool) {
	return localplane.FindPendingApproval(pending, id)
}

func mapApprovalGatewayError(err error) error {
	return localplane.MapApprovalGatewayError(err)
}

func privateOnlyAllowed(request gateway.CommandRequest) bool {
	return localplane.PrivateOnlyAllowed(request)
}

func (p *localCommandPlane) Execute(ctx context.Context, request gateway.CommandRequest, effect *localplane.Effect) (gateway.CommandResult, error) {
	return p.inner.Execute(ctx, request, effect)
}
