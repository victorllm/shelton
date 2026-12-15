package app

import (
	"context"
	"strings"

	"shelton/internal/localapi"
)

// sessionState is the internal session view used by the runtime, contract
// services and internal command planes. It deliberately never crosses a public
// HTTP/ACP boundary: public DTOs carry only the stable session id and public
// metadata.
type sessionState struct {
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
	PendingApprovals    []localapi.PendingApproval
	Created             bool
	FollowedCompression bool
}

func (r *Runtime) resolveSessionState(ctx context.Context, identifier string) (sessionState, error) {
	if err := ctx.Err(); err != nil {
		return sessionState{}, err
	}
	resolved, err := r.store.ResolveActiveSession(ctx, identifier)
	if err != nil {
		return sessionState{}, err
	}
	state := sessionState{
		ID:              resolved.StableSessionID,
		Key:             resolved.SessionKey,
		ActiveSegmentID: resolved.SessionID,
		ConversationID:  resolved.ConversationID,
		ParentSegmentID: "",
		Source:          string(resolved.Source),
		Status:          string(resolved.Status),
		Active:          resolved.Active,
	}
	if stored, err := r.store.GetSession(ctx, resolved.SessionID); err == nil {
		state.Model = stored.Model
		state.ParentSegmentID = stored.ParentSessionID
	}
	if conversation, err := r.store.GetConversation(ctx, resolved.ConversationID); err == nil {
		state.Archived = conversation.ArchivedAt != nil
		if ws := strings.TrimSpace(conversation.Metadata["workspace"]); ws != "" {
			state.Workspace = ws
		}
	}
	return state, nil
}

func (r *Runtime) activeSessionState(ctx context.Context, key string) (sessionState, error) {
	managed, err := r.session(ctx, key)
	if err != nil {
		return sessionState{}, err
	}
	activeID := managed.actor.SessionID()
	stableID, err := r.store.StableSessionID(ctx, managed.conversationID)
	if err != nil {
		return sessionState{}, err
	}
	stored, err := r.store.GetSession(ctx, activeID)
	if err != nil {
		return sessionState{}, err
	}
	return sessionState{
		ID:               stableID,
		Key:              managed.key,
		ActiveSegmentID:  activeID,
		ConversationID:   managed.conversationID,
		ParentSegmentID:  stored.ParentSessionID,
		Workspace:        managed.workspace,
		Model:            managed.currentModel(),
		Status:           string(stored.Status),
		Source:           string(stored.Source),
		State:            string(managed.actor.State()),
		QueueMode:        managed.actor.QueueMode(),
		Queued:           managed.actor.Pending(),
		MessageCount:     stored.MessageCount,
		Active:           true,
		PendingApprovals: managed.pendingApprovals(r.approvals.Pending()),
	}, nil
}
