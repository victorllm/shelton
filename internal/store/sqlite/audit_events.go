package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"shelton/internal/model"
	"shelton/internal/observability"
)

// RecordAuditEvent persists one canonical audit event projection.
func (s *Store) RecordAuditEvent(ctx context.Context, event observability.AuditEvent) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "store.audit_event", "context is nil")
	}
	if event.Time.IsZero() {
		event.Time = time.Now().UTC()
	}
	if event.Type == "" {
		return model.NewError(model.CodeInvalidInput, "store.audit_event", "event type is empty")
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return model.WrapError(model.CodeInternal, "store.audit_event", err)
	}
	return s.withWriteTx(ctx, "store.audit_event.record", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO audit_events(created_at, type, payload) VALUES(?, ?, ?)`,
			event.Time.UTC().Unix(), event.Type, string(payload))
		return classifyError("store.audit_event.record", err)
	})
}

// QueryAuditEvents returns the newest limit events in chronological order.
func (s *Store) QueryAuditEvents(ctx context.Context, limit int) ([]observability.AuditEvent, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.QueryContext(ctx, `SELECT payload FROM audit_events ORDER BY created_at DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, classifyError("store.audit_event.query", err)
	}
	defer func() { _ = rows.Close() }()
	events := make([]observability.AuditEvent, 0, limit)
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, classifyError("store.audit_event.query", err)
		}
		var event observability.AuditEvent
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			continue
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.audit_event.query", err)
	}
	for i, j := 0, len(events)-1; i < j; i, j = i+1, j-1 {
		events[i], events[j] = events[j], events[i]
	}
	return events, nil
}
