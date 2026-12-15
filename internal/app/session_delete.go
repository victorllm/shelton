package app

import (
	"context"
	"strings"
	"time"

	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/session"
)

// sessionDeleteCloseTimeout bounds actor teardown while a delete holds the
// session lifecycle write lock.
const sessionDeleteCloseTimeout = 30 * time.Second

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
	if ctx == nil {
		return localapi.SessionDeleteResult{}, model.NewError(model.CodeInvalidInput,
			"app.runtime.delete_session", "context is nil")
	}
	key = strings.TrimSpace(key)
	if err := session.ValidateKey(key); err != nil {
		return localapi.SessionDeleteResult{}, err
	}
	if !request.DryRun && !request.Confirm {
		return localapi.SessionDeleteResult{}, model.NewError(model.CodeInvalidInput,
			"app.runtime.delete_session", "confirm is required to delete a session")
	}
	if r.sessionDeleting(key) {
		return localapi.SessionDeleteResult{}, sessionDeletingError()
	}

	target := model.SessionDeleteTarget{Session: key}
	if request.DryRun {
		if err := r.checkSessionDeleteable(ctx, key); err != nil {
			return localapi.SessionDeleteResult{}, err
		}
		plan, err := r.store.PreviewSessionDelete(ctx, target)
		if err != nil {
			return localapi.SessionDeleteResult{}, err
		}
		return localapi.SessionDeleteResult{DryRun: true, SessionDeletePlan: plan}, nil
	}

	// Surface store-level refusals (unknown key, non-terminal gateway rows,
	// unfinished subagent jobs) before closing a healthy actor. The real
	// transaction re-runs the same checks, so this is an early-out only.
	if _, err := r.store.PreviewSessionDelete(ctx, target); err != nil {
		return localapi.SessionDeleteResult{}, err
	}

	managed, err := r.beginSessionDelete(ctx, key)
	if err != nil {
		return localapi.SessionDeleteResult{}, err
	}
	finished := false
	defer func() {
		if !finished {
			r.finishSessionDelete(key, managed)
		}
	}()

	plan, err := r.store.DeleteSessionConversation(ctx, target)
	if err != nil {
		return localapi.SessionDeleteResult{}, err
	}
	for _, sessionID := range plan.SessionIDs {
		r.approvals.ClearSession(sessionID)
	}
	writeSessionDeletedAudit(r.config().Logging.AuditFile, plan)

	finished = true
	r.finishSessionDelete(key, managed)
	return localapi.SessionDeleteResult{Deleted: true, SessionDeletePlan: plan}, nil
}

// checkSessionOperation rejects work on a session whose delete is in flight or
// which has been replaced while the caller waited for the lifecycle lock.
// Caller holds the session's lifecycle lock.
func (r *Runtime) checkSessionOperation(op, key string, managed *runtimeSession) error {
	if r.sessionDeleting(key) {
		return sessionDeletingError()
	}
	if managed == nil || managed.isClosed() || r.lookupSession(key) != managed {
		return model.NewError(model.CodeConflict, op, "session was replaced; retry")
	}
	return nil
}

// checkSessionDeleteable applies the runtime-only live-state preconditions for
// a dry run. It does not install the deleting marker, so a concurrent turn can
// start after the check; the preview is advisory either way.
func (r *Runtime) checkSessionDeleteable(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return model.WrapError(model.CodeCanceled, "app.runtime.delete_session", err)
	}
	managed := r.lookupSession(key)
	if managed == nil {
		return nil
	}
	managed.lifecycle.RLock()
	defer managed.lifecycle.RUnlock()
	if managed.isClosed() {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the session is closing; retry")
	}
	if err := r.sessionDeletePreconditions(managed); err != nil {
		return err
	}
	if other := r.otherSessionForConversation(managed.conversationID, managed); other != "" {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the conversation is also open under session key "+other+
				"; disconnect it or use offline delete")
	}
	return nil
}

// beginSessionDelete installs the deleting marker, tears down an idle actor
// while holding its lifecycle write lock, and keeps createMu locked through the
// caller's cascade so no new actor can bind to the conversation mid-delete. On
// success the caller must call finishSessionDelete. On error every lock and the
// marker are released here.
func (r *Runtime) beginSessionDelete(ctx context.Context, key string) (*runtimeSession, error) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"runtime is shutting down")
	}
	if r.deleting == nil {
		r.deleting = make(map[string]struct{})
	}
	if _, exists := r.deleting[key]; exists {
		r.mu.Unlock()
		return nil, sessionDeletingError()
	}
	r.deleting[key] = struct{}{}
	r.mu.Unlock()

	// Serialize with an in-flight openManagedSession. Any creation that already
	// passed its deleting check completes before this lock is acquired and is
	// therefore visible to the precondition check below. The lock stays held
	// until finishSessionDelete so the cascade cannot race a fresh actor for
	// another key bound to the same conversation.
	r.createMu.Lock()
	cleanup := true
	defer func() {
		if cleanup {
			r.runtimeClearDeleting(key)
			r.createMu.Unlock()
		}
	}()

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"runtime is shutting down")
	}
	managed := r.sessions[key]
	r.mu.Unlock()

	conversationID := ""
	if managed != nil {
		managed.lifecycle.Lock()
		r.mu.Lock()
		current := r.sessions[key]
		r.mu.Unlock()
		if current != managed {
			// The LRU reaper removed the actor while this delete waited. The
			// deleting marker already blocks recreation, so the store cascade can
			// proceed without closing an actor another goroutine owns.
			managed.lifecycle.Unlock()
			managed = nil
		}
	}
	if managed != nil {
		conversationID = managed.conversationID
		if err := r.sessionDeletePreconditions(managed); err != nil {
			managed.lifecycle.Unlock()
			return nil, err
		}
	} else {
		binding, err := r.store.Binding(ctx, key)
		if err != nil && !model.IsCode(err, model.CodeNotFound) {
			return nil, err
		}
		if err == nil {
			conversationID = binding.ConversationID
		}
	}
	if other := r.otherSessionForConversation(conversationID, managed); other != "" {
		if managed != nil {
			managed.lifecycle.Unlock()
		}
		return nil, model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the conversation is also open under session key "+other+
				"; disconnect it or use offline delete")
	}
	if managed != nil {
		r.mu.Lock()
		if r.sessions[key] == managed {
			delete(r.sessions, key)
		}
		r.mu.Unlock()
		managed.beginClose()
		closeCtx, cancel := context.WithTimeout(context.Background(), sessionDeleteCloseTimeout)
		closeErr := managed.close(closeCtx)
		cancel()
		if closeErr != nil {
			managed.lifecycle.Unlock()
			return nil, closeErr
		}
	}
	cleanup = false
	return managed, nil
}

// otherSessionForConversation reports another resident key bound to the same
// conversation. Caller holds createMu.
func (r *Runtime) otherSessionForConversation(conversationID string, exclude *runtimeSession) string {
	if conversationID == "" {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for key, managed := range r.sessions {
		if managed == nil || managed == exclude {
			continue
		}
		if managed.conversationID == conversationID {
			return key
		}
	}
	return ""
}

// sessionDeletePreconditions requires an idle actor with no queued message,
// live subscriber, pending approval or unfinished subagent batch. Caller holds
// the lifecycle write lock or read lock.
func (r *Runtime) sessionDeletePreconditions(managed *runtimeSession) error {
	if managed == nil || managed.actor == nil {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the session runtime is unavailable")
	}
	if managed.isClosed() {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the session is closing; retry")
	}
	if managed.actor.State() != session.StateIdle {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the session has a running turn")
	}
	if managed.actor.Pending() > 0 {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the session has queued messages")
	}
	if managed.events != nil && managed.events.SubscriberCount() > 0 {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: an event stream is still connected")
	}
	if r.approvals != nil && len(managed.pendingApprovals(r.approvals.Pending())) > 0 {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the session has a pending approval")
	}
	if r.subagents != nil && r.subagents.HasUnfinishedForParent(managed.conversationID) {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the session has unfinished subagent work")
	}
	return nil
}

// finishSessionDelete releases the actor lifecycle lock (when one was removed
// from the cache), clears the deleting marker and finally releases createMu.
// Submit checks the marker under the lifecycle lock and session creation
// re-checks it under createMu, so no waiter can slip in between.
func (r *Runtime) finishSessionDelete(key string, managed *runtimeSession) {
	if managed != nil {
		managed.lifecycle.Unlock()
	}
	r.runtimeClearDeleting(key)
	r.createMu.Unlock()
}

func (r *Runtime) runtimeClearDeleting(key string) {
	r.mu.Lock()
	delete(r.deleting, key)
	r.mu.Unlock()
}

// sessionDeleting reports whether a delete has installed the marker for key.
func (r *Runtime) sessionDeleting(key string) bool {
	key = strings.TrimSpace(key)
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.deleting[key]
	return ok
}

func sessionDeletingError() error {
	return model.NewError(model.CodeSessionDeleting, "app.runtime.delete_session",
		"session is being deleted; retry after the delete completes")
}
