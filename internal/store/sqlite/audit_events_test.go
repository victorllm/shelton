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

func TestCanonicalAuditLinksPolicyDecisionAndToolAudit(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	now := time.Unix(1_800_100_000, 0).UTC()
	policyEvent := observability.AuditEvent{
		Time: now, Type: "policy.decision", SessionID: "s1", TurnID: "t1",
		ToolCallID: "c1", ToolName: "terminal", Toolset: "core",
		DecisionID: "pd_1", Decision: "blocked", Status: "blocked",
		RuleID: "shell.hard_block", ReasonCode: "COMMAND_BLOCKED",
		RequestHash: "ph_abc", BackendKind: "host", ConfigRevision: 3,
		ToolSnapshotVersion: 2,
	}
	if err := store.RecordAuditEvent(ctx, policyEvent); err != nil {
		t.Fatalf("RecordAuditEvent: %v", err)
	}
	toolAudit := model.ToolAuditRecord{
		SessionID: "s1", TurnID: "t1", ToolCallID: "c1", ToolName: "terminal",
		Status: "error", DurationMS: 4, DecisionID: "pd_1", ApprovalID: "ap_1",
		ConfigRevision: 3, ToolSnapshotVersion: 2, CreatedAt: now,
	}
	if err := store.RecordToolAudit(ctx, toolAudit); err != nil {
		t.Fatalf("RecordToolAudit: %v", err)
	}
	result, err := store.QueryAudit(ctx, model.AuditQuery{SessionID: "s1", Decision: "blocked", Limit: 10})
	if err != nil {
		t.Fatalf("QueryAudit: %v", err)
	}
	if len(result.PolicyDecisions) != 1 {
		t.Fatalf("policy decisions = %+v", result.PolicyDecisions)
	}
	decision := result.PolicyDecisions[0]
	if decision.ID != "pd_1" || decision.RuleID != "shell.hard_block" ||
		decision.RequestHash != "ph_abc" || decision.ConfigRevision != 3 ||
		decision.BackendKind != "host" || decision.ToolSnapshotVersion != 2 {
		t.Fatalf("policy decision = %+v", decision)
	}
	if len(result.ToolAudits) != 1 || result.ToolAudits[0].DecisionID != "pd_1" ||
		result.ToolAudits[0].ApprovalID != "ap_1" {
		t.Fatalf("tool audits = %+v", result.ToolAudits)
	}
	events, err := store.QueryAuditEvents(ctx, 10)
	if err != nil || len(events) != 1 || events[0].Type != "policy.decision" ||
		events[0].DecisionID != "pd_1" {
		t.Fatalf("audit events = %+v err=%v", events, err)
	}
}
