package kernel

import (
	"context"
	"strings"

	"shelton/internal/model"
	"shelton/internal/session"
)

type OpenSessionReadSpec struct {
	Key                string
	RequestedWorkspace string
	ResolveWorkspace   func(requested string) (string, error)
	SameWorkspace      func(a, b string) bool
	OpenManaged        func(ctx context.Context, key, workspace string) (*SessionRuntimeState, error)
	CloseManaged       func(ctx context.Context, state *SessionRuntimeState) error
	EnforceCap         func(key string)
}

func (r *Runtime) OpenSessionRead(ctx context.Context, spec OpenSessionReadSpec) (*SessionRuntimeState, error) {
	key := strings.TrimSpace(spec.Key)
	if err := session.ValidateKey(key); err != nil {
		return nil, err
	}
	resolved := ""
	if requested := strings.TrimSpace(spec.RequestedWorkspace); requested != "" {
		var err error
		resolved, err = spec.ResolveWorkspace(requested)
		if err != nil {
			return nil, err
		}
	}
	cache := r.SessionCache()
	r.sessionCreateMu.Lock()
	if cache != nil && cache.IsDeleting(key) {
		r.sessionCreateMu.Unlock()
		return nil, SessionDeletingError()
	}
	if managed := r.LookupSession(key); managed != nil {
		if resolved != "" && !spec.SameWorkspace(managed.Workspace(), resolved) {
			r.sessionCreateMu.Unlock()
			return nil, model.NewError(model.CodeConflict, "app.runtime.workspace",
				"the session is already bound to a different workspace")
		}
		r.sessionCreateMu.Unlock()
		return managed, nil
	}
	if cache == nil || cache.Closed() {
		r.sessionCreateMu.Unlock()
		return nil, model.NewError(model.CodeConflict, "app.runtime.open_session", "runtime is shutting down")
	}
	managed, err := spec.OpenManaged(ctx, key, resolved)
	if err != nil {
		r.sessionCreateMu.Unlock()
		return nil, err
	}
	if cache.Closed() {
		r.sessionCreateMu.Unlock()
		_ = spec.CloseManaged(context.Background(), managed)
		return nil, model.NewError(model.CodeConflict, "app.runtime.open_session", "runtime is shutting down")
	}
	cache.Put(key, managed)
	r.sessionCreateMu.Unlock()
	if spec.EnforceCap != nil {
		spec.EnforceCap(key)
	}
	return managed, nil
}

type NewSessionReadSpec struct {
	Key                 string
	CancelQueued        func(ctx context.Context, key string) error
	CancelSubagents     func(conversationID string)
	WorkspaceFor        func(ctx context.Context, conversationID string) (string, error)
	BindingFor          func(ctx context.Context, key string) (Binding, error)
	DefaultWorkspace    string
	CreateConversation  func(ctx context.Context, modelSpec string, parent, workspace string) (string, string, error)
	BindSession         func(ctx context.Context, binding Binding) error
	NewRuntimeSession   func(ctx context.Context, key, conversationID, sessionID, modelSpec, workspace string) (*SessionRuntimeState, error)
	CloseManaged        func(ctx context.Context, state *SessionRuntimeState) error
	EnforceCap          func(key string)
	DefaultModel        func() string
	OnCancelQueuedError func(error)
}

func (r *Runtime) NewSessionRead(ctx context.Context, spec NewSessionReadSpec) (string, error) {
	key := strings.TrimSpace(spec.Key)
	if err := session.ValidateKey(key); err != nil {
		return "", err
	}
	cache := r.SessionCache()
	r.sessionCreateMu.Lock()
	defer r.sessionCreateMu.Unlock()
	if cache == nil || cache.Closed() {
		return "", model.NewError(model.CodeConflict, "app.runtime.new_session", "runtime is shutting down")
	}
	if cache.IsDeleting(key) {
		return "", SessionDeletingError()
	}
	old, _ := cache.Delete(key)
	if spec.CancelQueued != nil {
		if err := spec.CancelQueued(ctx, key); err != nil && spec.OnCancelQueuedError != nil {
			spec.OnCancelQueuedError(err)
		}
	}
	if old != nil {
		old.BeginClose()
		if spec.CancelSubagents != nil {
			spec.CancelSubagents(old.ConversationID())
		}
	}
	workspace := spec.DefaultWorkspace
	if old != nil {
		workspace = old.Workspace()
	} else if binding, err := spec.BindingFor(ctx, key); err == nil {
		resolved, resolveErr := spec.WorkspaceFor(ctx, binding.ConversationID)
		if resolveErr != nil {
			return "", resolveErr
		}
		workspace = resolved
	} else if !model.IsCode(err, model.CodeNotFound) {
		return "", err
	}
	modelSpec := spec.DefaultModel()
	conversationID, sessionID, err := spec.CreateConversation(ctx, modelSpec, "", workspace)
	if err != nil {
		return "", err
	}
	if err := spec.BindSession(ctx, Binding{
		SessionKey: key, ConversationID: conversationID, ActiveSessionID: sessionID,
	}); err != nil {
		return "", err
	}
	managed, err := spec.NewRuntimeSession(ctx, key, conversationID, sessionID, modelSpec, workspace)
	if err != nil {
		return "", err
	}
	cache.Put(key, managed)
	if old != nil && spec.CloseManaged != nil {
		if err := spec.CloseManaged(ctx, old); err != nil && spec.OnCancelQueuedError != nil {
			// logging is handled by the app adapter callback
			spec.OnCancelQueuedError(err)
		}
	}
	if spec.EnforceCap != nil {
		spec.EnforceCap(key)
	}
	return sessionID, nil
}
