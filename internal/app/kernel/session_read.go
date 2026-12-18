package kernel

import (
	"context"

	"shelton/internal/model"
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
