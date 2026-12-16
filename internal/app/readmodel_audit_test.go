package app

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/store/sqlite"
)

func TestDashboardAuditUsesSQLiteAsSingleSource(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	now := time.Now().UTC().Truncate(time.Second)
	if err := store.RecordToolAudit(ctx, model.ToolAuditRecord{
		SessionID: "sess-audit", TurnID: "turn-1", ToolCallID: "call-1",
		ToolName: "terminal", Status: "ok", DurationMS: 12, CreatedAt: now,
	}); err != nil {
		t.Fatalf("RecordToolAudit: %v", err)
	}
	if err := store.RecordAuditEvent(ctx, observability.AuditEvent{
		Time: now, Type: "tool.call", SessionID: "sess-audit", ToolName: "terminal", Status: "ok",
	}); err != nil {
		t.Fatalf("RecordAuditEvent: %v", err)
	}
	readModel := &runtimeReadModel{store: store}
	events, err := readModel.DashboardAudit(ctx, 10)
	if err != nil {
		t.Fatalf("DashboardAudit: %v", err)
	}
	if len(events) != 1 || events[0].ToolName != "terminal" || events[0].SessionID != "sess-audit" {
		t.Fatalf("dashboard audit = %+v", events)
	}
	query, err := store.QueryAudit(ctx, model.AuditQuery{Limit: 10})
	if err != nil || len(query.ToolAudits) != 1 || query.ToolAudits[0].ToolCallID != "call-1" {
		t.Fatalf("QueryAudit = %+v err=%v", query, err)
	}
}
