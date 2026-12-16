// Package store defines consumer-side persistence ports. Concrete adapters
// live under internal/store/sqlite; app services depend on these interfaces.
package store

import (
	"context"
	"time"

	"shelton/internal/model"
	"shelton/internal/observability"
)

// ReadModelStore is the read-only dashboard/query surface.
type ReadModelStore interface {
	ListSessions(ctx context.Context, limit int) ([]model.SessionListItem, error)
	ListSessionsIncludingArchived(ctx context.Context, limit int) ([]model.SessionListItem, error)
	SessionQueueKeyStats(ctx context.Context, key string) (model.SessionQueueKeyStats, error)
	ShowSession(ctx context.Context, identifier string) (model.SessionDetail, error)
	GetSession(ctx context.Context, id string) (model.Session, error)
	GetConversation(ctx context.Context, id string) (model.Conversation, error)
	ActiveSessionKey(ctx context.Context, sessionID string) (string, error)
	RecentMessages(ctx context.Context, sessionID string, limit int) ([]model.Message, error)
	QueryUsage(ctx context.Context, filter model.UsageFilter) (model.UsageSummary, error)
	QueryAuditEvents(ctx context.Context, limit int) ([]observability.AuditEvent, error)
}

// RetentionStore is the persistence surface used by the retention janitor.
type RetentionStore interface {
	PruneCronRuns(ctx context.Context, before time.Time, batch int) (int, error)
}

// UsageReadStore is the persistence surface used by usage reports.
type UsageReadStore interface {
	QueryUsage(ctx context.Context, filter model.UsageFilter) (model.UsageSummary, error)
}
