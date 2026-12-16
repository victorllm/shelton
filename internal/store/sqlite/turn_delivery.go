package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"shelton/internal/model"
)

const defaultTurnDeliveryLimit = 100

// CreateTurnDelivery inserts one accepted delivery. The unique queue message
// id makes duplicate submission idempotent at the caller boundary and
// detectable as a conflict here.
func (s *Store) CreateTurnDelivery(ctx context.Context, delivery model.TurnDelivery) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "store.turn_delivery.create", "context is nil")
	}
	if delivery.State == "" {
		delivery.State = model.TurnDeliveryAccepted
	}
	if delivery.CreatedAt.IsZero() {
		delivery.CreatedAt = time.Now().UTC()
	}
	if delivery.UpdatedAt.IsZero() {
		delivery.UpdatedAt = delivery.CreatedAt
	}
	if err := delivery.Validate(); err != nil {
		return err
	}
	return s.withWriteTx(ctx, "store.turn_delivery.create", func(ctx context.Context, tx *sql.Tx) error {
		return insertTurnDeliveryTx(ctx, tx, delivery)
	})
}

func insertTurnDeliveryTx(ctx context.Context, tx *sql.Tx, delivery model.TurnDelivery) error {
	target, err := delivery.MarshalTarget()
	if err != nil {
		return err
	}
	ids, err := delivery.MarshalResultMessageIDs()
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO turn_deliveries
			(id, queue_message_id, session_key, conversation_id, target, state,
			 terminal_status, result_message_ids, error_code, error_summary,
			 attempts, lease_owner, lease_until, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		delivery.ID, delivery.QueueMessageID, delivery.SessionKey, delivery.ConversationID,
		target, string(delivery.State), delivery.TerminalStatus, ids,
		delivery.ErrorCode, truncate(delivery.ErrorSummary, 500), delivery.Attempts,
		delivery.LeaseOwner, nullableUnix(delivery.LeaseUntil),
		delivery.CreatedAt.UTC().Unix(), delivery.UpdatedAt.UTC().Unix())
	if err != nil {
		if isUniqueConstraint(err) {
			return model.NewError(model.CodeConflict, "store.turn_delivery.create",
				"delivery for queue message already exists")
		}
		return classifyError("store.turn_delivery.create", err)
	}
	return nil
}

// TurnDelivery loads one delivery by id.
func (s *Store) TurnDelivery(ctx context.Context, id string) (model.TurnDelivery, error) {
	if ctx == nil {
		return model.TurnDelivery{}, model.NewError(model.CodeInvalidInput, "store.turn_delivery.get", "context is nil")
	}
	row := s.db.QueryRowContext(ctx, turnDeliverySelect+` WHERE id = ?`, id)
	delivery, err := scanTurnDelivery(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.TurnDelivery{}, model.NewError(model.CodeNotFound, "store.turn_delivery.get", "delivery not found")
	}
	if err != nil {
		return model.TurnDelivery{}, classifyError("store.turn_delivery.get", err)
	}
	return delivery, nil
}

// TurnDeliveryByQueueMessage loads the delivery linked to a session queue row.
func (s *Store) TurnDeliveryByQueueMessage(ctx context.Context, queueMessageID string) (model.TurnDelivery, error) {
	if ctx == nil {
		return model.TurnDelivery{}, model.NewError(model.CodeInvalidInput, "store.turn_delivery.get", "context is nil")
	}
	row := s.db.QueryRowContext(ctx, turnDeliverySelect+` WHERE queue_message_id = ?`, queueMessageID)
	delivery, err := scanTurnDelivery(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.TurnDelivery{}, model.NewError(model.CodeNotFound, "store.turn_delivery.get", "delivery not found")
	}
	if err != nil {
		return model.TurnDelivery{}, classifyError("store.turn_delivery.get", err)
	}
	return delivery, nil
}

// TransitionTurnDelivery atomically moves a delivery from the expected state
// to the next state, merging update fields. A lost race returns CodeConflict.
func (s *Store) TransitionTurnDelivery(ctx context.Context, id string,
	from, to model.TurnDeliveryState, update model.TurnDeliveryUpdate, now time.Time,
) (model.TurnDelivery, error) {
	if ctx == nil {
		return model.TurnDelivery{}, model.NewError(model.CodeInvalidInput, "store.turn_delivery.transition", "context is nil")
	}
	if !from.Valid() || !to.Valid() {
		return model.TurnDelivery{}, model.NewError(model.CodeInvalidInput, "store.turn_delivery.transition",
			"invalid state")
	}
	if !model.CanTransitionTurnDelivery(from, to) {
		return model.TurnDelivery{}, model.NewError(model.CodeConflict, "store.turn_delivery.transition",
			"invalid delivery state transition")
	}
	now = normalizeNow(now)
	var out model.TurnDelivery
	err := s.withWriteTx(ctx, "store.turn_delivery.transition", func(ctx context.Context, tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, turnDeliverySelect+` WHERE id = ?`, id)
		current, err := scanTurnDelivery(row)
		if errors.Is(err, sql.ErrNoRows) {
			return model.NewError(model.CodeNotFound, "store.turn_delivery.transition", "delivery not found")
		}
		if err != nil {
			return classifyError("store.turn_delivery.transition", err)
		}
		if current.State != from {
			return model.NewError(model.CodeConflict, "store.turn_delivery.transition",
				"delivery state changed concurrently")
		}
		applyTurnDeliveryUpdate(&current, update, now)
		current.State = to
		current.UpdatedAt = now
		switch to {
		case model.TurnDeliveryRunning:
			if current.DispatchedAt == nil {
				ts := now
				current.DispatchedAt = &ts
			}
		case model.TurnDeliveryResultReady:
			ts := now
			current.ResultAt = &ts
			if current.DeliveredAt != nil {
				current.DeliveredAt = nil
			}
		case model.TurnDeliveryOutboxQueued:
			ts := now
			current.OutboxAt = &ts
			current.LeaseOwner = ""
			current.LeaseUntil = nil
		case model.TurnDeliveryDelivered:
			ts := now
			current.DeliveredAt = &ts
			current.LeaseOwner = ""
			current.LeaseUntil = nil
		case model.TurnDeliveryFailed, model.TurnDeliveryCanceled:
			if current.ResultAt == nil {
				ts := now
				current.ResultAt = &ts
			}
			current.LeaseOwner = ""
			current.LeaseUntil = nil
		}
		ids, err := current.MarshalResultMessageIDs()
		if err != nil {
			return err
		}
		target, err := current.MarshalTarget()
		if err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE turn_deliveries SET
				session_key = ?, conversation_id = ?, outbox_id = ?, target = ?, state = ?,
				terminal_status = ?, result_message_ids = ?, error_code = ?, error_summary = ?,
				attempts = ?, lease_owner = ?, lease_until = ?, updated_at = ?,
				dispatched_at = ?, result_at = ?, outbox_at = ?, delivered_at = ?
			WHERE id = ? AND state = ?`,
			current.SessionKey, current.ConversationID, current.OutboxID, target, string(current.State),
			current.TerminalStatus, ids, current.ErrorCode, truncate(current.ErrorSummary, 500),
			current.Attempts, current.LeaseOwner, nullableUnix(current.LeaseUntil),
			current.UpdatedAt.UTC().Unix(), nullableUnix(current.DispatchedAt),
			nullableUnix(current.ResultAt), nullableUnix(current.OutboxAt),
			nullableUnix(current.DeliveredAt), id, string(from))
		if err != nil {
			return classifyError("store.turn_delivery.transition", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return classifyError("store.turn_delivery.transition", err)
		}
		if affected != 1 {
			return model.NewError(model.CodeConflict, "store.turn_delivery.transition",
				"delivery state changed concurrently")
		}
		out = current
		return nil
	})
	return out, err
}

// ListTurnDeliveries returns deliveries in the requested states, oldest first.
func (s *Store) ListTurnDeliveries(ctx context.Context, states []model.TurnDeliveryState, limit int) ([]model.TurnDelivery, error) {
	if ctx == nil {
		return nil, model.NewError(model.CodeInvalidInput, "store.turn_delivery.list", "context is nil")
	}
	if len(states) == 0 {
		return nil, model.NewError(model.CodeInvalidInput, "store.turn_delivery.list", "states are empty")
	}
	if limit <= 0 {
		limit = defaultTurnDeliveryLimit
	}
	if limit > 1000 {
		limit = 1000
	}
	query := turnDeliverySelect + ` WHERE state IN (`
	args := make([]any, 0, len(states)+1)
	for index, state := range states {
		if index > 0 {
			query += ","
		}
		query += "?"
		args = append(args, string(state))
	}
	query += `) ORDER BY created_at ASC, id ASC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, classifyError("store.turn_delivery.list", err)
	}
	defer func() { _ = rows.Close() }()
	deliveries := make([]model.TurnDelivery, 0, limit)
	for rows.Next() {
		delivery, err := scanTurnDelivery(rows)
		if err != nil {
			return nil, classifyError("store.turn_delivery.list", err)
		}
		deliveries = append(deliveries, delivery)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.turn_delivery.list", err)
	}
	return deliveries, nil
}

func applyTurnDeliveryUpdate(d *model.TurnDelivery, update model.TurnDeliveryUpdate, now time.Time) {
	if update.OutboxID != "" {
		d.OutboxID = update.OutboxID
	}
	if update.TerminalStatus != "" {
		d.TerminalStatus = update.TerminalStatus
	}
	if update.ResultMessageIDs != nil {
		d.ResultMessageIDs = append([]string(nil), update.ResultMessageIDs...)
	}
	if update.ErrorCode != "" {
		d.ErrorCode = update.ErrorCode
	}
	if update.ErrorSummary != "" {
		d.ErrorSummary = truncate(update.ErrorSummary, 500)
	}
	if update.LeaseOwner != "" {
		d.LeaseOwner = update.LeaseOwner
	}
	if update.LeaseUntil != nil {
		d.LeaseUntil = update.LeaseUntil
	} else if update.LeaseOwner != "" {
		d.LeaseUntil = nil
	}
	if update.IncrementAttempt {
		d.Attempts++
	}
}

const turnDeliverySelect = `SELECT id, queue_message_id, session_key, conversation_id, outbox_id, target, state,
	terminal_status, result_message_ids, error_code, error_summary, attempts,
	lease_owner, lease_until, created_at, updated_at, dispatched_at, result_at,
	outbox_at, delivered_at FROM turn_deliveries`

type turnDeliveryScanner interface {
	Scan(dest ...any) error
}

func scanTurnDelivery(scanner turnDeliveryScanner) (model.TurnDelivery, error) {
	var out model.TurnDelivery
	var targetRaw, idsRaw, state string
	var leaseUntil, dispatchedAt, resultAt, outboxAt, deliveredAt sql.NullInt64
	var createdAt, updatedAt int64
	if err := scanner.Scan(&out.ID, &out.QueueMessageID, &out.SessionKey, &out.ConversationID,
		&out.OutboxID, &targetRaw, &state, &out.TerminalStatus, &idsRaw, &out.ErrorCode, &out.ErrorSummary,
		&out.Attempts, &out.LeaseOwner, &leaseUntil, &createdAt, &updatedAt,
		&dispatchedAt, &resultAt, &outboxAt, &deliveredAt); err != nil {
		return model.TurnDelivery{}, err
	}
	if err := json.Unmarshal([]byte(targetRaw), &out.Target); err != nil {
		return model.TurnDelivery{}, model.WrapError(model.CodeStore, "store.turn_delivery.scan", err)
	}
	if err := json.Unmarshal([]byte(idsRaw), &out.ResultMessageIDs); err != nil {
		return model.TurnDelivery{}, model.WrapError(model.CodeStore, "store.turn_delivery.scan", err)
	}
	out.State = model.TurnDeliveryState(state)
	out.CreatedAt = time.Unix(createdAt, 0).UTC()
	out.UpdatedAt = time.Unix(updatedAt, 0).UTC()
	out.LeaseUntil = nullableTime(leaseUntil)
	out.DispatchedAt = nullableTime(dispatchedAt)
	out.ResultAt = nullableTime(resultAt)
	out.OutboxAt = nullableTime(outboxAt)
	out.DeliveredAt = nullableTime(deliveredAt)
	return out, nil
}

func nullableUnix(value *time.Time) any {
	if value == nil || value.IsZero() {
		return nil
	}
	return value.UTC().Unix()
}

func nullableTime(value sql.NullInt64) *time.Time {
	if !value.Valid {
		return nil
	}
	t := time.Unix(value.Int64, 0).UTC()
	return &t
}

func isUniqueConstraint(err error) bool {
	if err == nil {
		return false
	}
	text := err.Error()
	return containsAny(text, "UNIQUE constraint failed", "constraint failed: UNIQUE")
}

func containsAny(text string, needles ...string) bool {
	for _, needle := range needles {
		if len(needle) > 0 && len(text) >= len(needle) {
			for i := 0; i+len(needle) <= len(text); i++ {
				if text[i:i+len(needle)] == needle {
					return true
				}
			}
		}
	}
	return false
}

// AppendMessageAndCompleteTurnDelivery appends a final assistant message and
// records its delivery result in one write transaction. If no delivery exists
// for the queue message (local CLI/Web/ACP/chat turns), it behaves like
// AppendMessage.
func (s *Store) AppendMessageAndCompleteTurnDelivery(ctx context.Context, sessionID string,
	message model.Message, queueMessageID, terminalStatus, errorCode, errorSummary string,
) (model.Message, error) {
	if strings.TrimSpace(sessionID) == "" {
		return model.Message{}, model.NewError(model.CodeInvalidInput,
			"store.append_final_message", "session id is empty")
	}
	if strings.TrimSpace(string(message.Role)) == "" {
		return model.Message{}, model.NewError(model.CodeInvalidInput,
			"store.append_final_message", "message role is empty")
	}
	now := time.Now().UTC()
	prepared, err := prepareMessage(message, now)
	if err != nil {
		return model.Message{}, err
	}
	var stored model.Message
	err = s.withWriteTx(ctx, "store.append_final_message", func(ctx context.Context, tx *sql.Tx) error {
		inserted, err := appendPreparedMessagesTx(ctx, tx, "store.append_final_message", sessionID,
			[]preparedMessage{prepared}, len(prepared.message.ToolCalls), prepared.message.CreatedAt.Unix())
		if err != nil {
			return err
		}
		stored = inserted[0]
		if strings.TrimSpace(queueMessageID) == "" {
			return nil
		}
		return completeTurnDeliveryTx(ctx, tx, queueMessageID, sessionID,
			[]string{stored.ID}, terminalStatus, errorCode, errorSummary, now)
	})
	if err != nil {
		return model.Message{}, err
	}
	return stored, nil
}

// CompleteTurnDelivery records a terminal turn result when the turn did not
// produce a final message (for example a canceled or failed turn). A missing
// delivery is a no-op so local turns need no database row.
func (s *Store) CompleteTurnDelivery(ctx context.Context, queueMessageID,
	terminalStatus, errorCode, errorSummary string,
) error {
	if strings.TrimSpace(queueMessageID) == "" {
		return nil
	}
	now := time.Now().UTC()
	return s.withWriteTx(ctx, "store.complete_turn_delivery", func(ctx context.Context, tx *sql.Tx) error {
		return completeTurnDeliveryTx(ctx, tx, queueMessageID, "", nil,
			terminalStatus, errorCode, errorSummary, now)
	})
}

func completeTurnDeliveryTx(ctx context.Context, tx *sql.Tx, queueMessageID, sessionID string,
	messageIDs []string, terminalStatus, errorCode, errorSummary string, now time.Time,
) error {
	row := tx.QueryRowContext(ctx, turnDeliverySelect+` WHERE queue_message_id = ?`, queueMessageID)
	delivery, err := scanTurnDelivery(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return classifyError("store.turn_delivery.complete", err)
	}
	if delivery.State == model.TurnDeliveryResultReady ||
		delivery.State == model.TurnDeliveryOutboxQueued ||
		delivery.State == model.TurnDeliveryDelivered ||
		delivery.State == model.TurnDeliveryFailed ||
		delivery.State == model.TurnDeliveryCanceled {
		return nil
	}
	_ = sessionID
	delivery.State = model.TurnDeliveryResultReady
	delivery.TerminalStatus = terminalStatus
	if messageIDs != nil {
		delivery.ResultMessageIDs = append([]string(nil), messageIDs...)
	}
	delivery.ErrorCode = errorCode
	if errorSummary != "" {
		delivery.ErrorSummary = truncate(errorSummary, 500)
	}
	delivery.UpdatedAt = now
	if delivery.DispatchedAt == nil {
		ts := now
		delivery.DispatchedAt = &ts
	}
	ts := now
	delivery.ResultAt = &ts
	ids, err := delivery.MarshalResultMessageIDs()
	if err != nil {
		return err
	}
	target, err := delivery.MarshalTarget()
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `
		UPDATE turn_deliveries SET
			conversation_id = ?, target = ?, state = ?, terminal_status = ?,
			result_message_ids = ?, error_code = ?, error_summary = ?, updated_at = ?,
			dispatched_at = ?, result_at = ?
		WHERE id = ? AND state = ?`,
		delivery.ConversationID, target, string(delivery.State), delivery.TerminalStatus,
		ids, delivery.ErrorCode, delivery.ErrorSummary, now.Unix(),
		nullableUnix(delivery.DispatchedAt), nullableUnix(delivery.ResultAt),
		delivery.ID, string(model.TurnDeliveryAccepted))
	if err != nil {
		return classifyError("store.turn_delivery.complete", err)
	}
	affected, _ := result.RowsAffected()
	if affected == 1 {
		return nil
	}
	result, err = tx.ExecContext(ctx, `
		UPDATE turn_deliveries SET
			conversation_id = ?, target = ?, state = ?, terminal_status = ?,
			result_message_ids = ?, error_code = ?, error_summary = ?, updated_at = ?,
			dispatched_at = ?, result_at = ?
		WHERE id = ? AND state = ?`,
		delivery.ConversationID, target, string(delivery.State), delivery.TerminalStatus,
		ids, delivery.ErrorCode, delivery.ErrorSummary, now.Unix(),
		nullableUnix(delivery.DispatchedAt), nullableUnix(delivery.ResultAt),
		delivery.ID, string(model.TurnDeliveryRunning))
	if err != nil {
		return classifyError("store.turn_delivery.complete", err)
	}
	affected, err = result.RowsAffected()
	if err != nil {
		return classifyError("store.turn_delivery.complete", err)
	}
	if affected != 1 {
		return model.NewError(model.CodeConflict, "store.turn_delivery.complete",
			"delivery state changed concurrently")
	}
	return nil
}

// MessagesByID loads messages in the caller-provided order. Delivery workers
// use it to reconstruct the exact final reply after a restart.
func (s *Store) MessagesByID(ctx context.Context, ids []string) ([]model.Message, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	query := `SELECT id, role, content, tool_call_id, tool_calls, tool_name,
		reasoning, extras, token_count, finish_reason, created_at
		FROM messages WHERE id IN (`
	args := make([]any, 0, len(ids))
	for index, raw := range ids {
		id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil {
			return nil, model.NewError(model.CodeInvalidInput, "store.messages_by_id", "invalid message id")
		}
		if index > 0 {
			query += ","
		}
		query += "?"
		args = append(args, id)
	}
	query += ")"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, classifyError("store.messages_by_id", err)
	}
	defer func() { _ = rows.Close() }()
	found := make(map[string]model.Message, len(ids))
	for rows.Next() {
		message, err := scanMessage(rows)
		if err != nil {
			return nil, classifyError("store.messages_by_id", err)
		}
		found[message.ID] = message
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.messages_by_id", err)
	}
	out := make([]model.Message, 0, len(ids))
	for _, raw := range ids {
		if message, ok := found[strings.TrimSpace(raw)]; ok {
			out = append(out, message)
		}
	}
	return out, nil
}

// RecoverTurnDeliveries reconciles non-terminal deliveries after a restart.
// Queued messages remain recoverable; interrupted/canceled/failed queue rows
// and orphan deliveries are marked terminal so the gateway worker cannot spin.
func (s *Store) RecoverTurnDeliveries(ctx context.Context, now time.Time) (int, error) {
	now = normalizeNow(now)
	affected := 0
	err := s.withWriteTx(ctx, "store.turn_delivery.recover", func(ctx context.Context, tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT d.id, d.state, d.queue_message_id, q.state, q.error_code, q.error_summary
			FROM turn_deliveries d
			LEFT JOIN session_queue q ON q.id = d.queue_message_id
			WHERE d.state IN (?, ?)`, string(model.TurnDeliveryAccepted), string(model.TurnDeliveryRunning))
		if err != nil {
			return classifyError("store.turn_delivery.recover", err)
		}
		type candidate struct {
			id, state, queueID string
			queueState         sql.NullString
			errorCode          sql.NullString
			errorSummary       sql.NullString
		}
		var candidates []candidate
		for rows.Next() {
			var item candidate
			if err := rows.Scan(&item.id, &item.state, &item.queueID,
				&item.queueState, &item.errorCode, &item.errorSummary); err != nil {
				_ = rows.Close()
				return classifyError("store.turn_delivery.recover", err)
			}
			candidates = append(candidates, item)
		}
		if err := rows.Close(); err != nil {
			return classifyError("store.turn_delivery.recover", err)
		}
		for _, item := range candidates {
			target := model.TurnDeliveryFailed
			code := "recovery"
			summary := "delivery queue state was lost"
			if !item.queueState.Valid {
				code = "queue_missing"
			} else {
				switch model.SessionQueueState(item.queueState.String) {
				case model.SessionQueueQueued, model.SessionQueueDispatched:
					continue
				case model.SessionQueueCanceled:
					target = model.TurnDeliveryCanceled
					code = "queue_canceled"
					summary = "session queue message was canceled"
				case model.SessionQueueInterrupted:
					target = model.TurnDeliveryFailed
					code = "queue_interrupted"
					summary = "session queue message was interrupted by restart"
				case model.SessionQueueFailed:
					target = model.TurnDeliveryFailed
					code = "queue_failed"
					if item.errorCode.Valid && item.errorCode.String != "" {
						code = item.errorCode.String
					}
					if item.errorSummary.Valid && item.errorSummary.String != "" {
						summary = item.errorSummary.String
					}
				case model.SessionQueueCompleted:
					target = model.TurnDeliveryFailed
					code = "result_missing"
					summary = "queue completed without a recorded turn delivery result"
				}
			}
			terminalStatus := string(target)
			_, err := tx.ExecContext(ctx, `
				UPDATE turn_deliveries
				SET state = ?, terminal_status = ?, error_code = ?, error_summary = ?,
				    updated_at = ?, result_at = COALESCE(result_at, ?)
				WHERE id = ? AND state = ?`,
				string(target), terminalStatus, code, truncate(summary, 500),
				now.Unix(), now.Unix(), item.id, item.state)
			if err != nil {
				return classifyError("store.turn_delivery.recover", err)
			}
			affected++
		}
		return nil
	})
	return affected, err
}

// ClaimTurnDeliveries leases ready deliveries to one worker. Entries whose lease
// expired are reclaimable, so a crash during outbox enqueue is recoverable.
func (s *Store) ClaimTurnDeliveries(ctx context.Context, owner string, now time.Time,
	lease time.Duration, limit int,
) ([]model.TurnDelivery, error) {
	if ctx == nil {
		return nil, model.NewError(model.CodeInvalidInput, "store.turn_delivery.claim", "context is nil")
	}
	if owner == "" || lease <= 0 {
		return nil, model.NewError(model.CodeInvalidInput, "store.turn_delivery.claim", "owner and lease are required")
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	now = normalizeNow(now)
	var claimed []model.TurnDelivery
	err := s.withWriteTx(ctx, "store.turn_delivery.claim", func(ctx context.Context, tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, turnDeliverySelect+`
			WHERE state = ? AND (lease_until IS NULL OR lease_until <= ?)
			ORDER BY created_at ASC, id ASC LIMIT ?`,
			string(model.TurnDeliveryResultReady), now.Unix(), limit)
		if err != nil {
			return classifyError("store.turn_delivery.claim", err)
		}
		for rows.Next() {
			delivery, err := scanTurnDelivery(rows)
			if err != nil {
				_ = rows.Close()
				return classifyError("store.turn_delivery.claim", err)
			}
			claimed = append(claimed, delivery)
		}
		if err := rows.Close(); err != nil {
			return classifyError("store.turn_delivery.claim", err)
		}
		until := now.Add(lease)
		for i := range claimed {
			if _, err := tx.ExecContext(ctx, `
				UPDATE turn_deliveries SET lease_owner = ?, lease_until = ?, updated_at = ?
				WHERE id = ? AND state = ? AND (lease_until IS NULL OR lease_until <= ?)`,
				owner, until.Unix(), now.Unix(), claimed[i].ID,
				string(model.TurnDeliveryResultReady), now.Unix()); err != nil {
				return classifyError("store.turn_delivery.claim", err)
			}
			claimed[i].LeaseOwner = owner
			claimed[i].LeaseUntil = &until
		}
		return nil
	})
	return claimed, err
}
