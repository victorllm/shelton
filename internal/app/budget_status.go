package app

import (
	"context"
	"time"

	"shelton/internal/model"
)

// BudgetStatus is the read-only view behind /budget. It contains counters and
// fixed labels only, never prompt or message text.
type BudgetStatus struct {
	Key string `json:"key"`
	// SessionID is the stable public session id.
	SessionID string `json:"session_id"`
	// ActiveSessionID and ConversationID are internal and never serialized.
	ActiveSessionID   string                    `json:"-"`
	ConversationID    string                    `json:"-"`
	LastTurnStatus    string                    `json:"last_turn_status,omitempty"`
	LastTurnAt        time.Time                 `json:"last_turn_at,omitempty"`
	LastTurnUsage     model.Usage               `json:"last_turn_usage"`
	ConversationUsage model.Usage               `json:"conversation_usage"`
	MaxTokensPerTurn  int                       `json:"max_tokens_per_turn"`
	MaxCostPerSession float64                   `json:"max_cost_per_session_usd"`
	TokensDisabled    bool                      `json:"tokens_disabled"`
	CostDisabled      bool                      `json:"cost_disabled"`
	Context           *model.SessionContextInfo `json:"context,omitempty"`
}

// BudgetStatus returns the current session's budget and context view.
func (r *Runtime) BudgetStatus(ctx context.Context, key string) (BudgetStatus, error) {
	managed, err := r.session(ctx, key)
	if err != nil {
		return BudgetStatus{}, err
	}
	status := BudgetStatus{Key: managed.key}
	managed.mu.Lock()
	status.ActiveSessionID = managed.current
	status.ConversationID = managed.conversationID
	status.LastTurnStatus = managed.lastTurnStatus
	status.LastTurnAt = managed.lastTurnAt
	status.LastTurnUsage = managed.lastTurnUsage
	managed.mu.Unlock()
	if status.ActiveSessionID == "" {
		status.ActiveSessionID = managed.actor.SessionID()
	}
	status.SessionID, err = r.store.StableSessionID(ctx, status.ConversationID)
	if err != nil {
		return BudgetStatus{}, err
	}
	status.ConversationUsage, err = r.store.ConversationUsage(ctx, status.ConversationID)
	if err != nil {
		return BudgetStatus{}, err
	}
	if r.cfg != nil {
		status.MaxTokensPerTurn = r.cfg.Agent.MaxTokensPerTurn
		status.MaxCostPerSession = r.cfg.Agent.MaxCostPerSessionUSD
	}
	status.TokensDisabled = status.MaxTokensPerTurn == 0
	status.CostDisabled = status.MaxCostPerSession == 0
	if detail, showErr := r.store.ShowSession(ctx, status.ActiveSessionID); showErr == nil {
		if fillErr := fillSessionContext(ctx, r.store, &detail); fillErr == nil {
			status.Context = detail.Context
		}
	}
	return status, nil
}
