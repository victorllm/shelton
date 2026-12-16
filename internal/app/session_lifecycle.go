package app

import (
	"context"
	"strconv"
	"strings"
	"time"

	"shelton/internal/app/kernel"
	"shelton/internal/contract"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/session"
	"shelton/internal/store/sqlite"
)

// ResumeSession continues a conversation and rebinds a session key to its
// active segment. Old actors for the key are closed only after all idle/queue
// checks pass.
func (r *Runtime) resumeSession(ctx context.Context, identifier string,
	request contract.ResumeRequest,
) (kernel.SessionLifecycleResult, error) {
	if ctx == nil {
		return kernel.SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput,
			"app.runtime.resume_session", "context is nil")
	}
	key := strings.TrimSpace(request.Key)
	if err := session.ValidateKey(key); err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return kernel.SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput,
			"app.runtime.resume_session", "session identifier is required")
	}

	r.createMu.Lock()
	defer r.createMu.Unlock()
	if err := r.checkLifecycleKeyIdle(key); err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	if err := r.checkConversationIdle(ctx, identifier); err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	newSessionID, _ := newID("sess")
	resumed, err := r.store.ResumeConversation(ctx, identifier, key, newSessionID, request.Switch, time.Now().UTC())
	if err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	if err := r.closeKeyActor(ctx, key); err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	publicID, err := r.store.StableSessionID(ctx, resumed.ConversationID)
	if err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	return kernel.SessionLifecycleResult{
		SessionID: publicID, SessionKey: resumed.SessionKey, Created: resumed.Created,
		FollowedCompression: resumed.FollowedCompression,
	}, nil
}

// ForkSession copies a completed conversation transcript into a new
// independent conversation and binds a new key.
func (r *Runtime) forkSession(ctx context.Context, identifier string,
	request contract.ForkRequest,
) (kernel.SessionLifecycleResult, error) {
	if ctx == nil {
		return kernel.SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput,
			"app.runtime.fork_session", "context is nil")
	}
	key := strings.TrimSpace(request.Key)
	if err := session.ValidateKey(key); err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return kernel.SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput,
			"app.runtime.fork_session", "session identifier is required")
	}
	if _, err := r.store.Binding(ctx, key); err == nil {
		return kernel.SessionLifecycleResult{}, model.NewError(model.CodeConflict,
			"app.runtime.fork_session", "target session key is already bound")
	} else if !model.IsCode(err, model.CodeNotFound) {
		return kernel.SessionLifecycleResult{}, err
	}

	r.createMu.Lock()
	defer r.createMu.Unlock()
	if err := r.checkConversationIdle(ctx, identifier); err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	var boundary int64
	if raw := strings.TrimSpace(request.BeforeMessageID); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed <= 0 {
			return kernel.SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput,
				"app.runtime.fork_session", "before_message_id must be a positive message id")
		}
		boundary = parsed
	}
	conversationID, _ := newID("conv")
	sessionID, _ := newID("sess")
	forked, err := r.store.ForkConversation(ctx, identifier, conversationID, sessionID, key,
		request.Title, boundary, time.Now().UTC())
	if err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	publicID, err := r.store.StableSessionID(ctx, forked.ConversationID)
	if err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	return kernel.SessionLifecycleResult{
		SessionID: publicID, SessionKey: forked.SessionKey, MessageCount: forked.MessageCount,
	}, nil
}

// ArchiveSession hides a conversation without deleting history. The key is
// accepted as an id or binding key for the CLI/API; callers should prefer the
// offline command for a stable key.
func (r *Runtime) archiveSession(ctx context.Context, identifier string,
	request contract.ArchiveRequest,
) (kernel.SessionLifecycleResult, error) {
	if ctx == nil {
		return kernel.SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput,
			"app.runtime.archive_session", "context is nil")
	}
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return kernel.SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput,
			"app.runtime.archive_session", "session identifier is required")
	}
	r.createMu.Lock()
	defer r.createMu.Unlock()
	conversationID, _, key, err := resolveRuntimeConversation(ctx, r.store, identifier)
	if err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	if err := r.checkConversationIdleByID(conversationID); err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	if err := r.store.ArchiveConversation(ctx, conversationID, request.Reason, time.Now().UTC()); err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	r.closeConversationActors(ctx, conversationID)
	publicID, err := r.store.StableSessionID(ctx, conversationID)
	if err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	return kernel.SessionLifecycleResult{
		SessionID: publicID, SessionKey: key, Archived: true,
	}, nil
}

// UnarchiveSession restores visibility; it never resumes automatically.
func (r *Runtime) unarchiveSession(ctx context.Context, identifier string) (kernel.SessionLifecycleResult, error) {
	if ctx == nil {
		return kernel.SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput,
			"app.runtime.unarchive_session", "context is nil")
	}
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return kernel.SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput,
			"app.runtime.unarchive_session", "session identifier is required")
	}
	if err := r.store.UnarchiveConversation(ctx, identifier); err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	conversationID, sessionID, key, resolveErr := resolveRuntimeConversation(ctx, r.store, identifier)
	if resolveErr != nil {
		return kernel.SessionLifecycleResult{Archived: false}, nil
	}
	stableID := sessionID
	if id, stableErr := r.store.StableSessionID(ctx, conversationID); stableErr == nil {
		stableID = id
	}
	return kernel.SessionLifecycleResult{
		SessionID: stableID, SessionKey: key, Archived: false,
	}, nil
}

func (r *Runtime) checkLifecycleKeyIdle(key string) error {
	managed := r.lookupSession(key)
	if managed == nil {
		return nil
	}
	managed.lifecycle.RLock()
	defer managed.lifecycle.RUnlock()
	if managed.actor.State() != session.StateIdle || managed.actor.Pending() > 0 {
		return model.NewError(model.CodeConflict, "app.runtime.session_lifecycle",
			"session has a running or queued turn")
	}
	return nil
}

func (r *Runtime) checkConversationIdle(ctx context.Context, identifier string) error {
	conversationID, _, _, err := resolveRuntimeConversation(ctx, r.store, identifier)
	if err != nil {
		return err
	}
	return r.checkConversationIdleByID(conversationID)
}

func (r *Runtime) checkConversationIdleByID(conversationID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, managed := range r.sessions {
		if managed.conversationID != conversationID {
			continue
		}
		if managed.actor.State() != session.StateIdle || managed.actor.Pending() > 0 || managed.actor.State() == session.StateClosing {
			return model.NewError(model.CodeConflict, "app.runtime.session_lifecycle",
				"conversation has a running or queued turn")
		}
	}
	return nil
}

func (r *Runtime) closeKeyActor(ctx context.Context, key string) error {
	managed := r.lookupSession(key)
	if managed == nil {
		return nil
	}
	r.mu.Lock()
	delete(r.sessions, key)
	managed.beginClose()
	r.mu.Unlock()
	return managed.close(ctx)
}

func (r *Runtime) closeConversationActors(ctx context.Context, conversationID string) {
	var closing []*runtimeSession
	r.mu.Lock()
	for key, managed := range r.sessions {
		if managed.conversationID == conversationID {
			delete(r.sessions, key)
			managed.beginClose()
			closing = append(closing, managed)
		}
	}
	r.mu.Unlock()
	for _, managed := range closing {
		_ = managed.close(ctx)
	}
}

func resolveRuntimeConversation(ctx context.Context, store *sqlite.Store, identifier string) (string, string, string, error) {
	// ResolveActiveSession follows compression and also accepts a binding key.
	resolved, err := store.ResolveActiveSession(ctx, identifier)
	if err == nil {
		sess, getErr := store.GetSession(ctx, resolved.SessionID)
		if getErr != nil {
			return "", "", "", getErr
		}
		return sess.ConversationID, resolved.SessionID, resolved.SessionKey, nil
	}
	// Ended conversations have no active segment; fall back to a stored session
	// id and return its conversation id.
	sess, getErr := store.GetSession(ctx, identifier)
	if getErr == nil {
		return sess.ConversationID, identifier, sess.ID, nil
	}
	binding, bindErr := store.Binding(ctx, identifier)
	if bindErr == nil {
		return binding.ConversationID, binding.ActiveSessionID, identifier, nil
	}
	if conversation, convErr := store.GetConversation(ctx, identifier); convErr == nil {
		sessionID, stableErr := store.StableSessionID(ctx, conversation.ID)
		if stableErr == nil {
			return conversation.ID, sessionID, "", nil
		}
	}
	return "", "", "", err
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
