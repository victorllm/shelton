package kernel

import (
	"context"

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
