package app

import (
	"context"

	"shelton/internal/contract"
	"shelton/internal/localapi"

	"shelton/internal/app/kernel"
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

type sessionState = kernel.SessionState

func (r *Runtime) resolveSessionState(ctx context.Context, identifier string) (sessionState, error) {
	return r.sessionResolver.Resolve(ctx, identifier)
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
		PendingApprovals: pendingContractFromLocal(managed.pendingApprovals(r.approvals.Pending())),
	}, nil
}

func pendingContractFromLocal(items []localapi.PendingApproval) []contract.PendingApproval {
	out := make([]contract.PendingApproval, 0, len(items))
	for _, item := range items {
		out = append(out, contract.PendingApproval{ID: item.ID, ToolName: item.ToolName, Command: item.Command})
	}
	return out
}

func pendingLocalFromContract(items []contract.PendingApproval) []localapi.PendingApproval {
	out := make([]localapi.PendingApproval, 0, len(items))
	for _, item := range items {
		out = append(out, localapi.PendingApproval{ID: item.ID, ToolName: item.ToolName, Command: item.Command})
	}
	return out
}

// Session resolver helpers keep all direct store lookups out of the contract
// services and entry adapters.
func (r *Runtime) sessionBinding(ctx context.Context, key string) (sqlite.Binding, error) {
	return r.sessionResolver.Binding(ctx, key)
}
func (r *Runtime) sessionRecord(ctx context.Context, id string) (model.Session, error) {
	return r.sessionResolver.Record(ctx, id)
}
func (r *Runtime) sessionConversation(ctx context.Context, id string) (model.Conversation, error) {
	return r.sessionResolver.Conversation(ctx, id)
}
func (r *Runtime) sessionStableID(ctx context.Context, conversationID string) (string, error) {
	return r.sessionResolver.StableID(ctx, conversationID)
}
func (r *Runtime) sessionStableEventID(ctx context.Context, sessionID, conversationID string) (string, error) {
	return r.sessionResolver.StableEventID(ctx, sessionID, conversationID)
}
func (r *Runtime) sessionPublicID(ctx context.Context, identifier string) (string, error) {
	return r.sessionResolver.PublicID(ctx, identifier)
}
func (r *Runtime) sessionMessages(ctx context.Context, sessionID string) ([]model.Message, error) {
	return r.sessionResolver.Messages(ctx, sessionID)
}
