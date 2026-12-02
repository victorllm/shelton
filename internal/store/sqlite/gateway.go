package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"shelton/internal/model"
)

// gatewayPruneBatch bounds one delete statement during retention cleanup so a
// large backlog cannot hold a write transaction for an unbounded time.
const (
	gatewayPruneBatch      = 1000
	gatewayPruneMaxBatches = 100
)

// clampGatewayListLimit applies the bounded listing default used by recovery
// queries (unknown rows, event pages).
func clampGatewayListLimit(limit int) int {
	if limit <= 0 {
		return 100
	}
	if limit > 1000 {
		return 1000
	}
	return limit
}

const gatewayPrincipalColumns = `
	principal_id, kind, channel, external_id, display_name, trust, scopes,
	status, created_at, last_seen_at`

const gatewayBindingColumns = `
	binding_id, channel, account_id, peer_id, thread_id, principal_id,
	session_key, agent_profile, workspace, binding_mode, status, created_at,
	last_seen_at`

// UpsertGatewayPrincipal inserts or refreshes the lifecycle projection for a
// verified principal. The unique (channel, external_id) identity is canonical:
// a caller-proposed ID is ignored when the identity already exists. Revoked,
// blocked and pending principals cannot be silently reactivated, and an
// identity cannot change kind.
func (s *Store) UpsertGatewayPrincipal(ctx context.Context, principal model.GatewayPrincipal) (model.GatewayPrincipal, error) {
	const op = "store.upsert_gateway_principal"
	if err := principal.Validate(); err != nil {
		return model.GatewayPrincipal{}, err
	}
	now := time.Now().UTC()
	principal.CreatedAt = normalizeTime(principal.CreatedAt, now)
	principal.LastSeenAt = normalizeTime(principal.LastSeenAt, now)
	if principal.LastSeenAt.Before(principal.CreatedAt) {
		principal.LastSeenAt = principal.CreatedAt
	}
	scopes, err := marshalGatewayScopes(principal.Scopes)
	if err != nil {
		return model.GatewayPrincipal{}, err
	}

	var stored model.GatewayPrincipal
	err = s.withWriteTx(ctx, op, func(ctx context.Context, tx *sql.Tx) error {
		existing, err := gatewayPrincipalByIdentity(ctx, tx, principal.Channel, principal.ExternalID)
		if errors.Is(err, sql.ErrNoRows) {
			_, err = tx.ExecContext(ctx, `
				INSERT INTO gateway_principals
					(principal_id, kind, channel, external_id, display_name, trust,
					 scopes, status, created_at, last_seen_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				principal.ID, principal.Kind, principal.Channel, principal.ExternalID,
				principal.DisplayName, principal.Trust, scopes, principal.Status,
				principal.CreatedAt.Unix(), principal.LastSeenAt.Unix(),
			)
			if err != nil {
				return classifyError(op, err)
			}
			stored = principal
			return nil
		}
		if err != nil {
			return classifyError(op, err)
		}
		if existing.Kind != principal.Kind {
			return model.NewError(model.CodeConflict, op,
				"principal identity is already bound to a different kind")
		}
		if principal.Status == model.GatewayPrincipalActive &&
			existing.Status != model.GatewayPrincipalActive {
			return model.NewError(model.CodeForbidden, op,
				fmt.Sprintf("principal in status %q cannot be activated by resolution", existing.Status))
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE gateway_principals
			SET display_name = ?, trust = ?, scopes = ?, status = ?, last_seen_at = ?
			WHERE principal_id = ?`,
			principal.DisplayName, principal.Trust, scopes, principal.Status,
			principal.LastSeenAt.Unix(), existing.ID,
		); err != nil {
			return classifyError(op, err)
		}
		stored = principal
		stored.ID = existing.ID
		stored.CreatedAt = existing.CreatedAt
		return nil
	})
	if err != nil {
		return model.GatewayPrincipal{}, err
	}
	return stored, nil
}

// GatewayPrincipal loads one principal by canonical ID.
func (s *Store) GatewayPrincipal(ctx context.Context, principalID string) (model.GatewayPrincipal, error) {
	const op = "store.gateway_principal"
	row := s.db.QueryRowContext(ctx,
		`SELECT `+gatewayPrincipalColumns+` FROM gateway_principals WHERE principal_id = ?`,
		principalID)
	principal, err := scanGatewayPrincipal(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.GatewayPrincipal{}, notFound(op, "principal", principalID)
	}
	if err != nil {
		return model.GatewayPrincipal{}, classifyError(op, err)
	}
	return principal, nil
}

// GatewayPrincipalByChannelExternalID loads the principal projection for a
// verified channel identity.
func (s *Store) GatewayPrincipalByChannelExternalID(ctx context.Context, channel, externalID string) (model.GatewayPrincipal, error) {
	const op = "store.gateway_principal_by_identity"
	row := s.db.QueryRowContext(ctx,
		`SELECT `+gatewayPrincipalColumns+`
		 FROM gateway_principals WHERE channel = ? AND external_id = ?`,
		channel, externalID)
	principal, err := scanGatewayPrincipal(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.GatewayPrincipal{}, notFound(op, "principal", channel+":"+externalID)
	}
	if err != nil {
		return model.GatewayPrincipal{}, classifyError(op, err)
	}
	return principal, nil
}

// SetGatewayPrincipalStatus changes a principal's lifecycle state.
func (s *Store) SetGatewayPrincipalStatus(ctx context.Context, principalID, status string) error {
	const op = "store.set_gateway_principal_status"
	if principalID == "" || !validGatewayPrincipalStatusValue(status) {
		return model.NewError(model.CodeInvalidInput, op, "principal id or status is invalid")
	}
	return s.withWriteTx(ctx, op, func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx,
			`UPDATE gateway_principals SET status = ? WHERE principal_id = ?`,
			status, principalID)
		if err != nil {
			return classifyError(op, err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return classifyError(op, err)
		}
		if affected == 0 {
			return notFound(op, "principal", principalID)
		}
		return nil
	})
}

// UpsertGatewayBinding inserts or refreshes one route identity. Reassigning a
// route to another principal requires allowReassign; meaningful changes are
// projected into gateway_events in the same transaction. A revoked binding is
// never reactivated without the same explicit authorization.
func (s *Store) UpsertGatewayBinding(ctx context.Context, binding model.GatewayBinding, allowReassign bool) (model.GatewayBinding, error) {
	const op = "store.upsert_gateway_binding"
	if err := binding.Validate(); err != nil {
		return model.GatewayBinding{}, err
	}
	now := time.Now().UTC()
	binding.CreatedAt = normalizeTime(binding.CreatedAt, now)
	binding.LastSeenAt = normalizeTime(binding.LastSeenAt, now)
	if binding.LastSeenAt.Before(binding.CreatedAt) {
		binding.LastSeenAt = binding.CreatedAt
	}

	var stored model.GatewayBinding
	err := s.withWriteTx(ctx, op, func(ctx context.Context, tx *sql.Tx) error {
		existing, err := gatewayBindingByRoute(ctx, tx, binding.Channel, binding.AccountID,
			binding.PeerID, binding.ThreadID)
		if errors.Is(err, sql.ErrNoRows) {
			_, err = tx.ExecContext(ctx, `
				INSERT INTO gateway_bindings
					(binding_id, channel, account_id, peer_id, thread_id,
					 principal_id, session_key, agent_profile, workspace, binding_mode,
					 status, created_at, last_seen_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				binding.ID, binding.Channel, binding.AccountID, binding.PeerID,
				binding.ThreadID, binding.PrincipalID, binding.SessionKey,
				binding.AgentProfile, binding.Workspace, binding.Mode, binding.Status,
				binding.CreatedAt.Unix(), binding.LastSeenAt.Unix(),
			)
			if err != nil {
				return classifyError(op, err)
			}
			stored = binding
			return recordGatewayBindingEvent(ctx, tx, "gateway.binding.created",
				binding, "", now)
		}
		if err != nil {
			return classifyError(op, err)
		}
		crossPrincipal := existing.PrincipalID != binding.PrincipalID
		if (crossPrincipal || existing.Status == model.GatewayBindingRevoked) && !allowReassign {
			return model.NewError(model.CodeForbidden, op,
				"binding route is owned by another principal or has been revoked")
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE gateway_bindings
			SET principal_id = ?, session_key = ?, agent_profile = ?, workspace = ?,
				binding_mode = ?, status = ?, last_seen_at = ?
			WHERE binding_id = ?`,
			binding.PrincipalID, binding.SessionKey, binding.AgentProfile,
			binding.Workspace, binding.Mode, binding.Status,
			binding.LastSeenAt.Unix(), existing.ID,
		); err != nil {
			return classifyError(op, err)
		}
		stored = binding
		stored.ID = existing.ID
		stored.CreatedAt = existing.CreatedAt
		eventType := gatewayBindingEventType(existing, stored)
		if eventType == "" {
			return nil
		}
		previousPrincipal := ""
		if crossPrincipal {
			previousPrincipal = existing.PrincipalID
		}
		return recordGatewayBindingEvent(ctx, tx, eventType, stored, previousPrincipal, now)
	})
	if err != nil {
		return model.GatewayBinding{}, err
	}
	return stored, nil
}

// GatewayBindingByRoute loads a binding by its exact route identity.
func (s *Store) GatewayBindingByRoute(ctx context.Context, channel, accountID, peerID, threadID string) (model.GatewayBinding, error) {
	const op = "store.gateway_binding_by_route"
	row := s.db.QueryRowContext(ctx,
		`SELECT `+gatewayBindingColumns+`
		 FROM gateway_bindings
		 WHERE channel = ? AND account_id = ? AND peer_id = ? AND thread_id = ?`,
		channel, accountID, peerID, threadID)
	binding, err := scanGatewayBinding(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.GatewayBinding{}, notFound(op, "binding", channel+":"+peerID+":"+threadID)
	}
	if err != nil {
		return model.GatewayBinding{}, classifyError(op, err)
	}
	return binding, nil
}

// GatewayBinding loads one binding by its stable id. The control-plane inbox
// handler re-reads the binding before executing a persisted envelope so a
// revoked or reassigned route cannot keep acting on stale authority.
func (s *Store) GatewayBinding(ctx context.Context, bindingID string) (model.GatewayBinding, error) {
	const op = "store.gateway_binding"
	bindingID = strings.TrimSpace(bindingID)
	if bindingID == "" {
		return model.GatewayBinding{}, model.NewError(model.CodeInvalidInput, op, "binding id is empty")
	}
	row := s.db.QueryRowContext(ctx,
		`SELECT `+gatewayBindingColumns+` FROM gateway_bindings WHERE binding_id = ?`,
		bindingID)
	binding, err := scanGatewayBinding(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.GatewayBinding{}, notFound(op, "binding", bindingID)
	}
	if err != nil {
		return model.GatewayBinding{}, classifyError(op, err)
	}
	return binding, nil
}

// RecordGatewayEvent appends one bounded observability projection row. It is
// used for events that do not belong to an inbox/outbox transition, such as
// approval requests and resolutions. The projection is not canonical message
// storage and carries no message body.
func (s *Store) RecordGatewayEvent(ctx context.Context, event model.GatewayEvent) error {
	const op = "store.record_gateway_event"
	event.Type = strings.TrimSpace(event.Type)
	if event.Type == "" || len(event.Type) > 128 {
		return model.NewError(model.CodeInvalidInput, op, "event type is invalid")
	}
	if !strings.HasPrefix(event.Type, "gateway.") {
		return model.NewError(model.CodeInvalidInput, op, "event type must use the gateway namespace")
	}
	if len(event.Summary) > 8192 {
		return model.NewError(model.CodeInvalidInput, op, "event summary is too large")
	}
	if event.CreatedAt.IsZero() {
		event.CreatedAt = time.Now().UTC()
	}
	if _, offset := event.CreatedAt.Zone(); offset != 0 {
		return model.NewError(model.CodeInvalidInput, op, "event time must be UTC")
	}
	return s.withWriteTx(ctx, op, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO gateway_events
				(event_id, type, channel, principal_id, session_key, inbox_id,
				 outbox_id, summary, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			"", event.Type, event.Channel, event.PrincipalID, event.SessionKey,
			event.InboxID, event.OutboxID, event.Summary,
			event.CreatedAt.Truncate(time.Second).Unix(),
		)
		return classifyError(op, err)
	})
}

// ActiveUnifiedGatewayBinding returns the most recently seen active unified
// binding for a principal. Callers must have explicit policy permission before
// reusing its session key.
func (s *Store) ActiveUnifiedGatewayBinding(ctx context.Context, principalID string) (model.GatewayBinding, error) {
	const op = "store.active_unified_gateway_binding"
	row := s.db.QueryRowContext(ctx,
		`SELECT `+gatewayBindingColumns+`
		 FROM gateway_bindings
		 WHERE principal_id = ? AND binding_mode = ? AND status = ?
		 ORDER BY last_seen_at DESC, binding_id ASC LIMIT 1`,
		principalID, model.GatewayBindingUnified, model.GatewayBindingActive)
	binding, err := scanGatewayBinding(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.GatewayBinding{}, notFound(op, "unified binding", principalID)
	}
	if err != nil {
		return model.GatewayBinding{}, classifyError(op, err)
	}
	return binding, nil
}

// SetGatewayBindingStatus changes a binding's lifecycle state.
func (s *Store) SetGatewayBindingStatus(ctx context.Context, bindingID, status string) error {
	const op = "store.set_gateway_binding_status"
	if bindingID == "" || !validGatewayBindingStatusValue(status) {
		return model.NewError(model.CodeInvalidInput, op, "binding id or status is invalid")
	}
	return s.withWriteTx(ctx, op, func(ctx context.Context, tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx,
			`SELECT `+gatewayBindingColumns+` FROM gateway_bindings WHERE binding_id = ?`,
			bindingID)
		binding, err := scanGatewayBinding(row)
		if errors.Is(err, sql.ErrNoRows) {
			return notFound(op, "binding", bindingID)
		}
		if err != nil {
			return classifyError(op, err)
		}
		if binding.Status == status {
			return nil
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE gateway_bindings SET status = ? WHERE binding_id = ?`,
			status, bindingID); err != nil {
			return classifyError(op, err)
		}
		binding.Status = status
		return recordGatewayBindingEvent(ctx, tx, "gateway.binding.updated",
			binding, "", time.Now().UTC())
	})
}

// GatewayEvents returns the bounded observability projection, oldest first.
func (s *Store) GatewayEvents(ctx context.Context, limit int) ([]model.GatewayEvent, error) {
	const op = "store.gateway_events"
	limit = clampGatewayListLimit(limit)
	rows, err := s.db.QueryContext(ctx, `
		SELECT seq, event_id, type, channel, principal_id, session_key,
			inbox_id, outbox_id, summary, created_at
		FROM gateway_events ORDER BY seq ASC LIMIT ?`, limit)
	if err != nil {
		return nil, classifyError(op, err)
	}
	return scanGatewayEvents(op, rows)
}

// GatewayEventsAfter returns retained events with seq strictly greater than
// afterSeq, optionally restricted to one session key, oldest first. Callers use
// it to resume an observation stream from an opaque cursor; it is a bounded
// projection, never the canonical message store.
func (s *Store) GatewayEventsAfter(ctx context.Context, afterSeq int64, sessionKey string, limit int) ([]model.GatewayEvent, error) {
	const op = "store.gateway_events_after"
	if afterSeq < 0 {
		return nil, model.NewError(model.CodeInvalidInput, op,
			"event sequence must be non-negative")
	}
	if limit <= 0 {
		limit = 100
	}
	// EventCursor requests limit+1 for has-more detection; allow that one
	// extra row while keeping the projection bounded.
	if limit > 1001 {
		limit = 1001
	}
	query := `
		SELECT seq, event_id, type, channel, principal_id, session_key,
			inbox_id, outbox_id, summary, created_at
		FROM gateway_events WHERE seq > ?`
	args := []any{afterSeq}
	if key := strings.TrimSpace(sessionKey); key != "" {
		query += ` AND session_key = ?`
		args = append(args, key)
	}
	query += ` ORDER BY seq ASC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, classifyError(op, err)
	}
	return scanGatewayEvents(op, rows)
}

// GatewayEventBounds returns the oldest and newest retained event sequence
// numbers, or zero/zero when the projection is empty.
func (s *Store) GatewayEventBounds(ctx context.Context) (int64, int64, error) {
	const op = "store.gateway_event_bounds"
	var oldest, latest int64
	if err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(MIN(seq), 0), COALESCE(MAX(seq), 0)
		FROM gateway_events`).Scan(&oldest, &latest); err != nil {
		return 0, 0, classifyError(op, err)
	}
	return oldest, latest, nil
}

// PruneGatewayEvents deletes events older than before and then trims the oldest
// rows until at most maxRows remain. Both phases run in bounded batches. A zero
// time skips the age phase; maxRows <= 0 skips the row cap.
func (s *Store) PruneGatewayEvents(ctx context.Context, before time.Time, maxRows int) (int64, error) {
	const op = "store.prune_gateway_events"
	if before.IsZero() && maxRows <= 0 {
		return 0, model.NewError(model.CodeInvalidInput, op,
			"prune requires an age cutoff or a row cap")
	}
	var total int64
	if !before.IsZero() {
		for batch := 0; batch < gatewayPruneMaxBatches; batch++ {
			deleted, err := s.deleteOldestGatewayEvents(ctx, op, before, gatewayPruneBatch)
			if err != nil {
				return total, err
			}
			total += deleted
			if deleted < gatewayPruneBatch {
				break
			}
		}
	}
	if maxRows > 0 {
		var count int64
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM gateway_events`).Scan(&count); err != nil {
			return total, classifyError(op, err)
		}
		excess := count - int64(maxRows)
		for batch := 0; excess > 0 && batch < gatewayPruneMaxBatches; batch++ {
			limit := excess
			if limit > gatewayPruneBatch {
				limit = gatewayPruneBatch
			}
			deleted, err := s.deleteOldestGatewayEvents(ctx, op, time.Time{}, int(limit))
			if err != nil {
				return total, err
			}
			total += deleted
			excess -= deleted
			if deleted == 0 {
				break
			}
		}
	}
	return total, nil
}

func (s *Store) deleteOldestGatewayEvents(ctx context.Context, op string, before time.Time, limit int) (int64, error) {
	if limit <= 0 {
		return 0, nil
	}
	var deleted int64
	err := s.withWriteTx(ctx, op, func(ctx context.Context, tx *sql.Tx) error {
		query := `DELETE FROM gateway_events WHERE seq IN (
			SELECT seq FROM gateway_events`
		args := []any{}
		if !before.IsZero() {
			query += ` WHERE created_at < ?`
			args = append(args, before.UTC().Unix())
		}
		query += ` ORDER BY seq ASC LIMIT ?)`
		args = append(args, limit)
		result, err := tx.ExecContext(ctx, query, args...)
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

func scanGatewayEvents(op string, rows *sql.Rows) ([]model.GatewayEvent, error) {
	defer func() { _ = rows.Close() }()
	var events []model.GatewayEvent
	for rows.Next() {
		var (
			event     model.GatewayEvent
			createdAt int64
		)
		if err := rows.Scan(&event.Seq, &event.EventID, &event.Type, &event.Channel,
			&event.PrincipalID, &event.SessionKey, &event.InboxID, &event.OutboxID,
			&event.Summary, &createdAt); err != nil {
			return nil, classifyError(op, err)
		}
		event.CreatedAt = timeFromUnix(createdAt)
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError(op, err)
	}
	return events, nil
}

func gatewayBindingEventType(previous, current model.GatewayBinding) string {
	switch {
	case previous.PrincipalID != current.PrincipalID:
		return "gateway.binding.reassigned"
	case previous.SessionKey != current.SessionKey ||
		previous.Mode != current.Mode ||
		previous.Status != current.Status ||
		previous.AgentProfile != current.AgentProfile ||
		previous.Workspace != current.Workspace:
		return "gateway.binding.updated"
	default:
		return ""
	}
}

func recordGatewayBindingEvent(ctx context.Context, tx *sql.Tx, eventType string,
	binding model.GatewayBinding, previousPrincipalID string, now time.Time,
) error {
	const op = "store.record_gateway_binding_event"
	summary, err := model.MarshalStable(map[string]string{
		"binding_id":            binding.ID,
		"account_id":            binding.AccountID,
		"peer_id":               binding.PeerID,
		"thread_id":             binding.ThreadID,
		"principal_id":          binding.PrincipalID,
		"previous_principal_id": previousPrincipalID,
		"session_key":           binding.SessionKey,
		"binding_mode":          binding.Mode,
		"status":                binding.Status,
	})
	if err != nil {
		return model.WrapError(model.CodeInternal, op, err)
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO gateway_events
			(event_id, type, channel, principal_id, session_key, inbox_id,
			 outbox_id, summary, created_at)
		VALUES ('', ?, ?, ?, ?, '', '', ?, ?)`,
		eventType, binding.Channel, binding.PrincipalID, binding.SessionKey,
		string(summary), now.Unix(),
	)
	return classifyError(op, err)
}

type gatewayRowScanner interface {
	Scan(dest ...any) error
}

func gatewayPrincipalByIdentity(ctx context.Context, tx *sql.Tx, channel, externalID string) (model.GatewayPrincipal, error) {
	row := tx.QueryRowContext(ctx,
		`SELECT `+gatewayPrincipalColumns+`
		 FROM gateway_principals WHERE channel = ? AND external_id = ?`,
		channel, externalID)
	return scanGatewayPrincipal(row)
}

func gatewayBindingByRoute(ctx context.Context, tx *sql.Tx, channel, accountID, peerID, threadID string) (model.GatewayBinding, error) {
	row := tx.QueryRowContext(ctx,
		`SELECT `+gatewayBindingColumns+`
		 FROM gateway_bindings
		 WHERE channel = ? AND account_id = ? AND peer_id = ? AND thread_id = ?`,
		channel, accountID, peerID, threadID)
	return scanGatewayBinding(row)
}

func scanGatewayPrincipal(row gatewayRowScanner) (model.GatewayPrincipal, error) {
	var (
		principal model.GatewayPrincipal
		scopes    string
		createdAt int64
		lastSeen  int64
	)
	if err := row.Scan(
		&principal.ID, &principal.Kind, &principal.Channel, &principal.ExternalID,
		&principal.DisplayName, &principal.Trust, &scopes, &principal.Status,
		&createdAt, &lastSeen,
	); err != nil {
		return model.GatewayPrincipal{}, err
	}
	decoded, err := unmarshalGatewayScopes(scopes)
	if err != nil {
		return model.GatewayPrincipal{}, err
	}
	principal.Scopes = decoded
	principal.CreatedAt = timeFromUnix(createdAt)
	principal.LastSeenAt = timeFromUnix(lastSeen)
	return principal, nil
}

func scanGatewayBinding(row gatewayRowScanner) (model.GatewayBinding, error) {
	var (
		binding   model.GatewayBinding
		createdAt int64
		lastSeen  int64
	)
	if err := row.Scan(
		&binding.ID, &binding.Channel, &binding.AccountID, &binding.PeerID,
		&binding.ThreadID, &binding.PrincipalID, &binding.SessionKey,
		&binding.AgentProfile, &binding.Workspace, &binding.Mode, &binding.Status,
		&createdAt, &lastSeen,
	); err != nil {
		return model.GatewayBinding{}, err
	}
	binding.CreatedAt = timeFromUnix(createdAt)
	binding.LastSeenAt = timeFromUnix(lastSeen)
	return binding, nil
}

func marshalGatewayScopes(scopes []string) (string, error) {
	if scopes == nil {
		scopes = []string{}
	}
	raw, err := json.Marshal(scopes)
	if err != nil {
		return "", model.WrapError(model.CodeInvalidInput, "store.marshal_scopes", err)
	}
	return string(raw), nil
}

func unmarshalGatewayScopes(raw string) ([]string, error) {
	var scopes []string
	if err := json.Unmarshal([]byte(raw), &scopes); err != nil {
		return nil, model.WrapError(model.CodeStore, "store.unmarshal_scopes", err)
	}
	if scopes == nil {
		scopes = []string{}
	}
	return scopes, nil
}

func validGatewayPrincipalStatusValue(status string) bool {
	switch status {
	case model.GatewayPrincipalActive, model.GatewayPrincipalPending,
		model.GatewayPrincipalRevoked, model.GatewayPrincipalBlocked:
		return true
	default:
		return false
	}
}

func validGatewayBindingStatusValue(status string) bool {
	switch status {
	case model.GatewayBindingActive, model.GatewayBindingPaused, model.GatewayBindingRevoked:
		return true
	default:
		return false
	}
}
