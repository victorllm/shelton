package app

import (
	"context"
	"errors"
	"fmt"
	"shelton/internal/agent"
	"shelton/internal/approval"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/session"
	"strings"
	"time"
)

// Submit implements localapi.Runtime.
func (r *Runtime) Submit(ctx context.Context, key, text string, queue bool) (localapi.Submitted, error) {
	return r.SubmitContent(ctx, key, text, nil, queue)
}

// SubmitContent submits text plus attachment references. Attachments must
// already exist in this profile's attachment store; raw bytes are rejected.
func (r *Runtime) SubmitContent(ctx context.Context, key, text string,
	attachments []model.ContentPart, queue bool,
) (localapi.Submitted, error) {
	managed, err := r.session(ctx, key)
	if err != nil {
		return localapi.Submitted{}, err
	}
	text = strings.TrimSpace(text)
	if text == "" && len(attachments) == 0 {
		return localapi.Submitted{}, model.NewError(model.CodeInvalidInput, "app.runtime.submit",
			"message text is empty")
	}
	if len(attachments) > 0 {
		if r.config() != nil && !r.config().Attachments.Enabled {
			return localapi.Submitted{}, model.NewError(model.CodeInvalidInput, "app.runtime.submit",
				"attachments are disabled")
		}
		if len(attachments) > effectiveAttachmentMaxPerMessage(r.config()) {
			return localapi.Submitted{}, model.NewError(model.CodeInvalidInput, "app.runtime.submit",
				"too many attachments")
		}
		for index := range attachments {
			part := &attachments[index]
			if strings.TrimSpace(part.Ref) == "" {
				return localapi.Submitted{}, model.NewError(model.CodeInvalidInput, "app.runtime.submit",
					"attachments must use a stored attachment reference")
			}
			if err := part.Validate(); err != nil {
				return localapi.Submitted{}, model.WrapErrorf(model.CodeInvalidInput,
					"app.runtime.submit", err, "attachment %d", index+1)
			}
		}
	}
	text, err = r.expandSkillCommand(ctx, text)
	if err != nil {
		return localapi.Submitted{}, err
	}
	// A model switch or skills reload mutates the runner. Submissions that
	// arrive during the switch are rejected instead of queueing onto the old
	// runner; the reader lock keeps the window race-free.
	if managed.switching.Load() {
		return localapi.Submitted{}, model.NewError(model.CodeConflict, "app.runtime.submit",
			"session is switching model or reloading skills; retry")
	}
	if err := r.refreshSessionToolsForTurn(ctx, managed); err != nil {
		return localapi.Submitted{}, err
	}
	managed.lifecycle.RLock()
	defer managed.lifecycle.RUnlock()
	if err := r.checkSessionOperation("app.runtime.submit", key, managed); err != nil {
		return localapi.Submitted{}, err
	}
	if managed.switching.Load() {
		return localapi.Submitted{}, model.NewError(model.CodeConflict, "app.runtime.submit",
			"session is switching model or reloading skills; retry")
	}
	settings := r.settings()
	versions := agent.AuditVersions{ConfigRevision: settings.Revision,
		ToolSnapshotVersion: managed.toolVersion, RuntimeStartedAt: settings.StartedAt}
	actorCtx := agent.WithAuditVersions(ctx, versions)
	var submitErr error
	if queue {
		submitErr = managed.actor.SubmitQueuedContent(actorCtx, text, attachments)
	} else {
		submitErr = managed.actor.SubmitContent(actorCtx, text, attachments)
	}
	if submitErr != nil {
		return localapi.Submitted{}, submitErr
	}
	publicID, err := r.store.StableSessionID(ctx, managed.conversationID)
	if err != nil {
		return localapi.Submitted{}, err
	}
	return localapi.Submitted{
		Key:       managed.key,
		SessionID: publicID,
		Queued:    queue,
	}, nil
}

// expandSkillCommand turns a /<skill> [args] line into the user message that
// carries the skill body. Unknown slash text is submitted unchanged, matching
// the standalone one-shot behavior.
func (r *Runtime) expandSkillCommand(ctx context.Context, text string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", model.WrapError(model.CodeCanceled, "app.runtime.skill", err)
	}
	name, args, ok := splitSlashCommand(text)
	if !ok || r.skills == nil {
		return text, nil
	}
	expanded, found, err := r.skills.Command(name, args)
	if err != nil {
		return "", model.WrapError(model.CodeInternal, "app.runtime.skill", err)
	}
	if !found {
		return text, nil
	}
	return expanded, nil
}

// Subscribe implements localapi.Runtime. A delete in flight rejects the
// subscription; an existing subscriber keeps the delete from starting, so a
// stream never outlives the conversation it is watching.
func (r *Runtime) Subscribe(ctx context.Context, key string) (localapi.EventStream, error) {
	managed, err := r.session(ctx, key)
	if err != nil {
		return nil, err
	}
	managed.lifecycle.RLock()
	defer managed.lifecycle.RUnlock()
	if err := r.checkSessionOperation("app.runtime.subscribe", key, managed); err != nil {
		return nil, err
	}
	return managed.events.Subscribe(), nil
}

// ResolveApproval implements localapi.Runtime.
func (r *Runtime) ResolveApproval(ctx context.Context, id, decision string) (localapi.ApprovalResult, error) {
	id = strings.TrimSpace(id)
	decision = strings.ToLower(strings.TrimSpace(decision))
	r.touchApprovalSession(id)
	result := localapi.ApprovalResult{ApprovalID: id}
	switch decision {
	case "confirm":
		err := r.approvals.ConfirmAlways(ctx, id)
		if err != nil {
			return result, mapApprovalError(err)
		}
		result.Decision = string(approval.DecisionAlways)
		return result, nil
	case "once", "session", "deny":
		if err := r.approvals.Resolve(id, approval.Decision(decision)); err != nil {
			return result, mapApprovalError(err)
		}
		result.Decision = decision
		return result, nil
	case "always":
		err := r.approvals.Resolve(id, approval.DecisionAlways)
		if err != nil {
			if errors.Is(err, approval.ErrConfirmationRequired) {
				result.Decision = decision
				result.ConfirmationRequired = true
				return result, nil
			}
			return result, mapApprovalError(err)
		}
		result.Decision = decision
		return result, nil
	default:
		return result, model.NewError(model.CodeInvalidInput, "app.runtime.approval",
			fmt.Sprintf("unsupported approval decision %q", decision))
	}
}

func mapApprovalError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, approval.ErrUnknownRequest):
		return model.WrapError(model.CodeNotFound, "app.runtime.approval", err)
	case errors.Is(err, approval.ErrAlreadyResolved),
		errors.Is(err, approval.ErrConfirmationPending),
		errors.Is(err, approval.ErrDuplicateRequest):
		return model.WrapError(model.CodeConflict, "app.runtime.approval", err)
	case errors.Is(err, approval.ErrSessionRequired),
		errors.Is(err, approval.ErrInvalidDecision),
		errors.Is(err, approval.ErrInvalidRequest):
		return model.WrapError(model.CodeInvalidInput, "app.runtime.approval", err)
	default:
		return model.WrapError(model.CodeInternal, "app.runtime.approval", err)
	}
}

// SessionStatus implements localapi.Runtime.
func (r *Runtime) SessionStatus(ctx context.Context, key string) (localapi.SessionStatus, error) {
	state, err := r.activeSessionState(ctx, key)
	if err != nil {
		return localapi.SessionStatus{}, err
	}
	return localapi.SessionStatus{
		Key:              state.Key,
		SessionID:        state.ID,
		State:            state.State,
		QueueMode:        state.QueueMode,
		Queued:           state.Queued,
		Model:            state.Model,
		Workspace:        state.Workspace,
		Status:           state.Status,
		Messages:         state.MessageCount,
		PendingApprovals: pendingLocalFromContract(state.PendingApprovals),
	}, nil
}

// SwitchModel rebuilds the session runner with modelSpec while the actor is
// idle. The active segment records the new model so a restarted runtime reuses
// it. Submissions during the switch are rejected (see Submit); the lifecycle
// write lock serialises against compact, queue and skills reload.
func (r *Runtime) SwitchModel(ctx context.Context, key, modelSpec string) (string, error) {
	modelSpec = strings.TrimSpace(modelSpec)
	if modelSpec == "" {
		return "", model.NewError(model.CodeInvalidInput, "app.runtime.model", "model is empty")
	}
	managed, err := r.session(ctx, key)
	if err != nil {
		return "", err
	}
	managed.lifecycle.Lock()
	defer managed.lifecycle.Unlock()
	managed.switching.Store(true)
	defer managed.switching.Store(false)

	if r.lookupSession(key) != managed {
		return "", model.NewError(model.CodeConflict, "app.runtime.model",
			"session was replaced; retry")
	}
	if managed.actor.State() != session.StateIdle || managed.actor.Pending() > 0 {
		return "", model.NewError(model.CodeConflict, "app.runtime.model",
			"cannot switch model while a turn is running or queued")
	}
	previous := managed.currentModel()
	if modelSpec == previous {
		return previous, nil
	}
	if _, err := r.router.Resolve(modelSpec); err != nil {
		return "", model.WrapErrorf(model.CodeInvalidInput, "app.runtime.model", err,
			"model %q", modelSpec)
	}
	runner, err := managed.newRunner(modelSpec)
	if err != nil {
		return "", err
	}
	sessionID := managed.actor.SessionID()
	if err := r.store.SetSessionModel(ctx, sessionID, modelSpec); err != nil {
		return "", err
	}
	if err := managed.actor.SwapRunner(runner); err != nil {
		if restoreErr := r.store.SetSessionModel(ctx, sessionID, previous); restoreErr != nil {
			r.logger.Warn("restore session model after failed switch",
				observability.Component("app.runtime"),
				observability.SessionID(sessionID),
				observability.Err(restoreErr))
		}
		return "", err
	}
	// Keep the non-actor reference in sync so ReloadSkills and the next
	// replacement built from this session use the current runner.
	managed.runner = runner
	managed.setModel(modelSpec)
	r.recordModelChange(sessionID, managed.conversationID, previous, modelSpec)
	return modelSpec, nil
}

// ReloadSkills rebuilds and persists the frozen prompt snapshot for the
// session's active segment. The actor must be idle; submissions during the
// reload are rejected just like during a model switch.
func (r *Runtime) ReloadSkills(ctx context.Context, key string) (string, error) {
	managed, err := r.session(ctx, key)
	if err != nil {
		return "", err
	}
	managed.lifecycle.Lock()
	defer managed.lifecycle.Unlock()
	managed.switching.Store(true)
	defer managed.switching.Store(false)

	if r.lookupSession(key) != managed {
		return "", model.NewError(model.CodeConflict, "app.runtime.skills",
			"session was replaced; retry")
	}
	if managed.actor.State() != session.StateIdle || managed.actor.Pending() > 0 {
		return "", model.NewError(model.CodeConflict, "app.runtime.skills",
			"cannot reload skills while a turn is running or queued")
	}
	sessionID := managed.actor.SessionID()
	if err := managed.runner.ReloadPrompt(ctx, sessionID); err != nil {
		return "", err
	}
	return sessionID, nil
}

func (r *Runtime) recordModelChange(sessionID, conversationID, from, to string) {
	if r.audit == nil {
		return
	}
	r.audit.Write(observability.AuditEvent{
		Time:           time.Now().UTC(),
		Type:           "session.model.changed",
		SessionID:      sessionID,
		ConversationID: conversationID,
		Detail:         fmt.Sprintf("from=%s to=%s", from, to),
	})
}
