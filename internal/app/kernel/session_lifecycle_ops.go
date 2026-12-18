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
