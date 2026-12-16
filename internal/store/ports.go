// Package store defines consumer-side persistence ports. Concrete adapters
// live under internal/store/sqlite; app services depend on these interfaces.
package store

import (
	"context"
	"reflect"
	"time"

	"shelton/internal/model"
	"shelton/internal/observability"
)

// AuditEventRow is one canonical audit row with its export cursor id.
type AuditEventRow struct {
	ID    int64
	Event observability.AuditEvent
}

// AuditStore is the canonical audit persistence surface.
type AuditStore interface {
	RecordToolAuditWithEvent(ctx context.Context, record model.ToolAuditRecord, event observability.AuditEvent) error
	RecordApprovalWithEvent(ctx context.Context, record model.ApprovalRecord, event observability.AuditEvent) error
	RecordApprovalNotification(ctx context.Context, approvalID, sessionID string, now time.Time) error
	RecordAuditEvent(ctx context.Context, event observability.AuditEvent) error
	ListUnexportedAuditEvents(ctx context.Context, limit int) ([]AuditEventRow, error)
	MarkAuditEventsExported(ctx context.Context, ids []int64, now time.Time) error
}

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

// IsNil reports whether a port value is nil, including a typed nil pointer
// stored inside an interface.
func IsNil(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return rv.IsNil()
	default:
		return false
	}
}
