package app

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"shelton/internal/agent"
	"shelton/internal/app/agentops"
	"shelton/internal/app/kernel"
	"shelton/internal/approval"
	"shelton/internal/contract"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/session"
)

// runtime_session_adapter.go concentrates localapi/session facade adapters over kernel session ownership.

func (r *Runtime) stampStableEventID(event *model.Event) {
	if r == nil || r.core == nil {
		return
	}
	r.core.StampStableEventID(event, r.sessionStableEventID)
}

// OpenSession implements localapi.Runtime through the kernel read/open plan.
func (r *Runtime) OpenSession(ctx context.Context, key, workspace string) (localapi.SessionStatus, error) {
	if _, err := r.core.OpenSessionRead(ctx, kernel.OpenSessionReadSpec{
		Key: key, RequestedWorkspace: workspace,
		ResolveWorkspace: r.workspaces.Resolve,
		SameWorkspace:    agentops.SameWorkspace,
		OpenManaged: func(ctx context.Context, key, resolved string) (*runtimeSession, error) {
			return r.openManagedSessionFor(ctx, key, resolved)
		},
		CloseManaged: r.closeManagedSession,
		EnforceCap:   r.enforceSessionCapExcept,
	}); err != nil {
		return localapi.SessionStatus{}, err
	}
	return r.SessionStatus(ctx, key)
}

// SessionExists implements localapi.Runtime. It only reads the persisted
// binding: an unknown key returns false and no conversation is created.
func (r *Runtime) SessionExists(ctx context.Context, key string) (bool, error) {
	return r.sessionLifecycle.Exists(ctx, key)
}

// ResolveSession implements localapi.Runtime. It follows compression to the
// conversation's active segment and never creates a session, actor or binding.
func (r *Runtime) ResolveSession(ctx context.Context, identifier string) (localapi.SessionResolve, error) {
	if err := ctx.Err(); err != nil {
		return localapi.SessionResolve{}, model.WrapError(model.CodeCanceled,
			"app.runtime.resolve_session", err)
	}
	ref, err := r.sessionLifecycle.Resolve(ctx, identifier)
	if err != nil {
		return localapi.SessionResolve{}, err
	}
	return localapi.SessionResolve{
		SessionID: ref.ID, SessionKey: ref.Key,
		Source: ref.Source, Status: ref.Status, Active: ref.Active,
	}, nil
}

// publicSessionID resolves the stable session id bound to key. It is read-only
// and returns "" when the key has no persisted binding yet.
func (r *Runtime) publicSessionID(ctx context.Context, key string) string {
	publicID, err := r.sessionLifecycle.PublicSessionID(ctx, key)
	if err != nil {
		return ""
	}
	return publicID
}

// Interrupt implements localapi.Runtime.
func (r *Runtime) Interrupt(ctx context.Context, key string) (bool, error) {
	return r.core.InterruptSession(ctx, key, r.session, func(conversationID string) {
		if r.subagents != nil {
			r.subagents.CancelParent(conversationID)
		}
	})
}

// NewSession implements localapi.Runtime through the kernel new-session plan.
func (r *Runtime) NewSession(ctx context.Context, key string) (string, error) {
	return r.core.NewSessionRead(ctx, kernel.NewSessionReadSpec{
		Key: key,
		CancelQueued: func(ctx context.Context, key string) error {
			_, err := r.store.CancelQueuedSessionMessages(ctx, key, "session_new")
			return err
		},
		OnCancelQueuedError: func(err error) {
			r.logger.Warn("cancel queued messages for /new failed",
				observability.Component("app.runtime"), observability.Err(err))
		},
		CancelSubagents: func(conversationID string) {
			if r.subagents != nil {
				r.subagents.CancelParent(conversationID)
			}
		},
		WorkspaceFor: r.workspaceForConversation,
		BindingFor: func(ctx context.Context, key string) (kernel.Binding, error) {
			binding, err := r.store.Binding(ctx, key)
			if err != nil {
				return kernel.Binding{}, err
			}
			return toKernelBinding(binding), nil
		},
		DefaultWorkspace: r.defaultWorkspace,
		CreateConversation: func(ctx context.Context, modelSpec, parent, workspace string) (string, string, error) {
			return r.createConversation(ctx, modelSpec, time.Now().UTC(), parent, workspace)
		},
		BindSession: func(ctx context.Context, binding kernel.Binding) error {
			return r.store.BindSession(ctx, fromKernelBinding(binding))
		},
		NewRuntimeSession: r.newRuntimeSession,
		CloseManaged: func(ctx context.Context, state *runtimeSession) error {
			return r.closeManagedSession(ctx, state)
		},
		EnforceCap:   r.enforceSessionCapExcept,
		DefaultModel: func() string { return r.config().Model.Default },
	})
}

// Messages implements localapi.Runtime through the kernel history read path.
func (r *Runtime) Messages(ctx context.Context, key string, limit int) (localapi.Messages, error) {
	page, err := r.core.ReadMessages(ctx, key, limit, r.session)
	if err != nil {
		return localapi.Messages{}, err
	}
	messages := make([]localapi.Message, 0, len(page.Messages))
	for _, message := range page.Messages {
		messages = append(messages, localapi.Message{
			ID: message.ID, Role: string(message.Role), Text: message.Text(),
			HasToolCalls: message.HasToolCalls(), CreatedAt: message.CreatedAt,
		})
	}
	return localapi.Messages{Key: page.Key, SessionID: page.SessionID, Messages: messages}, nil
}

// lookupSession returns the already-open managed session for key without
// creating one. It is used for read-only policy checks, where creating a
// session as a side effect would be wrong. A successful lookup refreshes the
// LRU position because command and approval gates use this path.
func (r *Runtime) lookupSession(key string) *runtimeSession {
	key = strings.TrimSpace(key)
	if r == nil || r.core == nil {
		return nil
	}
	return r.core.LookupSession(key)
}

func (r *Runtime) session(ctx context.Context, key string) (*runtimeSession, error) {
	key = strings.TrimSpace(key)
	if err := session.ValidateKey(key); err != nil {
		return nil, err
	}
	var managed *runtimeSession
	managed, err := r.core.ResolveOrCreateSession(ctx, key, func(ctx context.Context, key string) (*runtimeSession, error) {
		return r.openManagedSessionFor(ctx, key, "")
	})
	if err != nil {
		return nil, err
	}
	r.enforceSessionCapExcept(key)
	return managed, nil
}

// workspaceForConversation resolves the persisted workspace through the kernel helper.
func (r *Runtime) workspaceForConversation(ctx context.Context, conversationID string) (string, error) {
	return kernel.ResolveWorkspaceForConversation(ctx, conversationID, kernel.WorkspaceResolveSpec{
		GetConversation:  r.store.GetConversation,
		DefaultWorkspace: r.defaultWorkspace,
		Resolve:          r.workspaces.Resolve,
	})
}

// Submit implements localapi.Runtime.
func (r *Runtime) Submit(ctx context.Context, key, text string, queue bool) (localapi.Submitted, error) {
	return r.SubmitContent(ctx, key, text, nil, queue)
}

// SubmitContent submits text plus attachment references. Attachments must
// already exist in this profile's attachment store; raw bytes are rejected.
func (r *Runtime) SubmitContent(ctx context.Context, key, text string,
	attachments []model.ContentPart, queue bool,
) (localapi.Submitted, error) {
	submitted, _, err := r.submitContent(ctx, key, text, attachments, queue, "", nil)
	return submitted, err
}

// submitContent is the shared accept path for local and external messages. When
// delivery is non-nil, the durable queue row and TurnDelivery are inserted in
// one transaction before the message is handed to the session actor.
func (r *Runtime) submitContent(ctx context.Context, key, text string,
	attachments []model.ContentPart, queue bool, queueID string, delivery *model.TurnDelivery,
) (localapi.Submitted, string, error) {
	var attachmentsEnabled bool
	var maxAttachments int
	if cfg := r.config(); cfg != nil {
		attachmentsEnabled = cfg.Attachments.Enabled
		maxAttachments = effectiveAttachmentMaxPerMessage(cfg)
	}
	result, err := kernel.SubmitSession(ctx, kernel.SubmitSessionSpec{
		Key: key, Text: text, Attachments: attachments, Queue: queue,
		QueueID: queueID, Delivery: delivery,
		ResolveSession: r.session,
		ExpandSkill:    r.expandSkillCommand,
		RefreshTools:   r.refreshSessionToolsForTurn,
		CheckOperation: func(op, key string, state *runtimeSession) error {
			return r.checkSessionOperation(op, key, state)
		},
		StableSessionID: r.store.StableSessionID,
		Settings:        r.settings,
		NewID:           kernel.NewID,
		Now:             func() time.Time { return time.Now().UTC() },
		AcceptDelivery: func(ctx context.Context, message model.SessionQueueMessage, d model.TurnDelivery) error {
			return r.store.AcceptSessionMessageWithDelivery(ctx, message, d, 16)
		},
		TransitionDelivery: func(ctx context.Context, id string, from, to model.TurnDeliveryState,
			update model.TurnDeliveryUpdate, at time.Time) error {
			_, err := r.store.TransitionTurnDelivery(ctx, id, from, to, update, at)
			return err
		},
	}, attachmentsEnabled, maxAttachments)
	if err != nil {
		return localapi.Submitted{}, "", err
	}
	return localapi.Submitted{Key: result.Key, SessionID: result.SessionID, Queued: result.Queued}, result.QueueID, nil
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
func (r *Runtime) Subscribe(ctx context.Context, key string) (contract.ModelEventStream, error) {
	return r.core.SubscribeSession(ctx, key, r.session,
		func(op, key string, state *runtimeSession) error {
			return r.checkSessionOperation(op, key, state)
		})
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
	return kernel.SwitchModel(ctx, kernel.SwitchModelSpec{
		Key: key, ModelSpec: modelSpec, Slog: r.logger,
		ResolveSession: r.session,
		LookupSession:  r.lookupSession,
		ResolveModel: func(spec string) error {
			if _, err := r.router.Resolve(spec); err != nil {
				return model.WrapErrorf(model.CodeInvalidInput, "app.runtime.model", err, "model %q", spec)
			}
			return nil
		},
		NewRunner:       r.newManagedSessionRunner,
		SetSessionModel: r.store.SetSessionModel,
		SwapRunner: func(state *runtimeSession, runner *agent.Runner) error {
			return state.Actor().SwapRunner(runner)
		},
		RecordModelChange: r.recordModelChange,
	})
}

// DeleteSession implements localapi.Runtime. It previews or deletes one
// conversation cascade while the runtime is live (design.md §30.5).
//
// The deleting marker is installed before the actor is touched, so submissions,
// subscriptions and commands that arrive afterwards fail with
// SESSION_DELETING instead of racing the cascade. A dry run never installs the
// marker and never writes.
func (r *Runtime) DeleteSession(ctx context.Context, key string,
	request localapi.SessionDeleteRequest,
) (localapi.SessionDeleteResult, error) {
	dryRun, plan, err := r.core.DeleteSessionRead(ctx, kernel.DeleteSessionSpec{
		Key: key, DryRun: request.DryRun, Confirm: request.Confirm,
		CheckDeleteable: r.checkSessionDeleteable,
		PreviewDelete: func(ctx context.Context, key string) (model.SessionDeletePlan, error) {
			return r.store.PreviewSessionDelete(ctx, model.SessionDeleteTarget{Session: key})
		},
		DeleteConversation: func(ctx context.Context, key string) (model.SessionDeletePlan, error) {
			return r.store.DeleteSessionConversation(ctx, model.SessionDeleteTarget{Session: key})
		},
		BeginSpec: kernel.BeginSessionDeleteSpec{
			Key: key,
			Binding: func(ctx context.Context, key string) (kernel.Binding, error) {
				binding, err := r.store.Binding(ctx, key)
				if err != nil {
					return kernel.Binding{}, err
				}
				return toKernelBinding(binding), nil
			},
			Pending: func() []approval.Request {
				if r.approvals == nil {
					return nil
				}
				return r.approvals.Pending()
			},
			UnfinishedSubagent: func(conversationID string) bool {
				return r.subagents != nil && r.subagents.HasUnfinishedForParent(conversationID)
			},
			CloseManaged: r.closeManagedSession,
		},
		ClearApprovals: func(sessionIDs []string) {
			if r.approvals == nil {
				return
			}
			for _, sessionID := range sessionIDs {
				r.approvals.ClearSession(sessionID)
			}
		},
		AuditDeleted: func(plan model.SessionDeletePlan) {
			writeSessionDeletedAudit(r.config().Logging.AuditFile, plan)
		},
	})
	if err != nil {
		return localapi.SessionDeleteResult{}, err
	}
	return localapi.SessionDeleteResult{DryRun: dryRun, Deleted: !dryRun, SessionDeletePlan: plan}, nil
}

// checkSessionOperation rejects work on a session whose delete is in flight or
// which has been replaced while the caller waited for the lifecycle lock.
// Caller holds the session's lifecycle lock.
func (r *Runtime) checkSessionOperation(op, key string, managed *runtimeSession) error {
	if r.sessionDeleting(key) {
		return kernel.SessionDeletingError()
	}
	if managed == nil || managed.IsClosed() || r.lookupSession(key) != managed {
		return model.NewError(model.CodeConflict, op, "session was replaced; retry")
	}
	return nil
}

// checkSessionDeleteable applies the runtime-only live-state preconditions for
// a dry run. It does not install the deleting marker, so a concurrent turn can
// start after the check; the preview is advisory either way.
func (r *Runtime) checkSessionDeleteable(ctx context.Context, key string) error {
	return r.core.CheckSessionDeleteable(ctx, kernel.SessionDeleteCheckSpec{
		Key: key,
		Pending: func() []approval.Request {
			if r.approvals == nil {
				return nil
			}
			return r.approvals.Pending()
		},
		UnfinishedSubagent: func(conversationID string) bool {
			return r.subagents != nil && r.subagents.HasUnfinishedForParent(conversationID)
		},
	})
}

// beginSessionDelete installs the deleting marker, tears down an idle actor
// while holding its lifecycle write lock, and keeps createMu locked through the
// caller's cascade so no new actor can bind to the conversation mid-delete. On
// success the caller must call finishSessionDelete. On error every lock and the
// marker are released here.
func (r *Runtime) beginSessionDelete(ctx context.Context, key string) (*runtimeSession, error) {
	return r.core.BeginSessionDelete(ctx, kernel.BeginSessionDeleteSpec{
		Key: key,
		Binding: func(ctx context.Context, key string) (kernel.Binding, error) {
			binding, err := r.store.Binding(ctx, key)
			if err != nil {
				return kernel.Binding{}, err
			}
			return toKernelBinding(binding), nil
		},
		Pending: func() []approval.Request {
			if r.approvals == nil {
				return nil
			}
			return r.approvals.Pending()
		},
		UnfinishedSubagent: func(conversationID string) bool {
			return r.subagents != nil && r.subagents.HasUnfinishedForParent(conversationID)
		},
		CloseManaged: r.closeManagedSession,
	})
}

// otherSessionForConversation reports another resident key bound to the same
// conversation. Caller holds createMu.
func (r *Runtime) otherSessionForConversation(conversationID string, exclude *runtimeSession) string {
	return r.core.OtherSessionForConversation(conversationID, exclude)
}

// sessionDeletePreconditions requires an idle actor with no queued message,
// live subscriber, pending approval or unfinished subagent batch. Caller holds
// the lifecycle write lock or read lock.
func (r *Runtime) sessionDeletePreconditions(managed *runtimeSession) error {
	var pending []approval.Request
	if r.approvals != nil {
		pending = r.approvals.Pending()
	}
	return kernel.SessionDeletePreconditions(managed, func() []approval.Request { return pending },
		r.subagents != nil && managed != nil && r.subagents.HasUnfinishedForParent(managed.ConversationID()))
}

// finishSessionDelete releases the actor lifecycle lock (when one was removed
// from the cache), clears the deleting marker and finally releases createMu.
// Submit checks the marker under the lifecycle lock and session creation
// re-checks it under createMu, so no waiter can slip in between.
func (r *Runtime) finishSessionDelete(key string, managed *runtimeSession) {
	r.core.FinishSessionDelete(key, managed)
}

func (r *Runtime) runtimeClearDeleting(key string) {
	r.core.ClearSessionDeleting(key)
}

// sessionDeleting reports whether a delete has installed the marker for key.
func (r *Runtime) sessionDeleting(key string) bool {
	key = strings.TrimSpace(key)
	return r.core.SessionDeleting(key)
}

// ResumeSession continues a conversation and rebinds a session key to its
// active segment. Old actors for the key are closed only after all idle/queue
// checks pass.
func (r *Runtime) resumeSession(ctx context.Context, identifier string,
	request contract.ResumeRequest,
) (kernel.SessionLifecycleResult, error) {
	return r.core.ResumeSessionRead(ctx, kernel.ResumeSessionReadSpec{
		Identifier: identifier, Request: request,
		CheckConversationIdle: r.checkConversationIdle,
		ResumeConversation: func(ctx context.Context, identifier, key, sessionID string, switchKey bool, now time.Time) (kernel.ResumeConversationResult, error) {
			result, err := r.store.ResumeConversation(ctx, identifier, key, sessionID, switchKey, now)
			if err != nil {
				return kernel.ResumeConversationResult{}, err
			}
			return kernel.ResumeConversationResult{ConversationID: result.ConversationID,
				SessionKey: result.SessionKey, Created: result.Created,
				FollowedCompression: result.FollowedCompression}, nil
		},
		CloseKeyActor: r.closeKeyActor,
		StableID:      r.store.StableSessionID,
		Now:           func() time.Time { return time.Now().UTC() },
		NewID:         kernel.NewID,
	})
}

// ForkSession copies a completed conversation transcript and binds a new key.
func (r *Runtime) forkSession(ctx context.Context, identifier string,
	request contract.ForkRequest,
) (kernel.SessionLifecycleResult, error) {
	return r.core.ForkSessionRead(ctx, kernel.ForkSessionReadSpec{
		Identifier: identifier, Request: request,
		Binding: func(ctx context.Context, key string) (kernel.Binding, error) {
			binding, err := r.store.Binding(ctx, key)
			if err != nil {
				return kernel.Binding{}, err
			}
			return toKernelBinding(binding), nil
		},
		CheckConversationIdle: r.checkConversationIdle,
		ForkConversation: func(ctx context.Context, identifier, conversationID, sessionID, key, title string, boundary int64, now time.Time) (kernel.ForkConversationResult, error) {
			result, err := r.store.ForkConversation(ctx, identifier, conversationID, sessionID, key, title, boundary, now)
			if err != nil {
				return kernel.ForkConversationResult{}, err
			}
			return kernel.ForkConversationResult{ConversationID: result.ConversationID,
				SessionKey: result.SessionKey, MessageCount: result.MessageCount}, nil
		},
		StableID: r.store.StableSessionID,
		Now:      func() time.Time { return time.Now().UTC() },
		NewID:    kernel.NewID,
	})
}

// ArchiveSession hides a conversation through the kernel lifecycle helper.
func (r *Runtime) archiveSession(ctx context.Context, identifier string,
	request contract.ArchiveRequest,
) (kernel.SessionLifecycleResult, error) {
	return r.core.ArchiveSessionRead(ctx, kernel.ArchiveSessionReadSpec{
		Identifier: identifier, Request: request,
		ResolveConversation:     r.sessionResolver.ResolveConversation,
		ArchiveConversation:     r.store.ArchiveConversation,
		CloseConversationActors: r.closeConversationActors,
		StableID:                r.store.StableSessionID,
		Now:                     func() time.Time { return time.Now().UTC() },
	})
}

// UnarchiveSession restores visibility through the kernel lifecycle helper.
func (r *Runtime) unarchiveSession(ctx context.Context, identifier string) (kernel.SessionLifecycleResult, error) {
	return r.core.UnarchiveSessionRead(ctx, kernel.UnarchiveSessionReadSpec{
		Identifier:            identifier,
		UnarchiveConversation: r.store.UnarchiveConversation,
		ResolveConversation:   r.sessionResolver.ResolveConversation,
		StableID:              r.store.StableSessionID,
	})
}

func (r *Runtime) checkLifecycleKeyIdle(key string) error {
	return r.core.CheckLifecycleKeyIdle(key)
}

func (r *Runtime) checkConversationIdle(ctx context.Context, identifier string) error {
	conversationID, _, _, err := r.sessionResolver.ResolveConversation(ctx, identifier)
	if err != nil {
		return err
	}
	return r.checkConversationIdleByID(conversationID)
}

func (r *Runtime) checkConversationIdleByID(conversationID string) error {
	return r.core.CheckConversationIdleByID(conversationID)
}

func (r *Runtime) closeKeyActor(ctx context.Context, key string) error {
	return r.core.CloseKeyActor(ctx, key, r.closeManagedSession)
}

func (r *Runtime) closeConversationActors(ctx context.Context, conversationID string) {
	r.core.CloseConversationActors(ctx, conversationID, r.closeManagedSession)
}

func (r *Runtime) ResumeSession(ctx context.Context, identifier string,
	request localapi.SessionResumeRequest,
) (localapi.SessionLifecycleResult, error) {
	result, err := r.resumeSession(ctx, identifier, contract.ResumeRequest{Key: request.Key, Switch: request.Switch})
	return localapi.SessionLifecycleResult{SessionID: result.SessionID, SessionKey: result.SessionKey,
		Created: result.Created, FollowedCompression: result.FollowedCompression,
		MessageCount: result.MessageCount, Archived: result.Archived}, err
}

func (r *Runtime) ForkSession(ctx context.Context, identifier string,
	request localapi.SessionForkRequest,
) (localapi.SessionLifecycleResult, error) {
	result, err := r.forkSession(ctx, identifier, contract.ForkRequest{Key: request.Key,
		Title: request.Title, BeforeMessageID: request.BeforeMessageID})
	return localapi.SessionLifecycleResult{SessionID: result.SessionID, SessionKey: result.SessionKey,
		MessageCount: result.MessageCount, Archived: result.Archived}, err
}

func (r *Runtime) ArchiveSession(ctx context.Context, identifier string,
	request localapi.SessionArchiveRequest,
) (localapi.SessionLifecycleResult, error) {
	result, err := r.archiveSession(ctx, identifier, contract.ArchiveRequest{Reason: request.Reason})
	return localapi.SessionLifecycleResult{SessionID: result.SessionID, SessionKey: result.SessionKey,
		Archived: result.Archived}, err
}

func (r *Runtime) UnarchiveSession(ctx context.Context, identifier string) (localapi.SessionLifecycleResult, error) {
	result, err := r.unarchiveSession(ctx, identifier)
	return localapi.SessionLifecycleResult{SessionID: result.SessionID, SessionKey: result.SessionKey,
		Archived: result.Archived}, err
}

func (r *Runtime) recoverSessionQueue(ctx context.Context) error {
	if r.store == nil {
		return nil
	}
	retention := 30
	if r.config() != nil && r.config().Agent.QueueRetentionDays > 0 {
		retention = r.config().Agent.QueueRetentionDays
	}
	return kernel.RecoverSessionQueue(ctx, time.Now().UTC(), retention,
		r.store.RecoverSessionQueue,
		func(ctx context.Context, before time.Time) error {
			_, err := r.store.PruneSessionQueue(ctx, before)
			return err
		},
		func(count int) {
			r.logger.Warn("marked dispatched queued messages interrupted",
				observability.Component("app.runtime"), slog.Int("count", count))
		})
}

func (r *Runtime) recoverTurnDeliveries(ctx context.Context) error {
	if r.store == nil {
		return nil
	}
	count, err := r.store.RecoverTurnDeliveries(ctx, time.Now().UTC())
	if err != nil {
		return err
	}
	repaired, reconcileErr := r.store.ReconcileTurnDeliveries(ctx, time.Now().UTC())
	if reconcileErr != nil {
		return reconcileErr
	}
	count += repaired
	if count > 0 {
		r.logger.Warn("reconciled non-terminal turn deliveries after restart",
			observability.Component("app.runtime"),
			slog.Int("count", count))
	}
	return nil
}

// SessionQueue returns a non-content durable queue view for one key.
func (r *Runtime) SessionQueue(ctx context.Context, key string, limit int) (localapi.QueueStatus, error) {
	status, err := r.core.ReadSessionQueue(ctx, key, limit,
		r.store.ListQueuedSessionMessages, r.store.SessionQueueDepth)
	if err != nil {
		return localapi.QueueStatus{}, err
	}
	out := localapi.QueueStatus{Key: status.Key, Queued: status.Queued}
	for _, item := range status.Items {
		out.Items = append(out.Items, localapi.QueueItem{
			ID: item.ID, Source: item.Source, CreatedAt: item.CreatedAt,
			AttachmentCount: item.AttachmentCount, TextBytes: item.TextBytes,
		})
	}
	return out, nil
}
