package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"shelton/internal/model"
	"shelton/internal/observability"
)

// AuditEventRow is one canonical audit row with its export cursor id.
type AuditEventRow struct {
	ID    int64
	Event observability.AuditEvent
}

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
		return appendAuditEventTx(ctx, tx, event, payload)
	})
}

func appendAuditEventTx(ctx context.Context, tx *sql.Tx, event observability.AuditEvent, payload []byte) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO audit_events(created_at, type, payload) VALUES(?, ?, ?)`,
		event.Time.UTC().Unix(), event.Type, string(payload))
	return classifyError("store.audit_event.record", err)
}

// RecordToolAuditWithEvent writes the tool_audit row and its canonical
// audit_events projection in one transaction.
func (s *Store) RecordToolAuditWithEvent(ctx context.Context, record model.ToolAuditRecord, event observability.AuditEvent) error {
	if err := record.Validate(); err != nil {
		return err
	}
	if event.Type == "" {
		return model.NewError(model.CodeInvalidInput, "store.record_tool_audit", "event type is empty")
	}
	createdAt := record.CreatedAt.UTC()
	if record.CreatedAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	event.Time = createdAt
	payload, err := json.Marshal(event)
	if err != nil {
		return model.WrapError(model.CodeInternal, "store.record_tool_audit", err)
	}
	return s.withWriteTx(ctx, "store.record_tool_audit", func(ctx context.Context, tx *sql.Tx) error {
		if err := recordToolAuditTx(ctx, tx, record, createdAt); err != nil {
			return err
		}
		return appendAuditEventTx(ctx, tx, event, payload)
	})
}

// RecordApprovalWithEvent upserts an approval and its canonical audit event in
// one transaction.
func (s *Store) RecordApprovalWithEvent(ctx context.Context, record model.ApprovalRecord, event observability.AuditEvent) error {
	if err := record.Validate(); err != nil {
		return err
	}
	if event.Type == "" {
		return model.NewError(model.CodeInvalidInput, "store.record_approval", "event type is empty")
	}
	createdAt := record.CreatedAt.UTC()
	if record.CreatedAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	var resolvedAt any
	if !record.ResolvedAt.IsZero() {
		resolvedAt = record.ResolvedAt.UTC().Unix()
	}
	event.Time = createdAt
	payload, err := json.Marshal(event)
	if err != nil {
		return model.WrapError(model.CodeInternal, "store.record_approval", err)
	}
	return s.withWriteTx(ctx, "store.record_approval", func(ctx context.Context, tx *sql.Tx) error {
		if err := recordApprovalTx(ctx, tx, record, createdAt, resolvedAt); err != nil {
			return err
		}
		return appendAuditEventTx(ctx, tx, event, payload)
	})
}

// ListUnexportedAuditEvents returns canonical audit rows whose JSONL export is
// still pending, oldest first.
func (s *Store) ListUnexportedAuditEvents(ctx context.Context, limit int) ([]AuditEventRow, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, payload FROM audit_events WHERE exported_at IS NULL ORDER BY id ASC LIMIT ?`, limit)
	if err != nil {
		return nil, classifyError("store.audit_event.export_list", err)
	}
	defer func() { _ = rows.Close() }()
	var out []AuditEventRow
	for rows.Next() {
		var row AuditEventRow
		var raw string
		if err := rows.Scan(&row.ID, &raw); err != nil {
			return nil, classifyError("store.audit_event.export_list", err)
		}
		if err := json.Unmarshal([]byte(raw), &row.Event); err != nil {
			continue
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// MarkAuditEventsExported advances the JSONL export cursor.
func (s *Store) MarkAuditEventsExported(ctx context.Context, ids []int64, now time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	now = normalizeNow(now)
	return s.withWriteTx(ctx, "store.audit_event.export_mark", func(ctx context.Context, tx *sql.Tx) error {
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `UPDATE audit_events SET exported_at = ? WHERE id = ?`, now.Unix(), id); err != nil {
				return classifyError("store.audit_event.export_mark", err)
			}
		}
		return nil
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
