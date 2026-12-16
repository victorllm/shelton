package sqlite

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"shelton/internal/model"
)

func TestApprovalNotificationLifecycleWithBinding(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	now := time.Unix(1_800_000_000, 0).UTC()
	for _, q := range []string{
		`INSERT INTO conversations(id, kind, created_at, updated_at) VALUES('c1','gateway',1800000000,1800000000)`,
		`INSERT INTO sessions(id, conversation_id, source, status, started_at) VALUES('s1','c1','gateway','active',1800000000)`,
		`INSERT INTO session_bindings(session_key, conversation_id, active_session_id, updated_at) VALUES('gw:telegram:private:100','c1','s1',1800000000)`,
		`INSERT INTO gateway_principals(principal_id, kind, channel, external_id, display_name, trust, scopes, status, created_at, last_seen_at) VALUES('gwp_1','external_user','telegram','100','Alice','paired','[]','active',1800000000,1800000000)`,
		`INSERT INTO gateway_bindings(binding_id, channel, account_id, peer_id, thread_id, principal_id, session_key, agent_profile, workspace, binding_mode, status, created_at, last_seen_at) VALUES('gwb_1','telegram','','100','','gwp_1','gw:telegram:private:100','default','','isolated','active',1800000000,1800000000)`,
	} {
		if _, err := store.db.ExecContext(ctx, q); err != nil {
			t.Fatalf("fixture insert: %v", err)
		}
	}
	record := model.ApprovalRecord{ID: "appr-1", SessionID: "s1", ToolName: "terminal", CommandSummary: "rm x", Risk: "dangerous", CreatedAt: now}
	if err := store.RecordApproval(ctx, record); err != nil {
		t.Fatalf("RecordApproval: %v", err)
	}
	if err := store.RecordApprovalNotification(ctx, "appr-1", "s1", now); err != nil {
		t.Fatalf("RecordApprovalNotification: %v", err)
	}
	items, err := store.ListApprovalNotifications(ctx, 10)
	if err != nil || len(items) != 1 || items[0].Channel != "telegram" || items[0].Resolved {
		t.Fatalf("notifications = %+v err=%v", items, err)
	}
	if err := store.MarkApprovalNotificationSent(ctx, "appr-1", now); err != nil {
		t.Fatalf("MarkSent: %v", err)
	}
	record.Decision = "once"
	record.ResolvedAt = now.Add(time.Second)
	if err := store.RecordApproval(ctx, record); err != nil {
		t.Fatalf("RecordApproval decision: %v", err)
	}
	items, err = store.ListApprovalNotifications(ctx, 10)
	if err != nil || len(items) != 1 || !items[0].Resolved {
		t.Fatalf("resolved notifications = %+v err=%v", items, err)
	}
}

func TestApprovalNotificationRequiresApprovalRow(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	if err := store.RecordApprovalNotification(ctx, "missing", "s1", time.Now().UTC()); err == nil {
		t.Fatal("orphan approval notification accepted")
	}
}
