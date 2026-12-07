package sqlite

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"shelton/internal/model"
)

func TestRecoverInterruptsPendingApprovals(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	now := time.Now().UTC()
	if err := store.CreateConversation(ctx, model.Conversation{
		ID: "conv-approval", Kind: model.ConversationCLI, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := store.CreateSession(ctx, model.Session{
		ID: "sess-approval", ConversationID: "conv-approval", Source: model.SourceCLI,
		Status: model.SessionActive, StartedAt: now,
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := store.RecordApproval(ctx, model.ApprovalRecord{
		ID: "approval-pending", SessionID: "sess-approval", CommandSummary: "rm file",
		Risk: "high", CreatedAt: now,
	}); err != nil {
		t.Fatalf("RecordApproval: %v", err)
	}
	if _, err := store.Recover(ctx, now); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	records, err := store.ApprovalRecords(ctx, "sess-approval")
	if err != nil || len(records) != 1 {
		t.Fatalf("ApprovalRecords = %+v err=%v", records, err)
	}
	if records[0].Decision != "interrupted" || records[0].ResolvedAt.IsZero() {
		t.Fatalf("approval after recovery = %+v", records[0])
	}
}
