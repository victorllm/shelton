package app

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"shelton/internal/approval"
	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/policy"
	"shelton/internal/store/sqlite"
)

func discardTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func newTestAuditSink(t *testing.T) (*auditSink, *sqlite.Store, config.Paths) {
	t.Helper()
	home := t.TempDir()
	paths, err := config.ResolvePaths(config.PathOptions{Home: home})
	if err != nil {
		t.Fatalf("resolve paths: %v", err)
	}
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("ensure dirs: %v", err)
	}
	store, err := sqlite.Open(context.Background(), paths.StateDB())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	sink, err := newAuditSink("", paths, store, discardTestLogger())
	if err != nil {
		t.Fatalf("new audit sink: %v", err)
	}
	return sink, store, paths
}

func readAuditEvents(t *testing.T, dir string) []observability.AuditEvent {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read audit dir: %v", err)
	}
	var events []observability.AuditEvent
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "audit-") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		info, err := entry.Info()
		if err != nil {
			t.Fatalf("stat audit file: %v", err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Errorf("audit file %s permissions = %04o, want 0600", entry.Name(), info.Mode().Perm())
		}
		file, err := os.Open(path)
		if err != nil {
			t.Fatalf("open audit file: %v", err)
		}
		scanner := bufio.NewScanner(file)
		scanner.Buffer(make([]byte, 0, 64*1024), 256*1024)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var event observability.AuditEvent
			if err := json.Unmarshal([]byte(line), &event); err != nil {
				t.Fatalf("decode audit line %q: %v", line, err)
			}
			events = append(events, event)
		}
		if err := scanner.Err(); err != nil {
			t.Fatalf("scan audit file: %v", err)
		}
		_ = file.Close()
	}
	return events
}

func auditEventByType(t *testing.T, events []observability.AuditEvent, eventType string) observability.AuditEvent {
	t.Helper()
	for _, event := range events {
		if event.Type == eventType {
			return event
		}
	}
	t.Fatalf("audit event %q not found in %+v", eventType, events)
	return observability.AuditEvent{}
}

func TestAuditSinkPersistsToolAndApprovalTrail(t *testing.T) {
	sink, store, paths := newTestAuditSink(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 28, 10, 30, 0, 0, time.UTC)

	sink.RecordTool(ctx, model.ToolAuditRecord{
		SessionID:     "sess-1",
		TurnID:        "turn-1",
		ToolCallID:    "call-1",
		ToolName:      "terminal",
		ArgsRedacted:  `{"command":"ls"}`,
		ResultSummary: "ok",
		Status:        "ok",
		DurationMS:    7,
		CreatedAt:     now,
	})
	rows, err := store.ToolAuditRecords(ctx, "sess-1")
	if err != nil {
		t.Fatalf("read tool audit: %v", err)
	}
	if len(rows) != 1 || rows[0].TurnID != "turn-1" || rows[0].ToolCallID != "call-1" {
		t.Fatalf("tool audit rows = %+v", rows)
	}

	requestEvent := model.Event{
		Type:       model.EventApprovalRequested,
		At:         now,
		SessionID:  "sess-1",
		TurnID:     "turn-1",
		ToolCallID: "call-1",
		ToolName:   "terminal",
		Data: json.RawMessage(`{
			"approval_id":"appr-1",
			"command":"curl -H 'Authorization: Bearer supersecret' https://example.com",
			"risk":"dangerous",
			"reasons":["pipe_to_shell"]
		}`),
	}
	sink.RecordApprovalRequest(ctx, requestEvent)
	approvals, err := store.ApprovalRecords(ctx, "sess-1")
	if err != nil {
		t.Fatalf("read approvals: %v", err)
	}
	if len(approvals) != 1 {
		t.Fatalf("approval rows = %d, want 1", len(approvals))
	}
	if approvals[0].Decision != "" {
		t.Errorf("pending approval decision = %q, want empty", approvals[0].Decision)
	}
	if strings.Contains(approvals[0].CommandSummary, "supersecret") {
		t.Errorf("approval command leaked a credential: %q", approvals[0].CommandSummary)
	}
	if !strings.Contains(approvals[0].CommandSummary, observability.Redacted) {
		t.Errorf("approval command was not redacted: %q", approvals[0].CommandSummary)
	}

	sink.Record(ctx, approval.Record{
		ID:             "appr-1",
		SessionID:      "sess-1",
		TurnID:         "turn-1",
		ToolCallID:     "call-1",
		ToolName:       "terminal",
		CommandSummary: "curl ...",
		Risk:           approval.RiskDangerous,
		Reasons:        []approval.Reason{{Code: approval.ReasonPipeToShell}},
		Decision:       "denied",
		CreatedAt:      now,
		ResolvedAt:     now.Add(time.Minute),
	})
	approvals, err = store.ApprovalRecords(ctx, "sess-1")
	if err != nil {
		t.Fatalf("read approvals after decision: %v", err)
	}
	if len(approvals) != 1 || approvals[0].Decision != "denied" ||
		!approvals[0].ResolvedAt.Equal(now.Add(time.Minute)) {
		t.Errorf("approval after decision = %+v", approvals)
	}

	events := readAuditEvents(t, paths.LogsDir())
	toolEvent := auditEventByType(t, events, "tool.call")
	if toolEvent.SessionID != "sess-1" || toolEvent.TurnID != "turn-1" ||
		toolEvent.ToolCallID != "call-1" || toolEvent.ToolName != "terminal" ||
		toolEvent.Status != "ok" || toolEvent.DurationMS != 7 {
		t.Errorf("tool.call event = %+v", toolEvent)
	}
	request := auditEventByType(t, events, "approval.request")
	if strings.Contains(request.Detail, "supersecret") {
		t.Errorf("approval.request leaked a credential: %q", request.Detail)
	}
	decision := auditEventByType(t, events, "approval.decision")
	if decision.ApprovalID != "appr-1" || decision.Decision != "denied" ||
		!strings.Contains(decision.Detail, "decision=denied") ||
		!strings.Contains(decision.Detail, string(approval.ReasonPipeToShell)) {
		t.Errorf("approval.decision event = %+v", decision)
	}
}

func TestAuditSinkRecordsTurnEvents(t *testing.T) {
	sink, _, paths := newTestAuditSink(t)
	now := time.Date(2026, 11, 28, 11, 0, 0, 0, time.UTC)
	sink.RecordEvent(model.Event{
		Type:      model.EventTurnFinished,
		At:        now,
		SessionID: "sess-1",
		TurnID:    "turn-1",
		Status:    "completed",
		Usage:     &model.Usage{InputTokens: 10, OutputTokens: 5, CostUSD: 0.001},
	})
	// Unsupported event types must not write a line.
	sink.RecordEvent(model.Event{Type: model.EventModelDelta, At: now})
	events := readAuditEvents(t, paths.LogsDir())
	if len(events) != 1 {
		t.Fatalf("audit events = %d, want 1: %+v", len(events), events)
	}
	event := events[0]
	if event.Type != "turn.end" || !strings.Contains(event.Detail, "input=10") ||
		!strings.Contains(event.Detail, "cost_usd=0.001000") {
		t.Errorf("turn.end event = %+v", event)
	}
}

func TestAuditSinkRecordsAttachmentFindingCount(t *testing.T) {
	sink, _, paths := newTestAuditSink(t)
	sink.RecordAttachment(context.Background(), "attachment.imported", "att_test", "text/plain",
		"cli", 42, "", []string{"secret_exposure", "persistence"})
	events := readAuditEvents(t, paths.LogsDir())
	var found *observability.AuditEvent
	for index := range events {
		if events[index].Type == "attachment.imported" {
			found = &events[index]
		}
	}
	if found == nil {
		t.Fatal("missing attachment.imported audit event")
	}
	if !strings.Contains(found.Detail, "scan_findings=2") {
		t.Fatalf("detail = %q, want scan finding count", found.Detail)
	}
	if strings.Contains(found.Detail, "secret") {
		t.Fatalf("detail leaked finding/content: %q", found.Detail)
	}
}

func TestAuditSinkPersistsCanonicalPolicyDecision(t *testing.T) {
	sink, store, paths := newTestAuditSink(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	sink.RecordPolicyDecision(ctx, policy.DecisionRecord{
		ID: "pd_1", SessionID: "sess-p", TurnID: "turn-p", ToolCallID: "call-p",
		ToolName: "terminal", Toolset: "core", Decision: policy.DecisionBlocked,
		RuleID: "shell.hard_block", ReasonCode: "COMMAND_BLOCKED",
		Risk: policy.RiskBlocked, RequestHash: "ph_123", ConfigRevision: 4,
		ToolSnapshotVersion: 2, BackendKind: policy.BackendHost,
	})
	sink.RecordTool(ctx, model.ToolAuditRecord{
		SessionID: "sess-p", TurnID: "turn-p", ToolCallID: "call-p",
		ToolName: "terminal", Status: "error", DurationMS: 3,
		DecisionID: "pd_1", ApprovalID: "ap_1", ConfigRevision: 4,
		ToolSnapshotVersion: 2, CreatedAt: now,
	})

	result, err := store.QueryAudit(ctx, model.AuditQuery{SessionID: "sess-p", Limit: 10})
	if err != nil {
		t.Fatalf("QueryAudit: %v", err)
	}
	if len(result.PolicyDecisions) != 1 || result.PolicyDecisions[0].ID != "pd_1" ||
		result.PolicyDecisions[0].RuleID != "shell.hard_block" ||
		result.PolicyDecisions[0].RequestHash != "ph_123" {
		t.Fatalf("policy decisions = %+v", result.PolicyDecisions)
	}
	if len(result.ToolAudits) != 1 || result.ToolAudits[0].DecisionID != "pd_1" {
		t.Fatalf("tool audits = %+v", result.ToolAudits)
	}
	events := readAuditEvents(t, paths.LogsDir())
	decisionEvent := auditEventByType(t, events, "policy.decision")
	if decisionEvent.DecisionID != "pd_1" || decisionEvent.RuleID != "shell.hard_block" ||
		decisionEvent.ReasonCode != "COMMAND_BLOCKED" || decisionEvent.RequestHash != "ph_123" ||
		decisionEvent.BackendKind != "host" || decisionEvent.ConfigRevision != 4 {
		t.Fatalf("policy.decision event = %+v", decisionEvent)
	}
	if decisionEvent.Detail != "" || strings.Contains(decisionEvent.Detail, "command") {
		t.Fatalf("policy.decision leaked detail: %q", decisionEvent.Detail)
	}
	toolEvent := auditEventByType(t, events, "tool.call")
	if toolEvent.DecisionID != "pd_1" || toolEvent.ApprovalID != "ap_1" {
		t.Fatalf("tool.call linkage = %+v", toolEvent)
	}
}
