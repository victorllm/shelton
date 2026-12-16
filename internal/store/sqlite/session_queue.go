package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"shelton/internal/model"
)

const (
	defaultSessionQueueLimit = 100
	maxSessionQueueLimit     = 1000
)

// EnqueueSessionMessage inserts one durable queued message.
func (s *Store) EnqueueSessionMessage(ctx context.Context, message model.SessionQueueMessage) error {
	return s.enqueueSessionMessage(ctx, message, 0)
}

// EnqueueSessionMessageLimited inserts a queued message only when the current
// queued depth for the session is below maxDepth. The check and insert share
// one write transaction so concurrent submissions cannot exceed the limit.
func (s *Store) EnqueueSessionMessageLimited(ctx context.Context, message model.SessionQueueMessage, maxDepth int) error {
	if maxDepth <= 0 {
		return model.NewError(model.CodeInvalidInput, "store.session_queue.enqueue", "max depth must be positive")
	}
	return s.enqueueSessionMessage(ctx, message, maxDepth)
}

func (s *Store) enqueueSessionMessage(ctx context.Context, message model.SessionQueueMessage, maxDepth int) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "store.session_queue", "context is nil")
	}
	if message.State == "" {
		message.State = model.SessionQueueQueued
	}
	if message.State != model.SessionQueueQueued {
		return model.NewError(model.CodeInvalidInput, "store.session_queue", "enqueue state must be queued")
	}
	if message.Priority == 0 {
		message.Priority = 50
	}
	if message.CreatedAt.IsZero() {
		message.CreatedAt = time.Now().UTC()
	}
	if err := message.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(message.Attachments)
	if err != nil {
		return model.WrapError(model.CodeInternal, "store.session_queue", err)
	}
	return s.withWriteTx(ctx, "store.session_queue.enqueue", func(ctx context.Context, tx *sql.Tx) error {
		return enqueueSessionMessageTx(ctx, tx, message, raw, maxDepth)
	})
}

// AcceptSessionMessageWithDelivery inserts a preassigned session queue row and
// its TurnDelivery in one transaction. It is the durable accept boundary for
// external channel messages: either both records exist or neither does.
func (s *Store) AcceptSessionMessageWithDelivery(ctx context.Context, message model.SessionQueueMessage,
	delivery model.TurnDelivery, maxDepth int,
) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "store.session_queue.accept_delivery", "context is nil")
	}
	if maxDepth <= 0 {
		maxDepth = 16
	}
	if message.State == "" {
		message.State = model.SessionQueueQueued
	}
	if message.Priority == 0 {
		message.Priority = 50
	}
	if message.CreatedAt.IsZero() {
		message.CreatedAt = time.Now().UTC()
	}
	if err := message.Validate(); err != nil {
		return err
	}
	if delivery.State == "" {
		delivery.State = model.TurnDeliveryAccepted
	}
	if delivery.CreatedAt.IsZero() {
		delivery.CreatedAt = message.CreatedAt
	}
	if delivery.UpdatedAt.IsZero() {
		delivery.UpdatedAt = delivery.CreatedAt
	}
	if err := delivery.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(message.Attachments)
	if err != nil {
		return model.WrapError(model.CodeInternal, "store.session_queue.accept_delivery", err)
	}
	return s.withWriteTx(ctx, "store.session_queue.accept_delivery", func(ctx context.Context, tx *sql.Tx) error {
		if err := enqueueSessionMessageTx(ctx, tx, message, raw, maxDepth); err != nil {
			return err
		}
		return insertTurnDeliveryTx(ctx, tx, delivery)
	})
}

func enqueueSessionMessageTx(ctx context.Context, tx *sql.Tx, message model.SessionQueueMessage,
	raw []byte, maxDepth int,
) error {
	if maxDepth > 0 {
		var depth int
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM session_queue WHERE session_key = ? AND state = ?`,
			message.SessionKey, string(model.SessionQueueQueued)).Scan(&depth); err != nil {
			return classifyError("store.session_queue.enqueue", err)
		}
		if depth >= maxDepth {
			return model.NewError(model.CodeQueueFull, "store.session_queue.enqueue",
				"session queue is full")
		}
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO session_queue
			(id, session_key, conversation_id, text, attachments, source, state,
			 priority, created_at, attempts, error_code, error_summary)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', '')`,
		message.ID, message.SessionKey, message.ConversationID, message.Text,
		string(raw), message.Source, string(message.State), message.Priority,
		message.CreatedAt.UTC().Unix(), message.Attempts)
	if err != nil {
		return classifyError("store.session_queue.enqueue", err)
	}
	return nil
}

// ClaimSessionMessage atomically moves one queued row to dispatched.
func (s *Store) ClaimSessionMessage(ctx context.Context, id string) error {
	if id == "" {
		return model.NewError(model.CodeInvalidInput, "store.session_queue.claim", "id is empty")
	}
	return s.withWriteTx(ctx, "store.session_queue.claim", func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE session_queue
			SET state = ?, dispatched_at = ?, attempts = attempts + 1
			WHERE id = ? AND state = ?`,
			string(model.SessionQueueDispatched), time.Now().UTC().Unix(), id,
			string(model.SessionQueueQueued))
		if err != nil {
			return classifyError("store.session_queue.claim", err)
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return classifyError("store.session_queue.claim", err)
		}
		if rows == 0 {
			return model.NewError(model.CodeConflict, "store.session_queue.claim",
				"queued message is no longer claimable")
		}
		return nil
	})
}

// FinishSessionMessage moves a dispatched row to one terminal state. It is
// idempotent: a missing/dispatched-lost row does not fail the caller.
func (s *Store) FinishSessionMessage(ctx context.Context, id string, state model.SessionQueueState,
	errorCode, errorSummary string,
) error {
	if id == "" {
		return model.NewError(model.CodeInvalidInput, "store.session_queue.finish", "id is empty")
	}
	if !state.Terminal() {
		return model.NewError(model.CodeInvalidInput, "store.session_queue.finish", "state is not terminal")
	}
	return s.withWriteTx(ctx, "store.session_queue.finish", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE session_queue
			SET state = ?, completed_at = ?, error_code = ?, error_summary = ?
			WHERE id = ? AND state IN (?, ?)`,
			string(state), time.Now().UTC().Unix(), errorCode, truncate(errorSummary, 500),
			id, string(model.SessionQueueQueued), string(model.SessionQueueDispatched))
		if err != nil {
			return classifyError("store.session_queue.finish", err)
		}
		return nil
	})
}

// ListQueuedSessionMessages returns queued rows for one key in execution order.
func (s *Store) ListQueuedSessionMessages(ctx context.Context, key string, limit int) ([]model.SessionQueueMessage, error) {
	if key == "" {
		return nil, model.NewError(model.CodeInvalidInput, "store.session_queue.list", "session key is empty")
	}
	if limit <= 0 {
		limit = defaultSessionQueueLimit
	}
	if limit > maxSessionQueueLimit {
		limit = maxSessionQueueLimit
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, session_key, conversation_id, text, attachments, source, state,
		       priority, created_at, dispatched_at, completed_at, attempts,
		       error_code, error_summary
		FROM session_queue
		WHERE session_key = ? AND state = ?
		ORDER BY priority DESC, created_at ASC, id ASC
		LIMIT ?`, key, string(model.SessionQueueQueued), limit)
	if err != nil {
		return nil, classifyError("store.session_queue.list", err)
	}
	defer func() { _ = rows.Close() }()
	messages := make([]model.SessionQueueMessage, 0, limit)
	for rows.Next() {
		message, err := scanSessionQueue(rows)
		if err != nil {
			return nil, classifyError("store.session_queue.list", err)
		}
		messages = append(messages, message)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.session_queue.list", err)
	}
	return messages, nil
}

// RecoverSessionQueue marks dispatched rows interrupted after a crash. Queued
// rows remain queued for replay.
func (s *Store) RecoverSessionQueue(ctx context.Context, now time.Time) (int, error) {
	now = normalizeNow(now)
	var affected int64
	err := s.withWriteTx(ctx, "store.session_queue.recover", func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE session_queue
			SET state = ?, completed_at = ?, error_code = ?, error_summary = ?
			WHERE state = ?`,
			string(model.SessionQueueInterrupted), now.Unix(), "interrupted",
			"process restarted before the queued message completed",
			string(model.SessionQueueDispatched))
		if err != nil {
			return classifyError("store.session_queue.recover", err)
		}
		affected, err = result.RowsAffected()
		return err
	})
	return int(affected), err
}

// PruneSessionQueue deletes terminal rows older than the cutoff.
func (s *Store) PruneSessionQueue(ctx context.Context, before time.Time) (int, error) {
	if before.IsZero() {
		return 0, nil
	}
	var affected int64
	err := s.withWriteTx(ctx, "store.session_queue.prune", func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			DELETE FROM session_queue
			WHERE state IN (?, ?, ?, ?)
			  AND COALESCE(completed_at, dispatched_at, created_at) < ?`,
			string(model.SessionQueueCompleted), string(model.SessionQueueCanceled),
			string(model.SessionQueueInterrupted), string(model.SessionQueueFailed),
			before.UTC().Unix())
		if err != nil {
			return classifyError("store.session_queue.prune", err)
		}
		affected, err = result.RowsAffected()
		return err
	})
	return int(affected), err
}

// SessionQueueDepth returns the queued row count for one key.
func (s *Store) SessionQueueDepth(ctx context.Context, key string) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM session_queue WHERE session_key = ? AND state = ?`,
		key, string(model.SessionQueueQueued)).Scan(&count); err != nil {
		return 0, classifyError("store.session_queue.depth", err)
	}
	return count, nil
}

func scanSessionQueue(row interface{ Scan(...any) error }) (model.SessionQueueMessage, error) {
	var (
		message     model.SessionQueueMessage
		attachments string
		state       string
		dispatched  sql.NullInt64
		completed   sql.NullInt64
		created     int64
	)
	if err := row.Scan(
		&message.ID, &message.SessionKey, &message.ConversationID, &message.Text,
		&attachments, &message.Source, &state, &message.Priority, &created,
		&dispatched, &completed, &message.Attempts, &message.ErrorCode, &message.ErrorSummary,
	); err != nil {
		return model.SessionQueueMessage{}, err
	}
	message.State = model.SessionQueueState(state)
	message.CreatedAt = timeFromUnix(created)
	if dispatched.Valid && dispatched.Int64 > 0 {
		t := timeFromUnix(dispatched.Int64)
		message.DispatchedAt = &t
	}
	if completed.Valid && completed.Int64 > 0 {
		t := timeFromUnix(completed.Int64)
		message.CompletedAt = &t
	}
	if err := json.Unmarshal([]byte(attachments), &message.Attachments); err != nil {
		return model.SessionQueueMessage{}, fmt.Errorf("decode attachments: %w", err)
	}
	return message, nil
}

// SessionQueueKeyStats summarizes one key's queue states without content.
func (s *Store) SessionQueueKeyStats(ctx context.Context, key string) (SessionQueueKeyStats, error) {
	if key == "" {
		return SessionQueueKeyStats{}, model.NewError(model.CodeInvalidInput, "store.session_queue.key_stats", "session key is empty")
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT state, COUNT(*), MIN(CASE WHEN state = ? THEN created_at END)
		FROM session_queue WHERE session_key = ? GROUP BY state`, string(model.SessionQueueQueued), key)
	if err != nil {
		return SessionQueueKeyStats{}, classifyError("store.session_queue.key_stats", err)
	}
	defer func() { _ = rows.Close() }()
	var stats SessionQueueKeyStats
	for rows.Next() {
		var (
			state  string
			count  int
			oldest sql.NullInt64
		)
		if err := rows.Scan(&state, &count, &oldest); err != nil {
			return SessionQueueKeyStats{}, classifyError("store.session_queue.key_stats", err)
		}
		if oldest.Valid && oldest.Int64 > 0 {
			t := timeFromUnix(oldest.Int64)
			stats.OldestQueuedAt = &t
		}
		switch model.SessionQueueState(state) {
		case model.SessionQueueQueued:
			stats.Queued = count
		case model.SessionQueueDispatched:
			stats.Dispatched = count
		case model.SessionQueueInterrupted:
			stats.Interrupted = count
		default:
			if model.SessionQueueState(state).Terminal() {
				stats.Terminal += count
			}
		}
	}
	if err := rows.Err(); err != nil {
		return SessionQueueKeyStats{}, classifyError("store.session_queue.key_stats", err)
	}
	return stats, nil
}

func truncate(value string, limit int) string {
	if limit <= 0 || len(value) <= limit {
		return value
	}
	return value[:limit]
}

// CancelQueuedSessionMessages moves every queued row for one key to canceled.
func (s *Store) CancelQueuedSessionMessages(ctx context.Context, key, errorCode string) (int, error) {
	if key == "" {
		return 0, model.NewError(model.CodeInvalidInput, "store.session_queue.cancel", "session key is empty")
	}
	var affected int64
	err := s.withWriteTx(ctx, "store.session_queue.cancel", func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE session_queue
			SET state = ?, completed_at = ?, error_code = ?, error_summary = ?
			WHERE session_key = ? AND state = ?`,
			string(model.SessionQueueCanceled), time.Now().UTC().Unix(), errorCode,
			"queued session was replaced or deleted", key, string(model.SessionQueueQueued))
		if err != nil {
			return classifyError("store.session_queue.cancel", err)
		}
		affected, err = result.RowsAffected()
		return err
	})
	return int(affected), err
}

// SessionQueueStats summarizes durable queue states for diagnostics.
type SessionQueueStats struct {
	Queued         int
	Dispatched     int
	Interrupted    int
	Terminal       int
	OldestQueuedAt *time.Time
}

// SessionQueueKeyStats summarizes one session key's non-content queue state.
type SessionQueueKeyStats struct {
	Queued         int
	Dispatched     int
	Interrupted    int
	Terminal       int
	OldestQueuedAt *time.Time
}

// SessionQueueStats reports non-content queue counts.
func (s *Store) SessionQueueStats(ctx context.Context) (SessionQueueStats, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT state, COUNT(*), MIN(CASE WHEN state = ? THEN created_at END)
		FROM session_queue GROUP BY state`, string(model.SessionQueueQueued))
	if err != nil {
		return SessionQueueStats{}, classifyError("store.session_queue.stats", err)
	}
	defer func() { _ = rows.Close() }()
	var stats SessionQueueStats
	for rows.Next() {
		var (
			state  string
			count  int
			oldest sql.NullInt64
		)
		if err := rows.Scan(&state, &count, &oldest); err != nil {
			return SessionQueueStats{}, classifyError("store.session_queue.stats", err)
		}
		if oldest.Valid && oldest.Int64 > 0 {
			t := timeFromUnix(oldest.Int64)
			stats.OldestQueuedAt = &t
		}
		switch model.SessionQueueState(state) {
		case model.SessionQueueQueued:
			stats.Queued = count
		case model.SessionQueueDispatched:
			stats.Dispatched = count
		case model.SessionQueueInterrupted:
			stats.Interrupted = count
		default:
			if model.SessionQueueState(state).Terminal() {
				stats.Terminal += count
			}
		}
	}
	if err := rows.Err(); err != nil {
		return SessionQueueStats{}, classifyError("store.session_queue.stats", err)
	}
	return stats, nil
}
