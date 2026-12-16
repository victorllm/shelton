package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"shelton/internal/model"
)

const gatewayOutboxColumns = `
	id, idempotency_key, delivery_id, event_id, channel, account_id, peer_id, thread_id,
	binding_id, session_key, payload, status, priority, lease_owner, lease_until,
	attempts, max_attempts, next_attempt_at, receipt, error_code, error_summary,
	created_at, updated_at, sent_at`

// defaultGatewayOutboxCapacity mirrors the inbox bound from design.md §26.18.4.
// It counts non-terminal rows only, so retained terminal history cannot block
// new deliveries.
const defaultGatewayOutboxCapacity = 10_000

// CreateGatewayOutbox persists one outbound delivery. The idempotency key is
// unique: replaying the same logical message returns the canonical row with
// duplicate=true and never creates a second sendable entry.
func (s *Store) CreateGatewayOutbox(ctx context.Context, outbox model.GatewayOutbox, capacity int) (model.GatewayOutbox, bool, error) {
	const op = "store.create_gateway_outbox"
	if outbox.Status != model.GatewayOutboxPending {
		return model.GatewayOutbox{}, false, model.NewError(model.CodeInvalidInput, op,
			"new outbox rows must start in the pending state")
	}
	if err := outbox.Validate(); err != nil {
		return model.GatewayOutbox{}, false, err
	}
	if capacity <= 0 {
		capacity = defaultGatewayOutboxCapacity
	}

	var (
		stored    model.GatewayOutbox
		duplicate bool
	)
	err := s.withWriteTx(ctx, op, func(ctx context.Context, tx *sql.Tx) error {
		existing, err := gatewayOutboxByIdempotencyKey(ctx, tx, outbox.IdempotencyKey)
		if err == nil {
			stored = existing
			duplicate = true
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return classifyError(op, err)
		}
		depth, err := gatewayOutboxDepthTx(ctx, tx)
		if err != nil {
			return classifyError(op, err)
		}
		if depth >= int64(capacity) {
			return model.NewError(model.CodeQueueFull, op,
				"gateway outbox capacity reached")
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO gateway_outbox
				(id, idempotency_key, delivery_id, event_id, channel, account_id, peer_id,
				 thread_id, binding_id, session_key, payload, status, priority,
				 lease_owner, lease_until, attempts, max_attempts, next_attempt_at,
				 receipt, error_code, error_summary, created_at, updated_at, sent_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			outbox.ID, outbox.IdempotencyKey, outbox.DeliveryID, outbox.EventID, outbox.Channel,
			outbox.AccountID, outbox.PeerID, outbox.ThreadID, outbox.BindingID,
			outbox.SessionKey, string(outbox.Payload), outbox.Status,
			outbox.Priority, outbox.LeaseOwner, unixOrZero(outbox.LeaseUntil),
			outbox.Attempts, outbox.MaxAttempts, unixOrZero(outbox.NextAttemptAt),
			string(outbox.Receipt), outbox.ErrorCode, outbox.ErrorSummary,
			outbox.CreatedAt.Unix(), outbox.UpdatedAt.Unix(),
			unixOrZero(outbox.SentAt),
		); err != nil {
			return classifyError(op, err)
		}
		stored = outbox
		return recordGatewayOutboxEvent(ctx, tx, "gateway.delivery.pending", outbox, outbox.UpdatedAt)
	})
	if err != nil {
		return model.GatewayOutbox{}, false, err
	}
	return stored, duplicate, nil
}

// GatewayOutbox loads one outbox row by canonical id.
func (s *Store) GatewayOutbox(ctx context.Context, id string) (model.GatewayOutbox, error) {
	const op = "store.gateway_outbox"
	row := s.db.QueryRowContext(ctx,
		`SELECT `+gatewayOutboxColumns+` FROM gateway_outbox WHERE id = ?`, id)
	outbox, err := scanGatewayOutbox(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.GatewayOutbox{}, notFound(op, "outbox", id)
	}
	if err != nil {
		return model.GatewayOutbox{}, classifyError(op, err)
	}
	return outbox, nil
}

// GatewayOutboxByIdempotencyKey loads the canonical row for a dedupe key.
func (s *Store) GatewayOutboxByIdempotencyKey(ctx context.Context, key string) (model.GatewayOutbox, error) {
	const op = "store.gateway_outbox_by_idempotency_key"
	row := s.db.QueryRowContext(ctx,
		`SELECT `+gatewayOutboxColumns+` FROM gateway_outbox WHERE idempotency_key = ?`, key)
	outbox, err := scanGatewayOutbox(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.GatewayOutbox{}, notFound(op, "outbox", key)
	}
	if err != nil {
		return model.GatewayOutbox{}, classifyError(op, err)
	}
	return outbox, nil
}

// GatewayOutboxUnknown lists outbound deliveries whose send outcome is
// ambiguous, oldest first. Only ordinary message deliveries are eligible for an
// at-least-once replay; every other kind is left for an explicit decision.
func (s *Store) GatewayOutboxUnknown(ctx context.Context, limit int) ([]model.GatewayOutbox, error) {
	const op = "store.gateway_outbox_unknown"
	limit = clampGatewayListLimit(limit)
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+gatewayOutboxColumns+`
		 FROM gateway_outbox
		 WHERE status = ?
		 ORDER BY created_at ASC, id ASC
		 LIMIT ?`,
		model.GatewayOutboxUnknown, limit)
	if err != nil {
		return nil, classifyError(op, err)
	}
	defer func() { _ = rows.Close() }()
	var items []model.GatewayOutbox
	for rows.Next() {
		item, err := scanGatewayOutbox(rows)
		if err != nil {
			return nil, classifyError(op, err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError(op, err)
	}
	return items, nil
}

// PruneGatewayOutbox removes retained terminal rows. Successful sends use
// sentBefore (7 days by default); failed, dead, unknown and cancelled rows use
// terminalBefore (30 days by default). Cleanup runs in bounded batches.
func (s *Store) PruneGatewayOutbox(ctx context.Context, sentBefore, terminalBefore time.Time) (int64, error) {
	const op = "store.prune_gateway_outbox"
	if sentBefore.IsZero() && terminalBefore.IsZero() {
		return 0, model.NewError(model.CodeInvalidInput, op,
			"prune requires a sent or terminal cutoff")
	}
	var total int64
	if !sentBefore.IsZero() {
		deleted, err := s.pruneGatewayOutboxStatuses(ctx, op,
			[]string{model.GatewayOutboxSent}, sentBefore)
		if err != nil {
			return total, err
		}
		total += deleted
	}
	if !terminalBefore.IsZero() {
		deleted, err := s.pruneGatewayOutboxStatuses(ctx, op, []string{
			model.GatewayOutboxFailed, model.GatewayOutboxDead,
			model.GatewayOutboxUnknown, model.GatewayOutboxCancelled,
		}, terminalBefore)
		if err != nil {
			return total, err
		}
		total += deleted
	}
	return total, nil
}

func (s *Store) pruneGatewayOutboxStatuses(ctx context.Context, op string, statuses []string, before time.Time) (int64, error) {
	var total int64
	for batch := 0; batch < gatewayPruneMaxBatches; batch++ {
		deleted, err := s.deleteGatewayOutboxBatch(ctx, op, statuses, before, gatewayPruneBatch)
		if err != nil {
			return total, err
		}
		total += deleted
		if deleted < gatewayPruneBatch {
			break
		}
	}
	return total, nil
}

func (s *Store) deleteGatewayOutboxBatch(ctx context.Context, op string, statuses []string, before time.Time, limit int) (int64, error) {
	if len(statuses) == 0 || limit <= 0 {
		return 0, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(statuses)), ",")
	var deleted int64
	err := s.withWriteTx(ctx, op, func(ctx context.Context, tx *sql.Tx) error {
		args := make([]any, 0, len(statuses)+2)
		for _, status := range statuses {
			args = append(args, status)
		}
		args = append(args, before.UTC().Unix(), limit)
		result, err := tx.ExecContext(ctx, `
			DELETE FROM gateway_outbox WHERE id IN (
				SELECT id FROM gateway_outbox
				WHERE status IN (`+placeholders+`) AND updated_at < ?
				ORDER BY created_at ASC, id ASC
				LIMIT ?)`, args...)
		if err != nil {
			return classifyError(op, err)
		}
		deleted, err = result.RowsAffected()
		if err != nil {
			return classifyError(op, err)
		}
		return nil
	})
	return deleted, err
}

// GatewayOutboxDepth counts rows that can still be dispatched or reconciled.
// Terminal rows are excluded so retention cannot exhaust capacity.
func (s *Store) GatewayOutboxDepth(ctx context.Context) (int64, error) {
	const op = "store.gateway_outbox_depth"
	var depth int64
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM gateway_outbox
		WHERE status NOT IN (?, ?, ?, ?)`,
		model.GatewayOutboxSent, model.GatewayOutboxFailed,
		model.GatewayOutboxDead, model.GatewayOutboxCancelled,
	).Scan(&depth); err != nil {
		return 0, classifyError(op, err)
	}
	return depth, nil
}

// GatewayOutboxCounts reports the row count per status, including zeroes so
// dead-letter and unknown backlogs are always observable.
func (s *Store) GatewayOutboxCounts(ctx context.Context) (map[string]int64, error) {
	const op = "store.gateway_outbox_counts"
	rows, err := s.db.QueryContext(ctx,
		`SELECT status, COUNT(*) FROM gateway_outbox GROUP BY status`)
	if err != nil {
		return nil, classifyError(op, err)
	}
	defer func() { _ = rows.Close() }()
	counts := map[string]int64{
		model.GatewayOutboxPending:   0,
		model.GatewayOutboxSending:   0,
		model.GatewayOutboxRetryWait: 0,
		model.GatewayOutboxSent:      0,
		model.GatewayOutboxFailed:    0,
		model.GatewayOutboxDead:      0,
		model.GatewayOutboxCancelled: 0,
		model.GatewayOutboxUnknown:   0,
	}
	for rows.Next() {
		var (
			status string
			count  int64
		)
		if err := rows.Scan(&status, &count); err != nil {
			return nil, classifyError(op, err)
		}
		counts[status] = count
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError(op, err)
	}
	return counts, nil
}

// GatewayOutboxStats reports status counts, the non-terminal depth and the age
// of the oldest sendable row. Unknown rows are counted but excluded from
// OldestPending: they wait for reconciliation, not for the worker.
func (s *Store) GatewayOutboxStats(ctx context.Context) (model.GatewayQueueStats, error) {
	const op = "store.gateway_outbox_stats"
	counts, err := s.GatewayOutboxCounts(ctx)
	if err != nil {
		return model.GatewayQueueStats{}, err
	}
	var depth int64
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM gateway_outbox
		WHERE status NOT IN (?, ?, ?, ?)`,
		model.GatewayOutboxSent, model.GatewayOutboxFailed,
		model.GatewayOutboxDead, model.GatewayOutboxCancelled,
	).Scan(&depth); err != nil {
		return model.GatewayQueueStats{}, classifyError(op, err)
	}
	stats := model.GatewayQueueStats{Counts: counts, Depth: depth}

	var oldest sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `
		SELECT MIN(created_at) FROM gateway_outbox
		WHERE status IN (?, ?, ?)`,
		model.GatewayOutboxPending, model.GatewayOutboxSending,
		model.GatewayOutboxRetryWait,
	).Scan(&oldest); err != nil {
		return model.GatewayQueueStats{}, classifyError(op, err)
	}
	if oldest.Valid {
		value := time.Unix(oldest.Int64, 0).UTC()
		stats.OldestPending = &value
	}
	return stats, nil
}

// ClaimGatewayOutbox promotes due retry_wait rows back to pending, then leases
// the oldest highest-priority pending row and moves it to sending. It returns
// ok=false with no error when no row is ready.
func (s *Store) ClaimGatewayOutbox(ctx context.Context, owner string, now time.Time, lease time.Duration) (model.GatewayOutbox, bool, error) {
	const op = "store.claim_gateway_outbox"
	if !validGatewayLeaseOwner(owner) {
		return model.GatewayOutbox{}, false, model.NewError(model.CodeInvalidInput, op,
			"lease owner is invalid")
	}
	if lease <= 0 {
		lease = 60 * time.Second
	}
	now = normalizeNow(now)
	leaseUntil := now.Add(lease)

	var (
		claimed model.GatewayOutbox
		ok      bool
	)
	err := s.withWriteTx(ctx, op, func(ctx context.Context, tx *sql.Tx) error {
		// retry_wait -> pending is the only documented edge back into the send
		// loop. Promotion keeps the last error so operators can see why the row
		// waited.
		if _, err := tx.ExecContext(ctx, `
			UPDATE gateway_outbox
			SET status = ?, updated_at = ?
			WHERE status = ? AND next_attempt_at > 0 AND next_attempt_at <= ?`,
			model.GatewayOutboxPending, now.Unix(),
			model.GatewayOutboxRetryWait, now.Unix(),
		); err != nil {
			return classifyError(op, err)
		}
		row := tx.QueryRowContext(ctx,
			`SELECT `+gatewayOutboxColumns+`
			 FROM gateway_outbox
			 WHERE status = ?
			 ORDER BY priority DESC, created_at ASC, id ASC
			 LIMIT 1`,
			model.GatewayOutboxPending)
		outbox, err := scanGatewayOutbox(row)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return classifyError(op, err)
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE gateway_outbox
			SET status = ?, lease_owner = ?, lease_until = ?, attempts = attempts + 1,
				updated_at = ?
			WHERE id = ? AND status = ?`,
			model.GatewayOutboxSending, owner, leaseUntil.Unix(), now.Unix(),
			outbox.ID, model.GatewayOutboxPending,
		)
		if err != nil {
			return classifyError(op, err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return classifyError(op, err)
		}
		if affected != 1 {
			return model.NewError(model.CodeInvalidTransition, op,
				"outbox row was claimed concurrently")
		}
		outbox.Status = model.GatewayOutboxSending
		outbox.LeaseOwner = owner
		outbox.LeaseUntil = leaseUntil
		outbox.Attempts++
		outbox.UpdatedAt = now
		outbox.NextAttemptAt = time.Time{}
		claimed = outbox
		ok = true
		return recordGatewayOutboxEvent(ctx, tx, "gateway.delivery.sending", outbox, now)
	})
	if err != nil {
		return model.GatewayOutbox{}, false, err
	}
	return claimed, ok, nil
}

// RenewGatewayOutboxLease extends a live sending lease. A missing owner or a
// row that moved to unknown/terminal reports model.CodeLeaseLost so the worker
// stops before performing further effects.
func (s *Store) RenewGatewayOutboxLease(ctx context.Context, id, owner string, now time.Time, lease time.Duration) error {
	const op = "store.renew_gateway_outbox_lease"
	if id == "" || !validGatewayLeaseOwner(owner) {
		return model.NewError(model.CodeInvalidInput, op, "outbox id or lease owner is invalid")
	}
	if lease <= 0 {
		lease = 60 * time.Second
	}
	now = normalizeNow(now)
	return s.withWriteTx(ctx, op, func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE gateway_outbox
			SET lease_until = ?, updated_at = ?
			WHERE id = ? AND lease_owner = ? AND status = ?`,
			now.Add(lease).Unix(), now.Unix(), id, owner,
			model.GatewayOutboxSending,
		)
		if err != nil {
			return classifyError(op, err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return classifyError(op, err)
		}
		if affected == 1 {
			return nil
		}
		var exists int
		err = tx.QueryRowContext(ctx,
			`SELECT 1 FROM gateway_outbox WHERE id = ?`, id).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return notFound(op, "outbox", id)
		}
		if err != nil {
			return classifyError(op, err)
		}
		return model.NewError(model.CodeLeaseLost, op, "outbox lease is no longer held")
	})
}

// TransitionGatewayOutbox applies one guarded state change. The current status
// must equal transition.From, or already equal transition.To for an idempotent
// repeat. When transition.LeaseOwner is set the row must still be leased to that
// owner, which maps stale workers to model.CodeLeaseLost.
func (s *Store) TransitionGatewayOutbox(ctx context.Context, id string, transition model.GatewayOutboxTransition, now time.Time) (model.GatewayOutbox, error) {
	const op = "store.transition_gateway_outbox"
	if id == "" || !model.GatewayOutboxTransitionAllowed(transition.From, transition.To) {
		return model.GatewayOutbox{}, model.NewError(model.CodeInvalidTransition, op,
			"outbox state transition is not allowed")
	}
	now = normalizeNow(now)

	var stored model.GatewayOutbox
	err := s.withWriteTx(ctx, op, func(ctx context.Context, tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx,
			`SELECT `+gatewayOutboxColumns+` FROM gateway_outbox WHERE id = ?`, id)
		outbox, err := scanGatewayOutbox(row)
		if errors.Is(err, sql.ErrNoRows) {
			return notFound(op, "outbox", id)
		}
		if err != nil {
			return classifyError(op, err)
		}
		if transition.LeaseOwner != "" && outbox.LeaseOwner != transition.LeaseOwner {
			return model.NewError(model.CodeLeaseLost, op,
				"outbox lease owner does not match")
		}
		if outbox.Status == transition.To {
			stored = outbox
			return nil
		}
		if outbox.Status != transition.From {
			return model.NewError(model.CodeInvalidTransition, op,
				fmt.Sprintf("outbox status %q cannot transition from %q", outbox.Status, transition.From))
		}

		next := outbox
		next.Status = transition.To
		next.UpdatedAt = now
		next.LeaseUntil = transition.LeaseUntil
		next.NextAttemptAt = transition.NextAttemptAt
		next.ErrorCode = transition.ErrorCode
		next.ErrorSummary = transition.ErrorSummary
		if transition.Receipt != nil {
			next.Receipt = transition.Receipt
		}
		switch {
		case model.GatewayOutboxTerminal(transition.To):
			next.LeaseOwner = ""
			next.LeaseUntil = time.Time{}
			if transition.To == model.GatewayOutboxSent {
				next.SentAt = now
			}
		case transition.To == model.GatewayOutboxUnknown:
			next.LeaseOwner = ""
			next.LeaseUntil = time.Time{}
		case transition.To == model.GatewayOutboxRetryWait,
			transition.To == model.GatewayOutboxPending:
			next.LeaseOwner = ""
			next.LeaseUntil = time.Time{}
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE gateway_outbox
			SET status = ?, lease_owner = ?, lease_until = ?, next_attempt_at = ?,
				receipt = ?, error_code = ?, error_summary = ?, updated_at = ?,
				sent_at = ?
			WHERE id = ?`,
			next.Status, next.LeaseOwner, unixOrZero(next.LeaseUntil),
			unixOrZero(next.NextAttemptAt), string(next.Receipt),
			next.ErrorCode, next.ErrorSummary, next.UpdatedAt.Unix(),
			unixOrZero(next.SentAt), id,
		); err != nil {
			return classifyError(op, err)
		}
		if err := syncTurnDeliveryOutboxTx(ctx, tx, next.DeliveryID, next, now); err != nil {
			return err
		}
		stored = next
		if eventType := gatewayOutboxEventType(outbox.Status, transition.To); eventType != "" {
			return recordGatewayOutboxEvent(ctx, tx, eventType, next, now)
		}
		return nil
	})
	if err != nil {
		return model.GatewayOutbox{}, err
	}
	return stored, nil
}

// RecoverGatewayOutbox runs at startup. Every sending row belonged to a previous
// process whose send outcome is unknowable, so it becomes unknown and is never
// replayed automatically. Pending and retry_wait rows remain dispatchable.
func (s *Store) RecoverGatewayOutbox(ctx context.Context, now time.Time) (model.GatewayOutboxRecovery, error) {
	const op = "store.recover_gateway_outbox"
	now = normalizeNow(now)
	var recovery model.GatewayOutboxRecovery
	err := s.withWriteTx(ctx, op, func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE gateway_outbox
			SET status = ?, lease_owner = '', lease_until = 0, error_code = ?,
				error_summary = ?, updated_at = ?
			WHERE status = ?`,
			model.GatewayOutboxUnknown, "recovery_unknown",
			"process restarted before the send result was recorded", now.Unix(),
			model.GatewayOutboxSending,
		)
		if err != nil {
			return classifyError(op, err)
		}
		recovery.Unknown, err = result.RowsAffected()
		if err != nil {
			return classifyError(op, err)
		}
		if recovery.Unknown > 0 {
			return recordGatewayOutboxRecoveryEvent(ctx, tx, recovery, now)
		}
		return nil
	})
	if err != nil {
		return model.GatewayOutboxRecovery{}, err
	}
	return recovery, nil
}

// ExpireGatewayOutboxLeases reaps sending leases that passed their deadline
// without renewal. The affected rows become unknown; a late worker then
// receives model.CodeLeaseLost and must stop.
func (s *Store) ExpireGatewayOutboxLeases(ctx context.Context, now time.Time) (int64, error) {
	const op = "store.expire_gateway_outbox_leases"
	now = normalizeNow(now)
	var expired int64
	err := s.withWriteTx(ctx, op, func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE gateway_outbox
			SET status = ?, lease_owner = '', lease_until = 0, error_code = ?,
				error_summary = ?, updated_at = ?
			WHERE status = ? AND lease_until > 0 AND lease_until <= ?`,
			model.GatewayOutboxUnknown, "lease_expired",
			"outbox lease expired before the send result was recorded", now.Unix(),
			model.GatewayOutboxSending, now.Unix(),
		)
		if err != nil {
			return classifyError(op, err)
		}
		expired, err = result.RowsAffected()
		if err != nil {
			return classifyError(op, err)
		}
		if expired > 0 {
			return recordGatewayOutboxRecoveryEvent(ctx, tx,
				model.GatewayOutboxRecovery{Unknown: expired}, now)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return expired, nil
}

func gatewayOutboxByIdempotencyKey(ctx context.Context, tx *sql.Tx, key string) (model.GatewayOutbox, error) {
	row := tx.QueryRowContext(ctx,
		`SELECT `+gatewayOutboxColumns+` FROM gateway_outbox WHERE idempotency_key = ?`, key)
	return scanGatewayOutbox(row)
}

func gatewayOutboxDepthTx(ctx context.Context, tx *sql.Tx) (int64, error) {
	var depth int64
	err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM gateway_outbox
		WHERE status NOT IN (?, ?, ?, ?)`,
		model.GatewayOutboxSent, model.GatewayOutboxFailed,
		model.GatewayOutboxDead, model.GatewayOutboxCancelled,
	).Scan(&depth)
	return depth, err
}

func scanGatewayOutbox(row gatewayRowScanner) (model.GatewayOutbox, error) {
	var (
		outbox        model.GatewayOutbox
		payload       string
		receipt       string
		leaseUntil    int64
		nextAttemptAt int64
		createdAt     int64
		updatedAt     int64
		sentAt        int64
	)
	if err := row.Scan(
		&outbox.ID, &outbox.IdempotencyKey, &outbox.DeliveryID, &outbox.EventID, &outbox.Channel,
		&outbox.AccountID, &outbox.PeerID, &outbox.ThreadID, &outbox.BindingID,
		&outbox.SessionKey, &payload, &outbox.Status, &outbox.Priority,
		&outbox.LeaseOwner, &leaseUntil, &outbox.Attempts, &outbox.MaxAttempts,
		&nextAttemptAt, &receipt, &outbox.ErrorCode, &outbox.ErrorSummary,
		&createdAt, &updatedAt, &sentAt,
	); err != nil {
		return model.GatewayOutbox{}, err
	}
	outbox.Payload = []byte(payload)
	outbox.Receipt = []byte(receipt)
	outbox.LeaseUntil = optionalTimeFromUnix(leaseUntil)
	outbox.NextAttemptAt = optionalTimeFromUnix(nextAttemptAt)
	outbox.CreatedAt = timeFromUnix(createdAt)
	outbox.UpdatedAt = timeFromUnix(updatedAt)
	outbox.SentAt = optionalTimeFromUnix(sentAt)
	return outbox, nil
}

// gatewayOutboxEventType maps a persisted transition to the observable delivery
// event names from design.md §26.14. Failed, dead and unknown stay distinct so
// operators can alert on permanent failures without parsing summaries; the
// sending/cancelled/reconciled names are extensions needed to project the
// remaining state-machine edges.
func gatewayOutboxEventType(from, to string) string {
	if from == model.GatewayOutboxUnknown {
		return "gateway.delivery.reconciled"
	}
	switch to {
	case model.GatewayOutboxSending:
		return "gateway.delivery.sending"
	case model.GatewayOutboxSent:
		return "gateway.delivery.sent"
	case model.GatewayOutboxRetryWait:
		return "gateway.delivery.retry"
	case model.GatewayOutboxFailed:
		return "gateway.delivery.failed"
	case model.GatewayOutboxDead:
		return "gateway.delivery.dead"
	case model.GatewayOutboxUnknown:
		return "gateway.delivery.unknown"
	case model.GatewayOutboxCancelled:
		return "gateway.delivery.cancelled"
	default:
		return ""
	}
}

func recordGatewayOutboxEvent(ctx context.Context, tx *sql.Tx, eventType string, outbox model.GatewayOutbox, now time.Time) error {
	const op = "store.record_gateway_outbox_event"
	summary, err := model.MarshalStable(map[string]string{
		"outbox_id":       outbox.ID,
		"status":          outbox.Status,
		"idempotency_key": outbox.IdempotencyKey,
		"error_code":      outbox.ErrorCode,
	})
	if err != nil {
		return model.WrapError(model.CodeInternal, op, err)
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO gateway_events
			(event_id, type, channel, principal_id, session_key, inbox_id,
			 outbox_id, summary, created_at)
		VALUES (?, ?, ?, '', ?, '', ?, ?, ?)`,
		outbox.EventID, eventType, outbox.Channel, outbox.SessionKey,
		outbox.ID, string(summary), now.Unix(),
	)
	return classifyError(op, err)
}

func recordGatewayOutboxRecoveryEvent(ctx context.Context, tx *sql.Tx, recovery model.GatewayOutboxRecovery, now time.Time) error {
	const op = "store.record_gateway_outbox_recovery_event"
	summary, err := model.MarshalStable(map[string]string{
		"unknown": fmt.Sprintf("%d", recovery.Unknown),
	})
	if err != nil {
		return model.WrapError(model.CodeInternal, op, err)
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO gateway_events
			(event_id, type, channel, principal_id, session_key, inbox_id,
			 outbox_id, summary, created_at)
		VALUES ('', 'gateway.recovery', '', '', '', '', '', ?, ?)`,
		string(summary), now.Unix(),
	)
	return classifyError(op, err)
}

func syncTurnDeliveryOutboxTx(ctx context.Context, tx *sql.Tx, deliveryID string,
	outbox model.GatewayOutbox, now time.Time,
) error {
	if deliveryID == "" {
		return nil
	}
	state, terminal := "", ""
	switch outbox.Status {
	case model.GatewayOutboxSent:
		state, terminal = string(model.TurnDeliveryDelivered), "completed"
	case model.GatewayOutboxFailed, model.GatewayOutboxDead, model.GatewayOutboxCancelled:
		state, terminal = string(model.TurnDeliveryFailed), "failed"
	default:
		return nil
	}
	_, err := tx.ExecContext(ctx, `
		UPDATE turn_deliveries
		SET state = ?, terminal_status = CASE WHEN terminal_status = '' THEN ? ELSE terminal_status END,
		    outbox_id = CASE WHEN outbox_id = '' THEN ? ELSE outbox_id END,
		    error_code = CASE WHEN ? != '' THEN ? ELSE error_code END,
		    error_summary = CASE WHEN ? != '' THEN ? ELSE error_summary END,
		    updated_at = ?, delivered_at = CASE WHEN ? = 'delivered' THEN ? ELSE delivered_at END
		WHERE id = ? AND state IN (?, ?, ?)`,
		string(state), terminal, outbox.ID,
		outbox.ErrorCode, outbox.ErrorCode,
		outbox.ErrorSummary, outbox.ErrorSummary,
		now.Unix(), string(state), now.Unix(),
		deliveryID,
		string(model.TurnDeliveryResultReady), string(model.TurnDeliveryOutboxQueued), string(model.TurnDeliveryDelivered),
	)
	return classifyError("store.sync_turn_delivery_outbox", err)
}

// ReconcileTurnDeliveries repairs outbox_queued deliveries whose linked outbox
// row is already terminal or missing.
func (s *Store) ReconcileTurnDeliveries(ctx context.Context, now time.Time) (int, error) {
	now = normalizeNow(now)
	affected := 0
	err := s.withWriteTx(ctx, "store.reconcile_turn_deliveries", func(ctx context.Context, tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT d.id, d.outbox_id, COALESCE(o.status, '')
			FROM turn_deliveries d
			LEFT JOIN gateway_outbox o ON o.id = d.outbox_id
			WHERE d.state = ?`, string(model.TurnDeliveryOutboxQueued))
		if err != nil {
			return classifyError("store.reconcile_turn_deliveries", err)
		}
		type item struct{ id, outboxID, status string }
		var items []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.id, &it.outboxID, &it.status); err != nil {
				_ = rows.Close()
				return classifyError("store.reconcile_turn_deliveries", err)
			}
			items = append(items, it)
		}
		if err := rows.Close(); err != nil {
			return classifyError("store.reconcile_turn_deliveries", err)
		}
		for _, it := range items {
			state, code, summary := "", "", ""
			switch it.status {
			case model.GatewayOutboxSent:
				state = string(model.TurnDeliveryDelivered)
			case model.GatewayOutboxFailed, model.GatewayOutboxDead, model.GatewayOutboxCancelled:
				state, code, summary = string(model.TurnDeliveryFailed), "outbox_"+it.status, "outbox delivery failed"
			case "":
				state, code, summary = string(model.TurnDeliveryFailed), "outbox_missing", "linked outbox row was not found"
			default:
				continue
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE turn_deliveries SET state = ?, error_code = CASE WHEN ? != '' THEN ? ELSE error_code END,
				    error_summary = CASE WHEN ? != '' THEN ? ELSE error_summary END,
				    updated_at = ?, delivered_at = CASE WHEN ? = 'delivered' THEN ? ELSE delivered_at END
				WHERE id = ?`,
				state, code, code, summary, summary, now.Unix(), state, now.Unix(), it.id); err != nil {
				return classifyError("store.reconcile_turn_deliveries", err)
			}
			affected++
		}
		return nil
	})
	return affected, err
}
