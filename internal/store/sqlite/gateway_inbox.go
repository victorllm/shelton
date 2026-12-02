package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"shelton/internal/model"
)

const gatewayInboxColumns = `
	id, event_id, idempotency_key, direction, kind, channel, principal_id,
	binding_id, session_key, envelope, status, priority, lease_owner, lease_until,
	attempts, max_attempts, error_code, error_summary, received_at, updated_at,
	completed_at`

// defaultGatewayInboxCapacity mirrors design.md §26.18.4. Callers may pass a
// tighter or wider bound; zero selects the documented default.
const defaultGatewayInboxCapacity = 10_000

// CreateGatewayInbox persists one received inbound event. The idempotency key is
// unique: a replayed event returns the canonical row with duplicate=true and
// never creates a second queue entry. Capacity counts every non-terminal row and
// rejects new work with model.CodeQueueFull when the queue is saturated.
func (s *Store) CreateGatewayInbox(ctx context.Context, inbox model.GatewayInbox, capacity int) (model.GatewayInbox, bool, error) {
	const op = "store.create_gateway_inbox"
	if inbox.Status != model.GatewayInboxReceived {
		return model.GatewayInbox{}, false, model.NewError(model.CodeInvalidInput, op,
			"new inbox rows must start in the received state")
	}
	if err := inbox.Validate(); err != nil {
		return model.GatewayInbox{}, false, err
	}
	if capacity <= 0 {
		capacity = defaultGatewayInboxCapacity
	}

	var (
		stored    model.GatewayInbox
		duplicate bool
	)
	err := s.withWriteTx(ctx, op, func(ctx context.Context, tx *sql.Tx) error {
		existing, err := gatewayInboxByIdempotencyKey(ctx, tx, inbox.IdempotencyKey)
		if err == nil {
			stored = existing
			duplicate = true
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return classifyError(op, err)
		}
		depth, err := gatewayInboxDepthTx(ctx, tx)
		if err != nil {
			return classifyError(op, err)
		}
		if depth >= int64(capacity) {
			return model.NewError(model.CodeQueueFull, op,
				"gateway inbox capacity reached")
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO gateway_inbox
				(id, event_id, idempotency_key, direction, kind, channel,
				 principal_id, binding_id, session_key, envelope, status, priority,
				 lease_owner, lease_until, attempts, max_attempts, error_code,
				 error_summary, received_at, updated_at, completed_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			inbox.ID, inbox.EventID, inbox.IdempotencyKey, inbox.Direction,
			inbox.Kind, inbox.Channel, inbox.PrincipalID, inbox.BindingID,
			inbox.SessionKey, string(inbox.Envelope), inbox.Status, inbox.Priority,
			inbox.LeaseOwner, unixOrZero(inbox.LeaseUntil), inbox.Attempts,
			inbox.MaxAttempts, inbox.ErrorCode, inbox.ErrorSummary,
			inbox.ReceivedAt.Unix(), inbox.UpdatedAt.Unix(),
			unixOrZero(inbox.CompletedAt),
		); err != nil {
			return classifyError(op, err)
		}
		stored = inbox
		return recordGatewayInboxEvent(ctx, tx, "gateway.inbound", inbox, inbox.UpdatedAt)
	})
	if err != nil {
		return model.GatewayInbox{}, false, err
	}
	return stored, duplicate, nil
}

// GatewayInbox loads one inbox row by canonical id.
func (s *Store) GatewayInbox(ctx context.Context, id string) (model.GatewayInbox, error) {
	const op = "store.gateway_inbox"
	row := s.db.QueryRowContext(ctx,
		`SELECT `+gatewayInboxColumns+` FROM gateway_inbox WHERE id = ?`, id)
	inbox, err := scanGatewayInbox(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.GatewayInbox{}, notFound(op, "inbox", id)
	}
	if err != nil {
		return model.GatewayInbox{}, classifyError(op, err)
	}
	return inbox, nil
}

// GatewayInboxByIdempotencyKey loads the canonical row for a dedupe key.
func (s *Store) GatewayInboxByIdempotencyKey(ctx context.Context, key string) (model.GatewayInbox, error) {
	const op = "store.gateway_inbox_by_idempotency_key"
	row := s.db.QueryRowContext(ctx,
		`SELECT `+gatewayInboxColumns+` FROM gateway_inbox WHERE idempotency_key = ?`, key)
	inbox, err := scanGatewayInbox(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.GatewayInbox{}, notFound(op, "inbox", key)
	}
	if err != nil {
		return model.GatewayInbox{}, classifyError(op, err)
	}
	return inbox, nil
}

// GatewayInboxUnknown lists rows whose outcome is ambiguous, oldest first. The
// recovery coordinator reconciles them against durable side-effect records; the
// listing itself never changes state.
func (s *Store) GatewayInboxUnknown(ctx context.Context, limit int) ([]model.GatewayInbox, error) {
	const op = "store.gateway_inbox_unknown"
	limit = clampGatewayListLimit(limit)
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+gatewayInboxColumns+`
		 FROM gateway_inbox
		 WHERE status = ?
		 ORDER BY received_at ASC, id ASC
		 LIMIT ?`,
		model.GatewayInboxUnknown, limit)
	if err != nil {
		return nil, classifyError(op, err)
	}
	defer func() { _ = rows.Close() }()
	var items []model.GatewayInbox
	for rows.Next() {
		item, err := scanGatewayInbox(rows)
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

// PruneGatewayInbox removes retained terminal rows. Normal terminal states use
// terminalBefore (7 days by default); ambiguous unknown rows use unknownBefore
// (30 days by default). Cleanup runs in bounded batches and emits no audit
// events of its own.
func (s *Store) PruneGatewayInbox(ctx context.Context, terminalBefore, unknownBefore time.Time) (int64, error) {
	const op = "store.prune_gateway_inbox"
	if terminalBefore.IsZero() && unknownBefore.IsZero() {
		return 0, model.NewError(model.CodeInvalidInput, op,
			"prune requires a terminal or unknown cutoff")
	}
	var total int64
	if !terminalBefore.IsZero() {
		deleted, err := s.pruneGatewayInboxStatuses(ctx, op, []string{
			model.GatewayInboxCompleted, model.GatewayInboxRejected,
			model.GatewayInboxExpired, model.GatewayInboxFailed,
			model.GatewayInboxCancelled,
		}, terminalBefore)
		if err != nil {
			return total, err
		}
		total += deleted
	}
	if !unknownBefore.IsZero() {
		deleted, err := s.pruneGatewayInboxStatuses(ctx, op,
			[]string{model.GatewayInboxUnknown}, unknownBefore)
		if err != nil {
			return total, err
		}
		total += deleted
	}
	return total, nil
}

func (s *Store) pruneGatewayInboxStatuses(ctx context.Context, op string, statuses []string, before time.Time) (int64, error) {
	var total int64
	for batch := 0; batch < gatewayPruneMaxBatches; batch++ {
		deleted, err := s.deleteGatewayInboxBatch(ctx, op, statuses, before, gatewayPruneBatch)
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

func (s *Store) deleteGatewayInboxBatch(ctx context.Context, op string, statuses []string, before time.Time, limit int) (int64, error) {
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
			DELETE FROM gateway_inbox WHERE id IN (
				SELECT id FROM gateway_inbox
				WHERE status IN (`+placeholders+`) AND updated_at < ?
				ORDER BY received_at ASC, id ASC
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

// GatewayInboxDepth counts rows awaiting any kind of processing. Terminal rows
// are excluded so retention cannot exhaust capacity.
func (s *Store) GatewayInboxDepth(ctx context.Context) (int64, error) {
	const op = "store.gateway_inbox_depth"
	var depth int64
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM gateway_inbox
		WHERE status NOT IN (?, ?, ?, ?, ?)`,
		model.GatewayInboxCompleted, model.GatewayInboxRejected,
		model.GatewayInboxExpired, model.GatewayInboxFailed,
		model.GatewayInboxCancelled,
	).Scan(&depth); err != nil {
		return 0, classifyError(op, err)
	}
	return depth, nil
}

// GatewayInboxStats reports status counts, the non-terminal depth and the age of
// the oldest dispatchable row. Unknown rows are counted but excluded from
// OldestPending: they wait for reconciliation, not for a worker.
func (s *Store) GatewayInboxStats(ctx context.Context) (model.GatewayQueueStats, error) {
	const op = "store.gateway_inbox_stats"
	rows, err := s.db.QueryContext(ctx,
		`SELECT status, COUNT(*) FROM gateway_inbox GROUP BY status`)
	if err != nil {
		return model.GatewayQueueStats{}, classifyError(op, err)
	}
	defer func() { _ = rows.Close() }()
	counts := map[string]int64{
		model.GatewayInboxReceived:   0,
		model.GatewayInboxAdmitted:   0,
		model.GatewayInboxQueued:     0,
		model.GatewayInboxDispatched: 0,
		model.GatewayInboxRunning:    0,
		model.GatewayInboxCompleted:  0,
		model.GatewayInboxRejected:   0,
		model.GatewayInboxExpired:    0,
		model.GatewayInboxFailed:     0,
		model.GatewayInboxCancelled:  0,
		model.GatewayInboxUnknown:    0,
	}
	for rows.Next() {
		var (
			status string
			count  int64
		)
		if err := rows.Scan(&status, &count); err != nil {
			return model.GatewayQueueStats{}, classifyError(op, err)
		}
		counts[status] = count
	}
	if err := rows.Err(); err != nil {
		return model.GatewayQueueStats{}, classifyError(op, err)
	}

	var depth int64
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM gateway_inbox
		WHERE status NOT IN (?, ?, ?, ?, ?)`,
		model.GatewayInboxCompleted, model.GatewayInboxRejected,
		model.GatewayInboxExpired, model.GatewayInboxFailed,
		model.GatewayInboxCancelled,
	).Scan(&depth); err != nil {
		return model.GatewayQueueStats{}, classifyError(op, err)
	}
	stats := model.GatewayQueueStats{Counts: counts, Depth: depth}

	// Unknown rows are not dispatchable by a worker, so they never contribute
	// to the backlog age even though they remain part of depth.
	var oldest sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `
		SELECT MIN(received_at) FROM gateway_inbox
		WHERE status IN (?, ?, ?, ?, ?)`,
		model.GatewayInboxReceived, model.GatewayInboxAdmitted,
		model.GatewayInboxQueued, model.GatewayInboxDispatched,
		model.GatewayInboxRunning,
	).Scan(&oldest); err != nil {
		return model.GatewayQueueStats{}, classifyError(op, err)
	}
	if oldest.Valid {
		value := time.Unix(oldest.Int64, 0).UTC()
		stats.OldestPending = &value
	}
	return stats, nil
}

// TransitionGatewayInbox applies one guarded state change. The current status
// must equal transition.From, or already equal transition.To for an idempotent
// repeat. When transition.LeaseOwner is set the row must still be leased to that
// owner, which maps stale workers to model.CodeLeaseLost.
func (s *Store) TransitionGatewayInbox(ctx context.Context, id string, transition model.GatewayInboxTransition, now time.Time) (model.GatewayInbox, error) {
	const op = "store.transition_gateway_inbox"
	if id == "" || !model.GatewayInboxTransitionAllowed(transition.From, transition.To) {
		return model.GatewayInbox{}, model.NewError(model.CodeInvalidTransition, op,
			"inbox state transition is not allowed")
	}
	now = normalizeNow(now)

	var stored model.GatewayInbox
	err := s.withWriteTx(ctx, op, func(ctx context.Context, tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx,
			`SELECT `+gatewayInboxColumns+` FROM gateway_inbox WHERE id = ?`, id)
		inbox, err := scanGatewayInbox(row)
		if errors.Is(err, sql.ErrNoRows) {
			return notFound(op, "inbox", id)
		}
		if err != nil {
			return classifyError(op, err)
		}
		if transition.LeaseOwner != "" && inbox.LeaseOwner != transition.LeaseOwner {
			return model.NewError(model.CodeLeaseLost, op,
				"inbox lease owner does not match")
		}
		if inbox.Status == transition.To {
			stored = inbox
			return nil
		}
		if inbox.Status != transition.From {
			return model.NewError(model.CodeInvalidTransition, op,
				fmt.Sprintf("inbox status %q cannot transition from %q", inbox.Status, transition.From))
		}

		next := inbox
		next.Status = transition.To
		next.UpdatedAt = now
		if transition.LeaseOwner != "" {
			next.LeaseOwner = transition.LeaseOwner
		}
		if !transition.LeaseUntil.IsZero() {
			next.LeaseUntil = transition.LeaseUntil.UTC().Truncate(time.Second)
		}
		if transition.ErrorCode != "" || transition.ErrorSummary != "" {
			next.ErrorCode = transition.ErrorCode
			next.ErrorSummary = transition.ErrorSummary
		}
		switch {
		case model.GatewayInboxTerminal(transition.To):
			next.CompletedAt = now
			next.LeaseOwner = ""
			next.LeaseUntil = time.Time{}
		case transition.To == model.GatewayInboxUnknown:
			next.CompletedAt = time.Time{}
			next.LeaseOwner = ""
			next.LeaseUntil = time.Time{}
		case transition.To == model.GatewayInboxQueued:
			next.LeaseOwner = ""
			next.LeaseUntil = time.Time{}
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE gateway_inbox
			SET status = ?, lease_owner = ?, lease_until = ?, error_code = ?,
				error_summary = ?, updated_at = ?, completed_at = ?
			WHERE id = ?`,
			next.Status, next.LeaseOwner, unixOrZero(next.LeaseUntil),
			next.ErrorCode, next.ErrorSummary, next.UpdatedAt.Unix(),
			unixOrZero(next.CompletedAt), id,
		); err != nil {
			return classifyError(op, err)
		}
		stored = next
		if eventType := gatewayInboxEventType(inbox.Status, transition.To); eventType != "" {
			return recordGatewayInboxEvent(ctx, tx, eventType, next, now)
		}
		return nil
	})
	if err != nil {
		return model.GatewayInbox{}, err
	}
	return stored, nil
}

// ClaimGatewayInbox leases the oldest highest-priority queued row and moves it
// to dispatched. It returns ok=false with no error when the queue is empty.
func (s *Store) ClaimGatewayInbox(ctx context.Context, owner string, now time.Time, lease time.Duration) (model.GatewayInbox, bool, error) {
	const op = "store.claim_gateway_inbox"
	if !validGatewayLeaseOwner(owner) {
		return model.GatewayInbox{}, false, model.NewError(model.CodeInvalidInput, op,
			"lease owner is invalid")
	}
	if lease <= 0 {
		lease = 60 * time.Second
	}
	now = normalizeNow(now)
	leaseUntil := now.Add(lease)

	var (
		claimed model.GatewayInbox
		ok      bool
	)
	err := s.withWriteTx(ctx, op, func(ctx context.Context, tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx,
			`SELECT `+gatewayInboxColumns+`
			 FROM gateway_inbox
			 WHERE status = ?
			 ORDER BY priority DESC, received_at ASC, id ASC
			 LIMIT 1`,
			model.GatewayInboxQueued)
		inbox, err := scanGatewayInbox(row)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return classifyError(op, err)
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE gateway_inbox
			SET status = ?, lease_owner = ?, lease_until = ?, attempts = attempts + 1,
				updated_at = ?
			WHERE id = ? AND status = ?`,
			model.GatewayInboxDispatched, owner, leaseUntil.Unix(), now.Unix(),
			inbox.ID, model.GatewayInboxQueued,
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
				"inbox row was claimed concurrently")
		}
		inbox.Status = model.GatewayInboxDispatched
		inbox.LeaseOwner = owner
		inbox.LeaseUntil = leaseUntil
		inbox.Attempts++
		inbox.UpdatedAt = now
		claimed = inbox
		ok = true
		return recordGatewayInboxEvent(ctx, tx, "gateway.dispatched", inbox, now)
	})
	if err != nil {
		return model.GatewayInbox{}, false, err
	}
	return claimed, ok, nil
}

// RenewGatewayInboxLease extends a live lease. A missing owner or a row that
// moved to unknown/terminal reports model.CodeLeaseLost so the worker stops.
func (s *Store) RenewGatewayInboxLease(ctx context.Context, id, owner string, now time.Time, lease time.Duration) error {
	const op = "store.renew_gateway_inbox_lease"
	if id == "" || !validGatewayLeaseOwner(owner) {
		return model.NewError(model.CodeInvalidInput, op, "inbox id or lease owner is invalid")
	}
	if lease <= 0 {
		lease = 60 * time.Second
	}
	now = normalizeNow(now)
	return s.withWriteTx(ctx, op, func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE gateway_inbox
			SET lease_until = ?, updated_at = ?
			WHERE id = ? AND lease_owner = ? AND status IN (?, ?)`,
			now.Add(lease).Unix(), now.Unix(), id, owner,
			model.GatewayInboxDispatched, model.GatewayInboxRunning,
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
			`SELECT 1 FROM gateway_inbox WHERE id = ?`, id).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return notFound(op, "inbox", id)
		}
		if err != nil {
			return classifyError(op, err)
		}
		return model.NewError(model.CodeLeaseLost, op, "inbox lease is no longer held")
	})
}

// RecoverGatewayInbox runs at startup. Every dispatched/running row belonged to
// the previous process, so it becomes unknown and is never replayed
// automatically. Admitted/queued rows older than queueTimeout expire; received
// rows are left intact for the admission pipeline to resume.
func (s *Store) RecoverGatewayInbox(ctx context.Context, now time.Time, queueTimeout time.Duration) (model.GatewayInboxRecovery, error) {
	const op = "store.recover_gateway_inbox"
	now = normalizeNow(now)
	var recovery model.GatewayInboxRecovery
	err := s.withWriteTx(ctx, op, func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE gateway_inbox
			SET status = ?, lease_owner = '', lease_until = 0, error_code = ?,
				error_summary = ?, updated_at = ?
			WHERE status IN (?, ?)`,
			model.GatewayInboxUnknown, "recovery_unknown",
			"process restarted before the inbox item completed", now.Unix(),
			model.GatewayInboxDispatched, model.GatewayInboxRunning,
		)
		if err != nil {
			return classifyError(op, err)
		}
		recovery.Unknown, err = result.RowsAffected()
		if err != nil {
			return classifyError(op, err)
		}
		if queueTimeout > 0 {
			cutoff := now.Add(-queueTimeout).Unix()
			result, err = tx.ExecContext(ctx, `
				UPDATE gateway_inbox
				SET status = ?, lease_owner = '', lease_until = 0, error_code = ?,
					error_summary = ?, updated_at = ?, completed_at = ?
				WHERE status IN (?, ?) AND updated_at < ?`,
				model.GatewayInboxExpired, "queue_timeout",
				fmt.Sprintf("inbox item queued longer than %s", queueTimeout),
				now.Unix(), now.Unix(), model.GatewayInboxAdmitted,
				model.GatewayInboxQueued, cutoff,
			)
			if err != nil {
				return classifyError(op, err)
			}
			recovery.Expired, err = result.RowsAffected()
			if err != nil {
				return classifyError(op, err)
			}
		}
		if recovery.Unknown > 0 || recovery.Expired > 0 {
			return recordGatewayRecoveryEvent(ctx, tx, recovery, now)
		}
		return nil
	})
	if err != nil {
		return model.GatewayInboxRecovery{}, err
	}
	return recovery, nil
}

// ExpireGatewayInboxLeases reaps live leases that passed their deadline without
// renewal. The affected rows become unknown; a late worker then receives
// model.CodeLeaseLost and must stop.
func (s *Store) ExpireGatewayInboxLeases(ctx context.Context, now time.Time) (int64, error) {
	const op = "store.expire_gateway_inbox_leases"
	now = normalizeNow(now)
	var expired int64
	err := s.withWriteTx(ctx, op, func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE gateway_inbox
			SET status = ?, lease_owner = '', lease_until = 0, error_code = ?,
				error_summary = ?, updated_at = ?
			WHERE status IN (?, ?) AND lease_until > 0 AND lease_until <= ?`,
			model.GatewayInboxUnknown, "lease_expired",
			"inbox lease expired before completion", now.Unix(),
			model.GatewayInboxDispatched, model.GatewayInboxRunning, now.Unix(),
		)
		if err != nil {
			return classifyError(op, err)
		}
		expired, err = result.RowsAffected()
		if err != nil {
			return classifyError(op, err)
		}
		if expired > 0 {
			return recordGatewayRecoveryEvent(ctx, tx,
				model.GatewayInboxRecovery{Unknown: expired}, now)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return expired, nil
}

func gatewayInboxByIdempotencyKey(ctx context.Context, tx *sql.Tx, key string) (model.GatewayInbox, error) {
	row := tx.QueryRowContext(ctx,
		`SELECT `+gatewayInboxColumns+` FROM gateway_inbox WHERE idempotency_key = ?`, key)
	return scanGatewayInbox(row)
}

func gatewayInboxDepthTx(ctx context.Context, tx *sql.Tx) (int64, error) {
	var depth int64
	err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM gateway_inbox
		WHERE status NOT IN (?, ?, ?, ?, ?)`,
		model.GatewayInboxCompleted, model.GatewayInboxRejected,
		model.GatewayInboxExpired, model.GatewayInboxFailed,
		model.GatewayInboxCancelled,
	).Scan(&depth)
	return depth, err
}

func scanGatewayInbox(row gatewayRowScanner) (model.GatewayInbox, error) {
	var (
		inbox       model.GatewayInbox
		envelope    string
		leaseUntil  int64
		receivedAt  int64
		updatedAt   int64
		completedAt int64
	)
	if err := row.Scan(
		&inbox.ID, &inbox.EventID, &inbox.IdempotencyKey, &inbox.Direction,
		&inbox.Kind, &inbox.Channel, &inbox.PrincipalID, &inbox.BindingID,
		&inbox.SessionKey, &envelope, &inbox.Status, &inbox.Priority,
		&inbox.LeaseOwner, &leaseUntil, &inbox.Attempts, &inbox.MaxAttempts,
		&inbox.ErrorCode, &inbox.ErrorSummary, &receivedAt, &updatedAt,
		&completedAt,
	); err != nil {
		return model.GatewayInbox{}, err
	}
	inbox.Envelope = []byte(envelope)
	inbox.LeaseUntil = optionalTimeFromUnix(leaseUntil)
	inbox.ReceivedAt = timeFromUnix(receivedAt)
	inbox.UpdatedAt = timeFromUnix(updatedAt)
	inbox.CompletedAt = optionalTimeFromUnix(completedAt)
	return inbox, nil
}

func gatewayInboxEventType(from, to string) string {
	if from == model.GatewayInboxUnknown {
		// The only allowed exit from unknown is a terminal state reached by an
		// explicit reconciliation.
		return "gateway.reconciled"
	}
	switch to {
	case model.GatewayInboxAdmitted:
		return "gateway.admitted"
	case model.GatewayInboxRejected:
		return "gateway.rejected"
	case model.GatewayInboxDispatched:
		return "gateway.dispatched"
	case model.GatewayInboxFailed, model.GatewayInboxUnknown:
		return "gateway.error"
	default:
		return ""
	}
}

func recordGatewayInboxEvent(ctx context.Context, tx *sql.Tx, eventType string, inbox model.GatewayInbox, now time.Time) error {
	const op = "store.record_gateway_inbox_event"
	summary, err := model.MarshalStable(map[string]string{
		"inbox_id":        inbox.ID,
		"status":          inbox.Status,
		"idempotency_key": inbox.IdempotencyKey,
		"error_code":      inbox.ErrorCode,
	})
	if err != nil {
		return model.WrapError(model.CodeInternal, op, err)
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO gateway_events
			(event_id, type, channel, principal_id, session_key, inbox_id,
			 outbox_id, summary, created_at)
		VALUES (?, ?, ?, ?, ?, ?, '', ?, ?)`,
		inbox.EventID, eventType, inbox.Channel, inbox.PrincipalID,
		inbox.SessionKey, inbox.ID, string(summary), now.Unix(),
	)
	return classifyError(op, err)
}

func recordGatewayRecoveryEvent(ctx context.Context, tx *sql.Tx, recovery model.GatewayInboxRecovery, now time.Time) error {
	const op = "store.record_gateway_recovery_event"
	summary, err := model.MarshalStable(map[string]string{
		"unknown": strconv.FormatInt(recovery.Unknown, 10),
		"expired": strconv.FormatInt(recovery.Expired, 10),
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

func validGatewayLeaseOwner(owner string) bool {
	if len(owner) == 0 || len(owner) > 128 || !utf8.ValidString(owner) {
		return false
	}
	for _, r := range owner {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func normalizeNow(now time.Time) time.Time {
	if now.IsZero() {
		now = time.Now()
	}
	return now.UTC().Truncate(time.Second)
}

func optionalTimeFromUnix(seconds int64) time.Time {
	if seconds <= 0 {
		return time.Time{}
	}
	return timeFromUnix(seconds)
}

func unixOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UTC().Unix()
}
