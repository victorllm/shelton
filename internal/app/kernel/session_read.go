package kernel

import (
	"context"

	"shelton/internal/approval"
	"shelton/internal/contract"
	"shelton/internal/model"
	"shelton/internal/session"
)

// SessionMessagePage is the neutral history projection for a session key.
type SessionMessagePage struct {
	Key       string
	SessionID string
	Messages  []model.Message
}

// ReadMessages returns the bounded displayable history for a session.
func (r *Runtime) ReadMessages(ctx context.Context, key string, limit int,
	resolve func(ctx context.Context, key string) (*SessionRuntimeState, error),
) (SessionMessagePage, error) {
	managed, err := resolve(ctx, key)
	if err != nil {
		return SessionMessagePage{}, err
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	sessionID := managed.Actor().SessionID()
	history, err := r.store.Messages(ctx, sessionID)
	if err != nil {
		return SessionMessagePage{}, err
	}
	displayable := make([]model.Message, 0, len(history))
	for _, message := range history {
		if message.Role == model.RoleUser || message.Role == model.RoleAssistant {
			displayable = append(displayable, message)
		}
	}
	if len(displayable) > limit {
		displayable = displayable[len(displayable)-limit:]
	}
	publicID, err := r.store.StableSessionID(ctx, managed.ConversationID())
	if err != nil {
		return SessionMessagePage{}, err
	}
	return SessionMessagePage{Key: managed.Key(), SessionID: publicID, Messages: displayable}, nil
}

// ActiveSessionState builds the neutral internal session view from the live
// session runtime state and persisted session record.
func (r *Runtime) ActiveSessionState(ctx context.Context, key string,
	resolve func(ctx context.Context, key string) (*SessionRuntimeState, error),
	pending func() []approval.Request,
) (SessionState, error) {
	managed, err := resolve(ctx, key)
	if err != nil {
		return SessionState{}, err
	}
	activeID := managed.Actor().SessionID()
	stableID, err := r.store.StableSessionID(ctx, managed.ConversationID())
	if err != nil {
		return SessionState{}, err
	}
	stored, err := r.store.GetSession(ctx, activeID)
	if err != nil {
		return SessionState{}, err
	}
	var approvals []contract.PendingApproval
	if pending != nil {
		for _, view := range managed.PendingApprovalViews(pending()) {
			approvals = append(approvals, contract.PendingApproval{
				ID: view.ID, ToolName: view.ToolName, Command: view.Command,
			})
		}
	}
	return NewActiveSessionState(ActiveSessionInput{
		StableID: stableID, Key: managed.Key(), ActiveSegmentID: activeID,
		ConversationID: managed.ConversationID(), ParentSegmentID: stored.ParentSessionID,
		Workspace: managed.Workspace(), Model: managed.CurrentModel(),
		Status: string(stored.Status), Source: string(stored.Source),
		State: string(managed.Actor().State()), QueueMode: managed.Actor().QueueMode(),
		Queued: managed.Actor().Pending(), MessageCount: stored.MessageCount,
		PendingApprovals: approvals,
	}), nil
}

// ReadSessionQueue returns the neutral durable queue view for one key.
func (r *Runtime) ReadSessionQueue(ctx context.Context, key string, limit int,
	list func(ctx context.Context, key string, limit int) ([]model.SessionQueueMessage, error),
	depth func(ctx context.Context, key string) (int, error),
) (contract.QueueStatus, error) {
	if err := session.ValidateKey(key); err != nil {
		return contract.QueueStatus{}, err
	}
	if limit <= 0 {
		limit = 100
	}
	messages, err := list(ctx, key, limit)
	if err != nil {
		return contract.QueueStatus{}, err
	}
	queued, err := depth(ctx, key)
	if err != nil {
		return contract.QueueStatus{}, err
	}
	status := contract.QueueStatus{Key: key, Queued: queued}
	for _, message := range messages {
		status.Items = append(status.Items, contract.QueueItem{
			ID: message.ID, Source: message.Source, CreatedAt: message.CreatedAt,
			AttachmentCount: len(message.Attachments), TextBytes: len(message.Text),
		})
	}
	return status, nil
}
