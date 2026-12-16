package agentops

import (
	"context"
	"time"

	"shelton/internal/agent"
	"shelton/internal/gateway"
	"shelton/internal/model"
	"shelton/internal/subagent"
	sessionsearch "shelton/internal/tool/builtin/sessionsearch"
)

// SubagentNoticeStore is the persistence surface used by completion notices.
type SubagentNoticeStore interface {
	ActiveSessionKey(ctx context.Context, sessionID string) (string, error)
	gateway.PrincipalStore
	gateway.BindingStore
	gateway.InboxStore
	gateway.OutboxStore
	DeliverSubagentBatch(ctx context.Context, batchID, sessionID string,
		messages []model.Message, deliveredAt time.Time) (bool, error)
}

// SubagentStore is the persistence surface required by the child executor and
// manager.
type SubagentStore interface {
	agent.Store
	TurnStateStore
	agent.ConversationUsageReader
	sessionsearch.Searcher
	subagent.Store
	SubagentNoticeStore
	CreateConversation(ctx context.Context, conversation model.Conversation) error
	CreateSession(ctx context.Context, session model.Session) error
}
