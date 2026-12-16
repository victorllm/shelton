package kernel

import (
	"context"
	"strings"
	"time"

	"shelton/internal/contract"
	"shelton/internal/model"
)

// SessionState is the internal session view used by the runtime, contract
// services and command planes. It never crosses a public HTTP/ACP boundary.
type SessionState struct {
	ID                  string
	Key                 string
	ActiveSegmentID     string
	ConversationID      string
	ParentSegmentID     string
	Workspace           string
	Model               string
	Status              string
	Source              string
	State               string
	Archived            bool
	QueueMode           bool
	Queued              int
	MessageCount        int
	Active              bool
	PendingApprovals    []contract.PendingApproval
	Created             bool
	FollowedCompression bool
}

// SessionStore is the narrow persistence surface required by SessionResolver.
type SessionStore interface {
	ResolveActiveSession(ctx context.Context, identifier string) (model.SessionResolveResult, error)
	GetSession(ctx context.Context, id string) (model.Session, error)
	GetConversation(ctx context.Context, id string) (model.Conversation, error)
	Binding(ctx context.Context, key string) (Binding, error)
	StableSessionID(ctx context.Context, conversationID string) (string, error)
	StableSessionIDForEvent(ctx context.Context, sessionID, conversationID string) (string, error)
	PublicSessionID(ctx context.Context, identifier string) (string, error)
	Messages(ctx context.Context, sessionID string) ([]model.Message, error)
}

// Binding is the consumer-side session binding view used by the resolver.
type Binding struct {
	SessionKey      string
	ConversationID  string
	ActiveSessionID string
	UserID          string
	UpdatedAt       time.Time
}

type SessionResolver struct{ store SessionStore }

func NewSessionResolver(store SessionStore) *SessionResolver {
	return &SessionResolver{store: store}
}

func (s *SessionResolver) Resolve(ctx context.Context, identifier string) (SessionState, error) {
	if err := ctx.Err(); err != nil {
		return SessionState{}, err
	}
	resolved, err := s.store.ResolveActiveSession(ctx, identifier)
	if err != nil {
		return SessionState{}, err
	}
	state := SessionState{
		ID: resolved.StableSessionID, Key: resolved.SessionKey,
		ActiveSegmentID: resolved.SessionID, ConversationID: resolved.ConversationID,
		Source: string(resolved.Source), Status: string(resolved.Status), Active: resolved.Active,
	}
	if stored, err := s.store.GetSession(ctx, resolved.SessionID); err == nil {
		state.Model = stored.Model
		state.ParentSegmentID = stored.ParentSessionID
	}
	if conversation, err := s.store.GetConversation(ctx, resolved.ConversationID); err == nil {
		state.Archived = conversation.ArchivedAt != nil
		if ws := strings.TrimSpace(conversation.Metadata["workspace"]); ws != "" {
			state.Workspace = ws
		}
	}
	return state, nil
}

func (s *SessionResolver) Binding(ctx context.Context, key string) (Binding, error) {
	return s.store.Binding(ctx, key)
}
func (s *SessionResolver) Record(ctx context.Context, id string) (model.Session, error) {
	return s.store.GetSession(ctx, id)
}
func (s *SessionResolver) Conversation(ctx context.Context, id string) (model.Conversation, error) {
	return s.store.GetConversation(ctx, id)
}
func (s *SessionResolver) StableID(ctx context.Context, conversationID string) (string, error) {
	return s.store.StableSessionID(ctx, conversationID)
}
func (s *SessionResolver) StableEventID(ctx context.Context, sessionID, conversationID string) (string, error) {
	return s.store.StableSessionIDForEvent(ctx, sessionID, conversationID)
}
func (s *SessionResolver) PublicID(ctx context.Context, identifier string) (string, error) {
	return s.store.PublicSessionID(ctx, identifier)
}
func (s *SessionResolver) Messages(ctx context.Context, sessionID string) ([]model.Message, error) {
	return s.store.Messages(ctx, sessionID)
}

// ContractRef projects the internal session state onto the public contract DTO.
func (s SessionState) ContractRef() contract.SessionRef {
	return contract.SessionRef{
		ID: s.ID, Key: s.Key, Workspace: s.Workspace, Model: s.Model,
		Status: s.Status, Source: s.Source, Archived: s.Archived, State: s.State,
		QueueMode: s.QueueMode, Queued: s.Queued, MessageCount: s.MessageCount,
		Active: s.Active, PendingApprovals: s.PendingApprovals,
		Created: s.Created, FollowedCompression: s.FollowedCompression,
	}
}

// SessionLifecycleResult is the internal result of resume/fork/archive/unarchive.
type SessionLifecycleResult struct {
	SessionID           string
	SessionKey          string
	Created             bool
	FollowedCompression bool
	MessageCount        int
	Archived            bool
}

// ResolveConversation resolves a session identifier to conversation, segment and key.
func (s *SessionResolver) ResolveConversation(ctx context.Context, identifier string) (string, string, string, error) {
	resolved, err := s.store.ResolveActiveSession(ctx, identifier)
	if err == nil {
		sess, getErr := s.store.GetSession(ctx, resolved.SessionID)
		if getErr != nil {
			return "", "", "", getErr
		}
		return sess.ConversationID, resolved.SessionID, resolved.SessionKey, nil
	}
	sess, getErr := s.store.GetSession(ctx, identifier)
	if getErr == nil {
		return sess.ConversationID, identifier, sess.ID, nil
	}
	binding, bindErr := s.store.Binding(ctx, identifier)
	if bindErr == nil {
		return binding.ConversationID, binding.ActiveSessionID, identifier, nil
	}
	conversation, convErr := s.store.GetConversation(ctx, identifier)
	if convErr == nil {
		sessionID, stableErr := s.store.StableSessionID(ctx, conversation.ID)
		if stableErr == nil {
			return conversation.ID, sessionID, "", nil
		}
	}
	return "", "", "", err
}

// ActiveSessionInput carries runtime-owned fields for constructing the internal
// active session view.
type ActiveSessionInput struct {
	StableID         string
	Key              string
	ActiveSegmentID  string
	ConversationID   string
	ParentSegmentID  string
	Workspace        string
	Model            string
	Status           string
	Source           string
	State            string
	QueueMode        bool
	Queued           int
	MessageCount     int
	PendingApprovals []contract.PendingApproval
}

func NewActiveSessionState(in ActiveSessionInput) SessionState {
	return SessionState{
		ID: in.StableID, Key: in.Key, ActiveSegmentID: in.ActiveSegmentID,
		ConversationID: in.ConversationID, ParentSegmentID: in.ParentSegmentID,
		Workspace: in.Workspace, Model: in.Model, Status: in.Status, Source: in.Source,
		State: in.State, QueueMode: in.QueueMode, Queued: in.Queued,
		MessageCount: in.MessageCount, Active: true, PendingApprovals: in.PendingApprovals,
	}
}
