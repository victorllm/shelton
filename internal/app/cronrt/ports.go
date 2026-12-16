package cronrt

import (
	"context"
	"time"

	"shelton/internal/agent"
	"shelton/internal/cron"
	"shelton/internal/gateway"
	"shelton/internal/model"
	sessionsearch "shelton/internal/tool/builtin/sessionsearch"
)

// ExecutorStore is the persistence surface needed to run and schedule a cron
// agent turn.
type ExecutorStore interface {
	agent.Store
	agent.ConversationUsageReader
	sessionsearch.Searcher
	cron.Store
	CreateConversation(ctx context.Context, conversation model.Conversation) error
	CreateSession(ctx context.Context, session model.Session) error
}

// ControlPlaneStore is the persistence surface needed by cron delivery/recovery.
type ControlPlaneStore interface {
	gateway.PrincipalStore
	gateway.BindingStore
	gateway.OutboxStore
	ListCronJobs(ctx context.Context) ([]model.CronJob, error)
	RecoverableCronRuns(ctx context.Context, since time.Time, limit int) ([]model.CronRun, error)
}
