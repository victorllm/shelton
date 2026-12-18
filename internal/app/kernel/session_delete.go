package kernel

import (
	"context"

	"strings"

	"shelton/internal/approval"
	"shelton/internal/model"
	"shelton/internal/session"
)

func (r *Runtime) SessionDeleting(key string) bool {
	cache := r.SessionCache()
	return cache != nil && cache.IsDeleting(key)
}

func (r *Runtime) ClearSessionDeleting(key string) {
	if cache := r.SessionCache(); cache != nil {
		cache.ClearDeleting(key)
	}
}

func (r *Runtime) MarkSessionDeleting(key string) bool {
	cache := r.SessionCache()
	return cache != nil && cache.MarkDeleting(key)
}

// OtherSessionForConversation reports another resident key bound to the same
// conversation.
func (r *Runtime) OtherSessionForConversation(conversationID string, exclude *SessionRuntimeState) string {
	if conversationID == "" {
		return ""
	}
	cache := r.SessionCache()
	if cache == nil {
		return ""
	}
	for _, entry := range cache.Entries() {
		managed := entry.Value
		if managed == nil || managed == exclude {
			continue
		}
		if managed.ConversationID() == conversationID {
			return entry.Key
		}
	}
	return ""
}

// SessionDeletePreconditions validates live-state deletion safety.
func SessionDeletePreconditions(managed *SessionRuntimeState,
	pending func() []approval.Request, unfinishedSubagent bool,
) error {
	if managed == nil || managed.Actor() == nil {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the session runtime is unavailable")
	}
	if managed.IsClosed() {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the session is closing; retry")
	}
	if managed.Actor().State() != session.StateIdle {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the session has a running turn")
	}
	if managed.Actor().Pending() > 0 {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the session has queued messages")
	}
	if managed.Events() != nil && managed.Events().SubscriberCount() > 0 {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: an event stream is still connected")
	}
	if pending != nil && len(managed.PendingApprovalViews(pending())) > 0 {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the session has a pending approval")
	}
	if unfinishedSubagent {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the session has unfinished subagent work")
	}
	return nil
}

type SessionDeleteCheckSpec struct {
	Key                string
	Resolve            func(ctx context.Context, key string) (*SessionRuntimeState, error)
	Pending            func() []approval.Request
	UnfinishedSubagent func(conversationID string) bool
}

func (r *Runtime) CheckSessionDeleteable(ctx context.Context, spec SessionDeleteCheckSpec) error {
	if err := ctx.Err(); err != nil {
		return model.WrapError(model.CodeCanceled, "app.runtime.delete_session", err)
	}
	managed := r.LookupSession(spec.Key)
	if managed == nil {
		return nil
	}
	managed.RLock()
	defer managed.RUnlock()
	if managed.IsClosed() {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the session is closing; retry")
	}
	if err := SessionDeletePreconditions(managed, spec.Pending,
		spec.UnfinishedSubagent != nil && spec.UnfinishedSubagent(managed.ConversationID())); err != nil {
		return err
	}
	if other := r.OtherSessionForConversation(managed.ConversationID(), managed); other != "" {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the conversation is also open under session key "+other+
				"; disconnect it or use offline delete")
	}
	return nil
}

type BeginSessionDeleteSpec struct {
	Key                string
	Binding            func(ctx context.Context, key string) (Binding, error)
	Pending            func() []approval.Request
	UnfinishedSubagent func(conversationID string) bool
	CloseManaged       func(ctx context.Context, state *SessionRuntimeState) error
}

func (r *Runtime) BeginSessionDelete(ctx context.Context, spec BeginSessionDeleteSpec) (*SessionRuntimeState, error) {
	cache := r.SessionCache()
	if cache == nil || cache.Closed() {
		return nil, model.NewError(model.CodeConflict, "app.runtime.delete_session", "runtime is shutting down")
	}
	if !cache.MarkDeleting(spec.Key) {
		return nil, SessionDeletingError()
	}
	r.sessionCreateMu.Lock()
	cleanup := true
	defer func() {
		if cleanup {
			cache.ClearDeleting(spec.Key)
			r.sessionCreateMu.Unlock()
		}
	}()
	if cache.Closed() {
		return nil, model.NewError(model.CodeConflict, "app.runtime.delete_session", "runtime is shutting down")
	}
	managed, _ := cache.Get(spec.Key)
	conversationID := ""
	if managed != nil {
		managed.Lock()
		current, _ := cache.Get(spec.Key)
		if current != managed {
			managed.Unlock()
			managed = nil
		}
	}
	if managed != nil {
		conversationID = managed.ConversationID()
		if err := SessionDeletePreconditions(managed, spec.Pending,
			spec.UnfinishedSubagent != nil && spec.UnfinishedSubagent(conversationID)); err != nil {
			managed.Unlock()
			return nil, err
		}
	} else if spec.Binding != nil {
		binding, err := spec.Binding(ctx, spec.Key)
		if err != nil && !model.IsCode(err, model.CodeNotFound) {
			return nil, err
		}
		if err == nil {
			conversationID = binding.ConversationID
		}
	}
	if other := r.OtherSessionForConversation(conversationID, managed); other != "" {
		if managed != nil {
			managed.Unlock()
		}
		return nil, model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the conversation is also open under session key "+other+
				"; disconnect it or use offline delete")
	}
	if managed != nil {
		cache.DeleteIfEqual(spec.Key, managed)
		managed.BeginClose()
		closeCtx, cancel := context.WithTimeout(context.Background(), SessionDeleteCloseTimeout)
		closeErr := spec.CloseManaged(closeCtx, managed)
		cancel()
		if closeErr != nil {
			managed.Unlock()
			return nil, closeErr
		}
	}
	cleanup = false
	return managed, nil
}

func (r *Runtime) FinishSessionDelete(key string, managed *SessionRuntimeState) {
	if managed != nil {
		managed.Unlock()
	}
	r.ClearSessionDeleting(key)
	r.sessionCreateMu.Unlock()
}

type DeleteSessionSpec struct {
	Key                string
	DryRun             bool
	Confirm            bool
	CheckDeleteable    func(ctx context.Context, key string) error
	PreviewDelete      func(ctx context.Context, key string) (model.SessionDeletePlan, error)
	DeleteConversation func(ctx context.Context, key string) (model.SessionDeletePlan, error)
	BeginSpec          BeginSessionDeleteSpec
	ClearApprovals     func(sessionIDs []string)
	AuditDeleted       func(plan model.SessionDeletePlan)
}

func (r *Runtime) DeleteSessionRead(ctx context.Context, spec DeleteSessionSpec) (bool, model.SessionDeletePlan, error) {
	if ctx == nil {
		return false, model.SessionDeletePlan{}, model.NewError(model.CodeInvalidInput, "app.runtime.delete_session", "context is nil")
	}
	key := strings.TrimSpace(spec.Key)
	if err := session.ValidateKey(key); err != nil {
		return false, model.SessionDeletePlan{}, err
	}
	if !spec.DryRun && !spec.Confirm {
		return false, model.SessionDeletePlan{}, model.NewError(model.CodeInvalidInput,
			"app.runtime.delete_session", "confirm is required to delete a session")
	}
	if r.SessionDeleting(key) {
		return false, model.SessionDeletePlan{}, SessionDeletingError()
	}
	if spec.DryRun {
		if spec.CheckDeleteable != nil {
			if err := spec.CheckDeleteable(ctx, key); err != nil {
				return false, model.SessionDeletePlan{}, err
			}
		}
		plan, err := spec.PreviewDelete(ctx, key)
		return true, plan, err
	}
	if _, err := spec.PreviewDelete(ctx, key); err != nil {
		return false, model.SessionDeletePlan{}, err
	}
	spec.BeginSpec.Key = key
	managed, err := r.BeginSessionDelete(ctx, spec.BeginSpec)
	if err != nil {
		return false, model.SessionDeletePlan{}, err
	}
	finished := false
	defer func() {
		if !finished {
			r.FinishSessionDelete(key, managed)
		}
	}()
	plan, err := spec.DeleteConversation(ctx, key)
	if err != nil {
		return false, model.SessionDeletePlan{}, err
	}
	if spec.ClearApprovals != nil {
		spec.ClearApprovals(plan.SessionIDs)
	}
	if spec.AuditDeleted != nil {
		spec.AuditDeleted(plan)
	}
	finished = true
	r.FinishSessionDelete(key, managed)
	return false, plan, nil
}
