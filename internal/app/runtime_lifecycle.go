package app

import (
	"context"
	"shelton/internal/agent"
	agentevent "shelton/internal/agent/event"
	"shelton/internal/app/agentops"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/provider/factory"
	"shelton/internal/session"
	"shelton/internal/store/sqlite"
	"shelton/internal/tool"
	"strings"
	"time"
)

// OpenSession implements localapi.Runtime. It creates or reopens key with the
// requested workspace and returns the resulting status. A session's workspace
// is fixed once its conversation exists; reopening with a different workspace
// returns a conflict instead of silently moving the session.
func (r *Runtime) OpenSession(ctx context.Context, key, workspace string) (localapi.SessionStatus, error) {
	key = strings.TrimSpace(key)
	if err := session.ValidateKey(key); err != nil {
		return localapi.SessionStatus{}, err
	}
	// An empty request means "use the workspace saved with the session". Only
	// an explicit request is resolved and compared; resolving empty to the
	// default here would conflict with persisted non-default workspaces.
	requested := strings.TrimSpace(workspace)
	resolved := ""
	if requested != "" {
		var err error
		resolved, err = r.workspaces.Resolve(requested)
		if err != nil {
			return localapi.SessionStatus{}, err
		}
	}

	r.createMu.Lock()
	if r.sessionDeleting(key) {
		r.createMu.Unlock()
		return localapi.SessionStatus{}, sessionDeletingError()
	}
	if managed := r.lookupSession(key); managed != nil {
		if resolved != "" && !agentops.SameWorkspace(managed.workspace, resolved) {
			r.createMu.Unlock()
			return localapi.SessionStatus{}, model.NewError(model.CodeConflict,
				"app.runtime.workspace", "the session is already bound to a different workspace")
		}
		r.createMu.Unlock()
		return r.SessionStatus(ctx, key)
	}
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		r.createMu.Unlock()
		return localapi.SessionStatus{}, model.NewError(model.CodeConflict,
			"app.runtime.open_session", "runtime is shutting down")
	}

	managed, err := r.openManagedSessionFor(ctx, key, resolved)
	if err != nil {
		r.createMu.Unlock()
		return localapi.SessionStatus{}, err
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		r.createMu.Unlock()
		_ = managed.close(context.Background())
		return localapi.SessionStatus{}, model.NewError(model.CodeConflict,
			"app.runtime.open_session", "runtime is shutting down")
	}
	managed.lastUsed = time.Now()
	r.sessions[key] = managed
	r.mu.Unlock()
	r.createMu.Unlock()
	r.enforceSessionCapExcept(key)
	return r.SessionStatus(ctx, key)
}

// SessionExists implements localapi.Runtime. It only reads the persisted
// binding: an unknown key returns false and no conversation is created.
func (r *Runtime) SessionExists(ctx context.Context, key string) (bool, error) {
	key = strings.TrimSpace(key)
	if err := session.ValidateKey(key); err != nil {
		return false, err
	}
	if _, err := r.store.Binding(ctx, key); err != nil {
		if model.IsCode(err, model.CodeNotFound) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// ResolveSession implements localapi.Runtime. It follows compression to the
// conversation's active segment and never creates a session, actor or binding.
func (r *Runtime) ResolveSession(ctx context.Context, identifier string) (localapi.SessionResolve, error) {
	if err := ctx.Err(); err != nil {
		return localapi.SessionResolve{}, model.WrapError(model.CodeCanceled,
			"app.runtime.resolve_session", err)
	}
	resolved, err := r.store.ResolveActiveSession(ctx, identifier)
	if err != nil {
		return localapi.SessionResolve{}, err
	}
	return localapi.SessionResolve{
		SessionID:  resolved.StableSessionID,
		SessionKey: resolved.SessionKey,
		Source:     string(resolved.Source),
		Status:     string(resolved.Status),
		Active:     resolved.Active,
	}, nil
}

// publicSessionID resolves the stable session id bound to key. It is read-only
// and returns "" when the key has no persisted binding yet.
func (r *Runtime) publicSessionID(ctx context.Context, key string) string {
	publicID, err := r.store.PublicSessionID(ctx, key)
	if err != nil {
		return ""
	}
	return publicID
}

// Interrupt implements localapi.Runtime.
func (r *Runtime) Interrupt(ctx context.Context, key string) (bool, error) {
	managed, err := r.session(ctx, key)
	if err != nil {
		return false, err
	}
	interrupted := managed.actor.Interrupt()
	if interrupted && r.subagents != nil {
		r.subagents.CancelParent(managed.conversationID)
	}
	return interrupted, nil
}

// NewSession implements localapi.Runtime. Any running turn for the key is
// canceled and the key is rebound to a fresh conversation.
func (r *Runtime) NewSession(ctx context.Context, key string) (string, error) {
	key = strings.TrimSpace(key)
	if err := session.ValidateKey(key); err != nil {
		return "", err
	}

	r.createMu.Lock()
	defer r.createMu.Unlock()

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return "", model.NewError(model.CodeConflict, "app.runtime.new_session", "runtime is shutting down")
	}
	if _, deleting := r.deleting[key]; deleting {
		r.mu.Unlock()
		return "", sessionDeletingError()
	}
	old := r.sessions[key]
	delete(r.sessions, key)
	r.mu.Unlock()
	if _, err := r.store.CancelQueuedSessionMessages(ctx, key, "session_new"); err != nil {
		r.logger.Warn("cancel queued messages for /new failed",
			observability.Component("app.runtime"),
			observability.Err(err))
	}
	if old != nil {
		old.beginClose()
		if r.subagents != nil {
			r.subagents.CancelParent(old.conversationID)
		}
	}

	// A new conversation stays in the workspace the key was already using.
	// Without this, `/new` (and ACP session/new on an existing key) would
	// silently move the session back to the default directory.
	workspace := r.defaultWorkspace
	if old != nil {
		workspace = old.workspace
	} else if binding, bindingErr := r.store.Binding(ctx, key); bindingErr == nil {
		resolved, resolveErr := r.workspaceForConversation(ctx, binding.ConversationID)
		if resolveErr != nil {
			return "", resolveErr
		}
		workspace = resolved
	} else if !model.IsCode(bindingErr, model.CodeNotFound) {
		return "", bindingErr
	}

	now := time.Now().UTC()
	conversationID, sessionID, err := r.createConversation(ctx, r.config().Model.Default, now, "", workspace)
	if err != nil {
		return "", err
	}
	if err := r.store.BindSession(ctx, sqlite.Binding{
		SessionKey:      key,
		ConversationID:  conversationID,
		ActiveSessionID: sessionID,
		UpdatedAt:       now,
	}); err != nil {
		return "", err
	}
	managed, err := r.newRuntimeSession(ctx, key, conversationID, sessionID, r.config().Model.Default, workspace)
	if err != nil {
		return "", err
	}
	r.mu.Lock()
	r.sessions[key] = managed
	r.mu.Unlock()

	if old != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), runtimeShutdownTimeout)
		defer cancel()
		if err := old.close(closeCtx); err != nil {
			r.logger.Warn("close previous session",
				observability.Component("app.runtime"),
				observability.SessionID(old.currentSessionID()),
				observability.Err(err))
		}
	}
	r.enforceSessionCapExcept(key)
	return sessionID, nil
}

// Messages implements localapi.Runtime.
func (r *Runtime) Messages(ctx context.Context, key string, limit int) (localapi.Messages, error) {
	managed, err := r.session(ctx, key)
	if err != nil {
		return localapi.Messages{}, err
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	sessionID := managed.actor.SessionID()
	history, err := r.store.Messages(ctx, sessionID)
	if err != nil {
		return localapi.Messages{}, err
	}
	displayable := make([]model.Message, 0, len(history))
	for _, message := range history {
		if message.Role == model.RoleUser || message.Role == model.RoleAssistant {
			displayable = append(displayable, message)
		}
	}
	if len(displayable) > limit {
		displayable = displayable[len(displayable)-limit:]
	}
	messages := make([]localapi.Message, 0, len(displayable))
	for _, message := range displayable {
		messages = append(messages, localapi.Message{
			ID:           message.ID,
			Role:         string(message.Role),
			Text:         message.Text(),
			HasToolCalls: message.HasToolCalls(),
			CreatedAt:    message.CreatedAt,
		})
	}
	publicID, err := r.store.StableSessionID(ctx, managed.conversationID)
	if err != nil {
		return localapi.Messages{}, err
	}
	return localapi.Messages{Key: managed.key, SessionID: publicID, Messages: messages}, nil
}

// lookupSession returns the already-open managed session for key without
// creating one. It is used for read-only policy checks, where creating a
// session as a side effect would be wrong. A successful lookup refreshes the
// LRU position because command and approval gates use this path.
func (r *Runtime) lookupSession(key string) *runtimeSession {
	key = strings.TrimSpace(key)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sessions == nil {
		return nil
	}
	managed := r.sessions[key]
	r.touchLocked(managed)
	return managed
}

// session returns the managed session for key, creating it on first use.
func (r *Runtime) session(ctx context.Context, key string) (*runtimeSession, error) {
	key = strings.TrimSpace(key)
	if err := session.ValidateKey(key); err != nil {
		return nil, err
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, model.NewError(model.CodeConflict, "app.runtime.session", "runtime is shutting down")
	}
	if _, deleting := r.deleting[key]; deleting {
		r.mu.Unlock()
		return nil, sessionDeletingError()
	}
	if managed := r.sessions[key]; managed != nil {
		r.touchLocked(managed)
		r.mu.Unlock()
		r.enforceSessionCapExcept(key)
		return managed, nil
	}
	r.mu.Unlock()

	r.createMu.Lock()
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		r.createMu.Unlock()
		return nil, model.NewError(model.CodeConflict, "app.runtime.session", "runtime is shutting down")
	}
	if _, deleting := r.deleting[key]; deleting {
		r.mu.Unlock()
		r.createMu.Unlock()
		return nil, sessionDeletingError()
	}
	if managed := r.sessions[key]; managed != nil {
		r.touchLocked(managed)
		r.mu.Unlock()
		r.createMu.Unlock()
		r.enforceSessionCapExcept(key)
		return managed, nil
	}
	r.mu.Unlock()

	managed, err := r.openManagedSession(ctx, key)
	if err != nil {
		r.createMu.Unlock()
		return nil, err
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		r.createMu.Unlock()
		_ = managed.close(context.Background())
		return nil, model.NewError(model.CodeConflict, "app.runtime.session", "runtime is shutting down")
	}
	managed.lastUsed = time.Now()
	r.sessions[key] = managed
	r.mu.Unlock()
	r.createMu.Unlock()
	r.enforceSessionCapExcept(key)
	return managed, nil
}

// openManagedSession resolves the key's persisted binding or creates a new
// conversation in the default workspace. Caller must hold createMu.
func (r *Runtime) openManagedSession(ctx context.Context, key string) (*runtimeSession, error) {
	return r.openManagedSessionFor(ctx, key, "")
}

// openManagedSessionFor resolves the key's persisted binding or creates a new
// conversation. requestedWorkspace only applies when a new conversation is
// created; an existing conversation always reopens in its persisted workspace,
// and an explicit request for a different one is a conflict. Caller must hold
// createMu.
func (r *Runtime) openManagedSessionFor(ctx context.Context, key, requestedWorkspace string) (*runtimeSession, error) {
	binding, err := r.store.Binding(ctx, key)
	if err != nil {
		if !model.IsCode(err, model.CodeNotFound) {
			return nil, err
		}
		workspace := strings.TrimSpace(requestedWorkspace)
		if workspace == "" {
			workspace = r.defaultWorkspace
		}
		now := time.Now().UTC()
		conversationID, sessionID, err := r.createConversation(ctx, r.config().Model.Default, now, "", workspace)
		if err != nil {
			return nil, err
		}
		if err := r.store.BindSession(ctx, sqlite.Binding{
			SessionKey:      key,
			ConversationID:  conversationID,
			ActiveSessionID: sessionID,
			UpdatedAt:       now,
		}); err != nil {
			return nil, err
		}
		return r.newRuntimeSession(ctx, key, conversationID, sessionID, r.config().Model.Default, workspace)
	}

	conversation, err := r.store.GetConversation(ctx, binding.ConversationID)
	if err != nil {
		return nil, err
	}
	if conversation.ArchivedAt != nil {
		return nil, model.NewError(model.CodeConflict, "app.runtime.archived_session",
			"conversation is archived; unarchive it before chatting")
	}
	active, err := r.resolveActiveSegment(ctx, binding)
	if err != nil {
		return nil, err
	}
	workspace, err := r.workspaceForConversation(ctx, binding.ConversationID)
	if err != nil {
		return nil, err
	}
	if requested := strings.TrimSpace(requestedWorkspace); requested != "" && !agentops.SameWorkspace(requested, workspace) {
		return nil, model.NewError(model.CodeConflict, "app.runtime.workspace",
			"the session is already bound to a different workspace")
	}
	modelSpec := strings.TrimSpace(active.Model)
	if modelSpec == "" {
		modelSpec = r.config().Model.Default
	}
	return r.newRuntimeSession(ctx, key, binding.ConversationID, active.ID, modelSpec, workspace)
}

// workspaceForConversation returns the canonical workspace persisted with a
// conversation. Legacy conversations without metadata use the default
// workspace. A persisted workspace that no longer resolves (removed directory
// or no longer allowed) fails closed instead of silently falling back.
func (r *Runtime) workspaceForConversation(ctx context.Context, conversationID string) (string, error) {
	conversation, err := r.store.GetConversation(ctx, conversationID)
	if err != nil {
		return "", err
	}
	raw := strings.TrimSpace(conversation.Metadata[model.ConversationMetadataWorkspace])
	if raw == "" {
		return r.defaultWorkspace, nil
	}
	resolved, err := r.workspaces.Resolve(raw)
	if err != nil {
		return "", model.WrapErrorf(model.CodeInvalidInput, "app.runtime.workspace", err,
			"persisted workspace %q", raw)
	}
	return resolved, nil
}

// resolveActiveSegment follows a binding whose segment was ended by
// compression, rebinding the key to the conversation's current active child.
func (r *Runtime) resolveActiveSegment(ctx context.Context, binding sqlite.Binding) (model.Session, error) {
	stored, err := r.store.GetSession(ctx, binding.ActiveSessionID)
	if err == nil {
		switch stored.Status {
		case model.SessionActive:
			return stored, nil
		case model.SessionInterrupted:
			// Startup recovery marks crashed turns; reopening keeps the
			// original segment so attach and --resume see its history.
			reactivated, reactivateErr := r.store.ReactivateSession(ctx, stored.ID)
			if reactivateErr != nil {
				return model.Session{}, reactivateErr
			}
			r.logger.Info("reopened interrupted session",
				observability.Component("app.runtime"),
				observability.SessionID(reactivated.ID))
			return reactivated, nil
		}
	}
	if err != nil && !model.IsCode(err, model.CodeNotFound) {
		return model.Session{}, err
	}

	active, activeErr := r.store.ActiveSession(ctx, binding.ConversationID)
	if activeErr == nil {
		if active.ID == binding.ActiveSessionID {
			return active, nil
		}
		if err := r.store.BindSession(ctx, sqlite.Binding{
			SessionKey:      binding.SessionKey,
			ConversationID:  binding.ConversationID,
			ActiveSessionID: active.ID,
			UserID:          binding.UserID,
			UpdatedAt:       time.Now().UTC(),
		}); err != nil {
			return model.Session{}, err
		}
		return active, nil
	}
	if !model.IsCode(activeErr, model.CodeNotFound) {
		return model.Session{}, activeErr
	}

	// The whole conversation is closed but its binding survives. Start a new
	// active segment under the same conversation so history remains linked.
	parentID := binding.ActiveSessionID
	now := time.Now().UTC()
	sessionID, err := newID("sess")
	if err != nil {
		return model.Session{}, err
	}
	created := model.Session{
		ID:              sessionID,
		ConversationID:  binding.ConversationID,
		ParentSessionID: parentID,
		Source:          model.SourceCLI,
		Model:           r.config().Model.Default,
		Status:          model.SessionActive,
		StartedAt:       now,
	}
	if err := r.store.CreateSession(ctx, created); err != nil {
		return model.Session{}, err
	}
	r.audit.SessionStarted(created)
	if err := r.store.BindSession(ctx, sqlite.Binding{
		SessionKey:      binding.SessionKey,
		ConversationID:  binding.ConversationID,
		ActiveSessionID: created.ID,
		UserID:          binding.UserID,
		UpdatedAt:       now,
	}); err != nil {
		return model.Session{}, err
	}
	return created, nil
}

// createConversation creates a CLI conversation and its first active session.
// The resolved workspace is persisted in conversation metadata so a later
// process can reopen the session in the same directory without a migration.
func (r *Runtime) createConversation(ctx context.Context, modelSpec string, now time.Time, parentSessionID, workspace string) (string, string, error) {
	conversationID, err := newID("conv")
	if err != nil {
		return "", "", err
	}
	conversation := model.Conversation{
		ID:        conversationID,
		Kind:      model.ConversationCLI,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if workspace = strings.TrimSpace(workspace); workspace != "" {
		conversation.Metadata = map[string]string{model.ConversationMetadataWorkspace: workspace}
	}
	if err := r.store.CreateConversation(ctx, conversation); err != nil {
		return "", "", err
	}
	sessionID, err := newID("sess")
	if err != nil {
		return "", "", err
	}
	created := model.Session{
		ID:              sessionID,
		ConversationID:  conversationID,
		ParentSessionID: parentSessionID,
		Source:          model.SourceCLI,
		Model:           modelSpec,
		Status:          model.SessionActive,
		StartedAt:       now,
	}
	if err := r.store.CreateSession(ctx, created); err != nil {
		return "", "", err
	}
	r.audit.SessionStarted(created)
	return conversationID, sessionID, nil
}

// newRuntimeSession builds the per-session runner, event bus and actor. The
// session's tools are rooted at workspace; the workspace stack is acquired for
// the lifetime of the session and released by close.
func (r *Runtime) newRuntimeSession(ctx context.Context, key, conversationID, sessionID, modelSpec, workspace string) (*runtimeSession, error) {
	stack, err := r.acquireWorkspaceStack(ctx, workspace)
	if err != nil {
		return nil, err
	}
	events := agentevent.NewBus(agentevent.Options{Buffer: runtimeSessionBuffer})
	toolVersion := uint64(0)
	if snapshot := r.ToolSnapshot(stack.workspace); snapshot != nil {
		toolVersion = snapshot.Version
	}
	managed := &runtimeSession{
		runtime:        r,
		key:            key,
		conversationID: conversationID,
		modelSpec:      modelSpec,
		workspace:      stack.workspace,
		stack:          stack,
		sessionIDs:     map[string]struct{}{sessionID: {}},
		current:        sessionID,
		events:         events,
		watchDone:      make(chan struct{}),
		lastUsed:       time.Now(),
		toolVersion:    toolVersion,
	}
	sink := &sessionEventSink{runtime: r, bus: events, observe: managed.observeEventSession, onEvent: managed.observeTurnEvent}
	runner, err := r.buildRunner(modelSpec, &turnStateSink{
		next:   sink,
		store:  r.store,
		logger: r.logger,
		turns:  r.turnCounters,
	}, stack.workspace, stack.set)
	if err != nil {
		events.Close()
		r.releaseWorkspaceStack(stack)
		return nil, err
	}
	managed.runner = runner
	var queueStore session.QueueStore
	var durableQueue *runtimeQueueStore
	if !strings.HasPrefix(key, "gw:") {
		durableQueue = newRuntimeQueueStore(r.store, key, conversationID, r.metrics)
		queueStore = durableQueue
	}
	actor, err := session.New(session.Options{
		SessionID:        sessionID,
		Key:              key,
		Runner:           runner,
		QueueWhenRunning: r.config().Agent.InterruptBehavior == "queue",
		Logger:           r.logger,
		QueueStore:       queueStore,
	})
	if err != nil {
		events.Close()
		r.releaseWorkspaceStack(stack)
		return nil, model.WrapError(model.CodeInternal, "app.runtime.actor", err)
	}
	if durableQueue != nil {
		queued, listErr := r.store.ListQueuedSessionMessages(ctx, key, 16)
		if listErr != nil {
			_ = actor.Close(context.Background())
			events.Close()
			r.releaseWorkspaceStack(stack)
			return nil, listErr
		}
		restored := make([]session.QueuedSubmission, 0, len(queued))
		for _, message := range queued {
			restored = append(restored, session.QueuedSubmission{
				ID: message.ID, Text: message.Text, Attachments: message.Attachments,
			})
		}
		if err := actor.RestoreQueued(restored); err != nil {
			_ = actor.Close(context.Background())
			events.Close()
			r.releaseWorkspaceStack(stack)
			return nil, model.WrapError(model.CodeInternal, "app.runtime.queue", err)
		}
	}
	managed.actor = actor
	r.approvalEvents.register(sessionID, events)
	go managed.watch()
	return managed, nil
}

func (r *Runtime) buildRunner(modelSpec string, sink agent.EventSink, workspace string, tools *tool.Set) (*agent.Runner, error) {
	target, err := r.router.Resolve(modelSpec)
	if err != nil {
		return nil, err
	}
	summaryTarget, err := factory.AuxiliaryTarget(r.router, r.config().Auxiliary["compression"])
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "app.runtime.auxiliary", err)
	}
	temperature := r.config().Model.Temperature
	return agent.NewRunner(r.store, target, agent.Options{
		MaxIterations: r.config().Agent.MaxIterations,
		MaxTokens:     r.config().Model.MaxOutputTokens,
		Temperature:   &temperature,
		Logger:        r.logger,
		EventSink:     &agentops.AuditEventSink{Next: sink, Audit: r.audit},
		Workspace:     workspace,
		Home:          r.paths.Home(),
		Memory:        r.memories,
		Skills:        r.skills,
		Notices:       r.subagents,
		Attachments:   attachmentResolver{store: r.attachments},

		ProtectLastN:           r.config().Context.ProtectLastN,
		PreflightThreshold:     r.config().Context.PreflightThreshold,
		MicroCompactChars:      r.config().Context.MicroCompactChars,
		ArtifactsDir:           r.paths.ArtifactsDir(),
		Tools:                  tools,
		ToolAudit:              r.audit,
		SummaryTarget:          summaryTarget,
		MaxTokensPerTurn:       r.config().Agent.MaxTokensPerTurn,
		MaxConversationCostUSD: r.config().Agent.MaxCostPerSessionUSD,
		ConversationUsage:      r.store,
		BudgetCounters:         r.budgetCounters,
		Metrics:                r.metrics,
		MetricsSource:          "runtime",
	})
}
