package kernel

import (
	"context"
	"strconv"
	"strings"
	"time"

	"shelton/internal/contract"
	"shelton/internal/model"
	"shelton/internal/session"
)

// CheckLifecycleKeyIdle verifies no resident actor for key is running or queued.
func (r *Runtime) CheckLifecycleKeyIdle(key string) error {
	managed := r.LookupSession(key)
	if managed == nil {
		return nil
	}
	managed.RLock()
	defer managed.RUnlock()
	if managed.Actor().State() != session.StateIdle || managed.Actor().Pending() > 0 {
		return model.NewError(model.CodeConflict, "app.runtime.session_lifecycle",
			"session has a running or queued turn")
	}
	return nil
}

// CheckConversationIdleByID verifies no resident actor for conversationID is busy.
func (r *Runtime) CheckConversationIdleByID(conversationID string) error {
	cache := r.SessionCache()
	if cache == nil {
		return nil
	}
	for _, managed := range cache.Values() {
		if managed.ConversationID() != conversationID {
			continue
		}
		if managed.Actor().State() != session.StateIdle || managed.Actor().Pending() > 0 ||
			managed.Actor().State() == session.StateClosing {
			return model.NewError(model.CodeConflict, "app.runtime.session_lifecycle",
				"conversation has a running or queued turn")
		}
	}
	return nil
}

type ResumeConversationResult struct {
	ConversationID      string
	SessionKey          string
	Created             bool
	FollowedCompression bool
}

type ForkConversationResult struct {
	ConversationID string
	SessionKey     string
	MessageCount   int
}

type ResumeSessionReadSpec struct {
	Identifier            string
	Request               contract.ResumeRequest
	CheckConversationIdle func(ctx context.Context, identifier string) error
	ResumeConversation    func(ctx context.Context, identifier, key, sessionID string, switchKey bool, now time.Time) (ResumeConversationResult, error)
	CloseKeyActor         func(ctx context.Context, key string) error
	StableID              func(ctx context.Context, conversationID string) (string, error)
	Now                   func() time.Time
	NewID                 func(prefix string) (string, error)
}

func (r *Runtime) ResumeSessionRead(ctx context.Context, spec ResumeSessionReadSpec) (SessionLifecycleResult, error) {
	if ctx == nil {
		return SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput, "app.runtime.resume_session", "context is nil")
	}
	key := strings.TrimSpace(spec.Request.Key)
	if err := session.ValidateKey(key); err != nil {
		return SessionLifecycleResult{}, err
	}
	identifier := strings.TrimSpace(spec.Identifier)
	if identifier == "" {
		return SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput, "app.runtime.resume_session", "session identifier is required")
	}
	r.sessionCreateMu.Lock()
	defer r.sessionCreateMu.Unlock()
	if err := r.CheckLifecycleKeyIdle(key); err != nil {
		return SessionLifecycleResult{}, err
	}
	if spec.CheckConversationIdle != nil {
		if err := spec.CheckConversationIdle(ctx, identifier); err != nil {
			return SessionLifecycleResult{}, err
		}
	}
	newSessionID, err := spec.NewID("sess")
	if err != nil {
		return SessionLifecycleResult{}, err
	}
	resumed, err := spec.ResumeConversation(ctx, identifier, key, newSessionID, spec.Request.Switch, spec.Now())
	if err != nil {
		return SessionLifecycleResult{}, err
	}
	if err := spec.CloseKeyActor(ctx, key); err != nil {
		return SessionLifecycleResult{}, err
	}
	publicID, err := spec.StableID(ctx, resumed.ConversationID)
	if err != nil {
		return SessionLifecycleResult{}, err
	}
	return SessionLifecycleResult{SessionID: publicID, SessionKey: resumed.SessionKey,
		Created: resumed.Created, FollowedCompression: resumed.FollowedCompression}, nil
}

type ForkSessionReadSpec struct {
	Identifier            string
	Request               contract.ForkRequest
	Binding               func(ctx context.Context, key string) (Binding, error)
	CheckConversationIdle func(ctx context.Context, identifier string) error
	ForkConversation      func(ctx context.Context, identifier, conversationID, sessionID, key, title string, boundary int64, now time.Time) (ForkConversationResult, error)
	StableID              func(ctx context.Context, conversationID string) (string, error)
	Now                   func() time.Time
	NewID                 func(prefix string) (string, error)
}

func (r *Runtime) ForkSessionRead(ctx context.Context, spec ForkSessionReadSpec) (SessionLifecycleResult, error) {
	if ctx == nil {
		return SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput, "app.runtime.fork_session", "context is nil")
	}
	key := strings.TrimSpace(spec.Request.Key)
	if err := session.ValidateKey(key); err != nil {
		return SessionLifecycleResult{}, err
	}
	identifier := strings.TrimSpace(spec.Identifier)
	if identifier == "" {
		return SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput, "app.runtime.fork_session", "session identifier is required")
	}
	if _, err := spec.Binding(ctx, key); err == nil {
		return SessionLifecycleResult{}, model.NewError(model.CodeConflict, "app.runtime.fork_session", "target session key is already bound")
	} else if !model.IsCode(err, model.CodeNotFound) {
		return SessionLifecycleResult{}, err
	}
	r.sessionCreateMu.Lock()
	defer r.sessionCreateMu.Unlock()
	if spec.CheckConversationIdle != nil {
		if err := spec.CheckConversationIdle(ctx, identifier); err != nil {
			return SessionLifecycleResult{}, err
		}
	}
	var boundary int64
	if raw := strings.TrimSpace(spec.Request.BeforeMessageID); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed <= 0 {
			return SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput,
				"app.runtime.fork_session", "before_message_id must be a positive message id")
		}
		boundary = parsed
	}
	conversationID, err := spec.NewID("conv")
	if err != nil {
		return SessionLifecycleResult{}, err
	}
	sessionID, err := spec.NewID("sess")
	if err != nil {
		return SessionLifecycleResult{}, err
	}
	forked, err := spec.ForkConversation(ctx, identifier, conversationID, sessionID, key, spec.Request.Title, boundary, spec.Now())
	if err != nil {
		return SessionLifecycleResult{}, err
	}
	publicID, err := spec.StableID(ctx, forked.ConversationID)
	if err != nil {
		return SessionLifecycleResult{}, err
	}
	return SessionLifecycleResult{SessionID: publicID, SessionKey: forked.SessionKey, MessageCount: forked.MessageCount}, nil
}

type ArchiveSessionReadSpec struct {
	Identifier              string
	Request                 contract.ArchiveRequest
	ResolveConversation     func(ctx context.Context, identifier string) (string, string, string, error)
	ArchiveConversation     func(ctx context.Context, conversationID, reason string, now time.Time) error
	CloseConversationActors func(ctx context.Context, conversationID string)
	StableID                func(ctx context.Context, conversationID string) (string, error)
	Now                     func() time.Time
}

func (r *Runtime) ArchiveSessionRead(ctx context.Context, spec ArchiveSessionReadSpec) (SessionLifecycleResult, error) {
	if ctx == nil {
		return SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput, "app.runtime.archive_session", "context is nil")
	}
	identifier := strings.TrimSpace(spec.Identifier)
	if identifier == "" {
		return SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput, "app.runtime.archive_session", "session identifier is required")
	}
	r.sessionCreateMu.Lock()
	defer r.sessionCreateMu.Unlock()
	conversationID, _, key, err := spec.ResolveConversation(ctx, identifier)
	if err != nil {
		return SessionLifecycleResult{}, err
	}
	if err := r.CheckConversationIdleByID(conversationID); err != nil {
		return SessionLifecycleResult{}, err
	}
	if err := spec.ArchiveConversation(ctx, conversationID, spec.Request.Reason, spec.Now()); err != nil {
		return SessionLifecycleResult{}, err
	}
	if spec.CloseConversationActors != nil {
		spec.CloseConversationActors(ctx, conversationID)
	}
	publicID, err := spec.StableID(ctx, conversationID)
	if err != nil {
		return SessionLifecycleResult{}, err
	}
	return SessionLifecycleResult{SessionID: publicID, SessionKey: key, Archived: true}, nil
}

type UnarchiveSessionReadSpec struct {
	Identifier            string
	UnarchiveConversation func(ctx context.Context, identifier string) error
	ResolveConversation   func(ctx context.Context, identifier string) (string, string, string, error)
	StableID              func(ctx context.Context, conversationID string) (string, error)
}

func (r *Runtime) UnarchiveSessionRead(ctx context.Context, spec UnarchiveSessionReadSpec) (SessionLifecycleResult, error) {
	if ctx == nil {
		return SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput, "app.runtime.unarchive_session", "context is nil")
	}
	identifier := strings.TrimSpace(spec.Identifier)
	if identifier == "" {
		return SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput, "app.runtime.unarchive_session", "session identifier is required")
	}
	if err := spec.UnarchiveConversation(ctx, identifier); err != nil {
		return SessionLifecycleResult{}, err
	}
	conversationID, sessionID, key, err := spec.ResolveConversation(ctx, identifier)
	if err != nil {
		return SessionLifecycleResult{Archived: false}, nil
	}
	stableID := sessionID
	if id, stableErr := spec.StableID(ctx, conversationID); stableErr == nil {
		stableID = id
	}
	return SessionLifecycleResult{SessionID: stableID, SessionKey: key, Archived: false}, nil
}

// CloseKeyActor removes the resident session for key and invokes closeFn.
func (r *Runtime) CloseKeyActor(ctx context.Context, key string, closeFn func(context.Context, *SessionRuntimeState) error) error {
	managed := r.LookupSession(key)
	if managed == nil {
		return nil
	}
	cache := r.SessionCache()
	if cache == nil {
		return nil
	}
	if _, ok := cache.Delete(key); !ok {
		return nil
	}
	managed.BeginClose()
	if closeFn != nil {
		return closeFn(ctx, managed)
	}
	return nil
}

// CloseConversationActors closes every resident actor for conversationID.
func (r *Runtime) CloseConversationActors(ctx context.Context, conversationID string,
	closeFn func(context.Context, *SessionRuntimeState) error) {
	cache := r.SessionCache()
	if cache == nil {
		return
	}
	var closing []*SessionRuntimeState
	for _, entry := range cache.Entries() {
		if entry.Value.ConversationID() != conversationID {
			continue
		}
		if cache.DeleteIfEqual(entry.Key, entry.Value) {
			entry.Value.BeginClose()
			closing = append(closing, entry.Value)
		}
	}
	for _, managed := range closing {
		if closeFn != nil {
			_ = closeFn(ctx, managed)
		}
	}
}
