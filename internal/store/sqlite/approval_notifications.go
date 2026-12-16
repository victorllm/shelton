package sqlite

import (
	"context"
	"database/sql"
	"time"

	"shelton/internal/model"
)

// RecordApprovalNotification records one durable external approval prompt.
func (s *Store) RecordApprovalNotification(ctx context.Context, approvalID, sessionID string, now time.Time) error {
	if approvalID == "" || sessionID == "" {
		return model.NewError(model.CodeInvalidInput, "store.approval_notification.record", "approval and session are required")
	}
	now = normalizeNow(now)
	return s.withWriteTx(ctx, "store.approval_notification.record", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO approval_notifications(approval_id, session_id, state, created_at)
			VALUES(?, ?, 'pending', ?)
			ON CONFLICT(approval_id) DO NOTHING`, approvalID, sessionID, now.Unix())
		return classifyError("store.approval_notification.record", err)
	})
}

// ListApprovalNotifications returns unresolved pending/sent prompts and resolved
// prompts that still need closing. A missing gateway binding is omitted: local
// frontends read pending approvals from the session status path instead.
func (s *Store) ListApprovalNotifications(ctx context.Context, limit int) ([]model.ApprovalNotification, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT n.approval_id, n.session_id, COALESCE(a.tool_name, ''), COALESCE(a.command, ''),
		       COALESCE(a.risk, ''), COALESCE(a.decision, ''), n.state,
		       CASE WHEN a.decision IS NOT NULL AND a.decision != '' THEN 1 ELSE 0 END,
		       gb.channel, gb.account_id, gb.peer_id, gb.thread_id, gb.principal_id,
		       gb.binding_id, gb.session_key, gb.agent_profile, n.created_at, n.sent_at
		FROM approval_notifications n
		JOIN approvals a ON a.id = n.approval_id
		JOIN sessions s ON s.id = a.session_id
		JOIN session_bindings sb ON sb.conversation_id = s.conversation_id
		JOIN gateway_bindings gb ON gb.session_key = sb.session_key AND gb.status = 'active'
		WHERE n.state IN ('pending', 'sent')
		ORDER BY n.created_at ASC, n.approval_id ASC
		LIMIT ?`, limit)
	if err != nil {
		return nil, classifyError("store.approval_notification.list", err)
	}
	defer func() { _ = rows.Close() }()
	var out []model.ApprovalNotification
	for rows.Next() {
		var item model.ApprovalNotification
		var resolved int
		var createdAt int64
		var sentAt sql.NullInt64
		if err := rows.Scan(&item.ApprovalID, &item.SessionID, &item.ToolName, &item.Command,
			&item.Risk, &item.Decision, &item.State, &resolved, &item.Channel, &item.AccountID, &item.PeerID,
			&item.ThreadID, &item.PrincipalID, &item.BindingID, &item.SessionKey,
			&item.AgentProfile, &createdAt, &sentAt); err != nil {
			return nil, classifyError("store.approval_notification.list", err)
		}
		item.Resolved = resolved == 1
		item.CreatedAt = time.Unix(createdAt, 0).UTC()
		if sentAt.Valid {
			ts := time.Unix(sentAt.Int64, 0).UTC()
			item.SentAt = &ts
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.approval_notification.list", err)
	}
	return out, nil
}

// MarkApprovalNotificationSent records that the prompt was durably enqueued.
func (s *Store) MarkApprovalNotificationSent(ctx context.Context, approvalID string, now time.Time) error {
	now = normalizeNow(now)
	return s.withWriteTx(ctx, "store.approval_notification.sent", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE approval_notifications SET state='sent', sent_at=? WHERE approval_id=? AND state='pending'`,
			now.Unix(), approvalID)
		return classifyError("store.approval_notification.sent", err)
	})
}

// MarkApprovalNotificationDone closes a prompt after its approval is resolved.
func (s *Store) MarkApprovalNotificationDone(ctx context.Context, approvalID string, now time.Time) error {
	now = normalizeNow(now)
	return s.withWriteTx(ctx, "store.approval_notification.done", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE approval_notifications SET state='done', done_at=? WHERE approval_id=?`,
			now.Unix(), approvalID)
		return classifyError("store.approval_notification.done", err)
	})
}
