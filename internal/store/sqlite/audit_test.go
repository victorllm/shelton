package sqlite

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"shelton/internal/model"
)

func TestQueryAuditFiltersAndOrder(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	now := time.Now().UTC()
	if err := store.CreateConversation(ctx, model.Conversation{
		ID: "conv-audit", Kind: model.ConversationCLI, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := store.CreateSession(ctx, model.Session{
		ID: "sess-audit", ConversationID: "conv-audit", Source: model.SourceCLI,
		Status: model.SessionActive, StartedAt: now,
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	for i, status := range []string{"ok", "error"} {
		if err := store.RecordToolAudit(ctx, model.ToolAuditRecord{
			SessionID: "sess-audit", ToolCallID: "call-" + status, ToolName: "terminal",
			ArgsRedacted: "args", ResultSummary: "result", Status: status,
			CreatedAt: now.Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatalf("RecordToolAudit: %v", err)
		}
	}
	if err := store.RecordApproval(ctx, model.ApprovalRecord{
		ID: "approval-audit", SessionID: "sess-audit", ToolName: "terminal",
		CommandSummary: "echo", Risk: "safe", Decision: "denied", CreatedAt: now,
	}); err != nil {
		t.Fatalf("RecordApproval: %v", err)
	}
	result, err := store.QueryAudit(ctx, model.AuditQuery{SessionID: "sess-audit", Status: "error", Limit: 10})
	if err != nil {
		t.Fatalf("QueryAudit: %v", err)
	}
	if len(result.ToolAudits) != 1 || result.ToolAudits[0].Status != "error" {
		t.Fatalf("tool audits = %+v", result.ToolAudits)
	}
	if len(result.Approvals) != 1 || result.Approvals[0].CommandSummary != "echo" {
		t.Fatalf("approvals = %+v", result.Approvals)
	}
}
