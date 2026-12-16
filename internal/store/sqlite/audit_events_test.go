package sqlite

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"shelton/internal/model"
	"shelton/internal/observability"
)

func TestCanonicalAuditCompositeAndExportCursor(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	now := time.Unix(1_800_000_000, 0).UTC()
	rec := model.ToolAuditRecord{SessionID: "s1", TurnID: "t1", ToolCallID: "c1",
		ToolName: "terminal", Status: "ok", DurationMS: 5, CreatedAt: now}
	event := observability.AuditEvent{Type: "tool.call", SessionID: "s1", TurnID: "t1",
		ToolCallID: "c1", ToolName: "terminal", Status: "ok", DurationMS: 5}
	if err := store.RecordToolAuditWithEvent(ctx, rec, event); err != nil {
		t.Fatalf("RecordToolAuditWithEvent: %v", err)
	}
	toolRows, err := store.ToolAuditRecords(ctx, "s1")
	if err != nil || len(toolRows) != 1 {
		t.Fatalf("tool audit rows = %+v err=%v", toolRows, err)
	}
	events, err := store.QueryAuditEvents(ctx, 10)
	if err != nil || len(events) != 1 || events[0].Type != "tool.call" {
		t.Fatalf("audit events = %+v err=%v", events, err)
	}
	pending, err := store.ListUnexportedAuditEvents(ctx, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending export = %+v err=%v", pending, err)
	}
	if err := store.MarkAuditEventsExported(ctx, []int64{pending[0].ID}, now); err != nil {
		t.Fatalf("MarkAuditEventsExported: %v", err)
	}
	if pending, err = store.ListUnexportedAuditEvents(ctx, 10); err != nil || len(pending) != 0 {
		t.Fatalf("pending after mark = %+v err=%v", pending, err)
	}
}
