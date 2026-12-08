package sqlite

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shelton/internal/model"
)

func seedUsageSession(t *testing.T, store *Store, conversationID, sessionID string) {
	t.Helper()
	ctx := context.Background()
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	if err := store.CreateConversation(ctx, model.Conversation{
		ID:        conversationID,
		Kind:      model.ConversationCLI,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	if err := store.CreateSession(ctx, model.Session{
		ID:             sessionID,
		ConversationID: conversationID,
		Source:         model.SourceCLI,
		Model:          "model-a",
		Status:         model.SessionActive,
		StartedAt:      now,
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
}

func TestRecordUsageUpdatesSessionAndEvents(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	seedUsageSession(t, store, "conv-usage", "sess-usage")
	seedUsageSession(t, store, "conv-usage-2", "sess-usage-2")

	first := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	second := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	records := []model.UsageRecord{
		{
			SessionID: "sess-usage",
			Provider:  "provider-a",
			Model:     "model-a",
			Usage: model.Usage{
				InputTokens: 100, OutputTokens: 20, CacheReadTokens: 30,
				CacheWriteTokens: 10, ReasoningTokens: 5, CostUSD: 0.25,
			},
			LatencyMS: 1234,
			CreatedAt: first,
		},
		{
			SessionID: "sess-usage-2",
			Provider:  "provider-a",
			Model:     "model-b",
			Usage:     model.Usage{InputTokens: 50, OutputTokens: 10, CostUSD: 0.5},
			LatencyMS: 99,
			CreatedAt: second,
		},
	}
	for _, record := range records {
		if err := store.RecordUsage(ctx, record); err != nil {
			t.Fatalf("record usage: %v", err)
		}
	}

	session, err := store.GetSession(ctx, "sess-usage")
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if session.Usage.InputTokens != 100 || session.Usage.OutputTokens != 20 ||
		session.Usage.CacheReadTokens != 30 || session.Usage.CacheWriteTokens != 10 ||
		session.Usage.ReasoningTokens != 5 {
		t.Errorf("session usage = %+v, want the first record's counters", session.Usage)
	}
	if math.Abs(session.Usage.CostUSD-0.25) > 1e-9 {
		t.Errorf("session cost = %f, want 0.25", session.Usage.CostUSD)
	}

	summary, err := store.QueryUsage(ctx, model.UsageFilter{})
	if err != nil {
		t.Fatalf("query usage: %v", err)
	}
	if summary.Calls != 2 {
		t.Fatalf("calls = %d, want 2", summary.Calls)
	}
	if summary.Usage.InputTokens != 150 || summary.Usage.OutputTokens != 30 ||
		summary.Usage.CacheReadTokens != 30 || summary.Usage.CacheWriteTokens != 10 ||
		summary.Usage.ReasoningTokens != 5 {
		t.Errorf("total usage = %+v", summary.Usage)
	}
	if math.Abs(summary.Usage.CostUSD-0.75) > 1e-9 {
		t.Errorf("total cost = %f, want 0.75", summary.Usage.CostUSD)
	}
	if len(summary.ByModel) != 2 || summary.ByModel[0].Key != "model-b" {
		t.Errorf("by model = %+v, want model-b first (highest cost)", summary.ByModel)
	}
	if len(summary.BySession) != 2 {
		t.Errorf("by session = %+v, want two buckets", summary.BySession)
	}
	if len(summary.ByDay) != 2 || summary.ByDay[0].Key != "2026-11-28" ||
		summary.ByDay[1].Key != "2026-11-29" {
		t.Errorf("by day = %+v, want ascending UTC dates", summary.ByDay)
	}

	filtered, err := store.QueryUsage(ctx, model.UsageFilter{Model: "model-a"})
	if err != nil {
		t.Fatalf("query by model: %v", err)
	}
	if filtered.Calls != 1 || filtered.Usage.InputTokens != 100 {
		t.Errorf("model filter = %+v, want only the model-a call", filtered)
	}
	since := second
	filtered, err = store.QueryUsage(ctx, model.UsageFilter{Since: &since})
	if err != nil {
		t.Fatalf("query since: %v", err)
	}
	if filtered.Calls != 1 || filtered.Usage.InputTokens != 50 {
		t.Errorf("since filter = %+v, want only the second call", filtered)
	}
	filtered, err = store.QueryUsage(ctx, model.UsageFilter{SessionID: "sess-usage-2"})
	if err != nil {
		t.Fatalf("query by session: %v", err)
	}
	if filtered.Calls != 1 || filtered.BySession[0].Key != "sess-usage-2" {
		t.Errorf("session filter = %+v", filtered)
	}

	err = store.RecordUsage(ctx, model.UsageRecord{
		SessionID: "missing",
		Usage:     model.Usage{InputTokens: 1},
	})
	if !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("record for missing session error = %v, want not found", err)
	}
	summary, err = store.QueryUsage(ctx, model.UsageFilter{})
	if err != nil {
		t.Fatalf("query after failed record: %v", err)
	}
	if summary.Calls != 2 {
		t.Errorf("calls after failed record = %d, want 2", summary.Calls)
	}
}

func TestRecordToolAuditAndApprovalUpsert(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)

	audit := model.ToolAuditRecord{
		SessionID:     "sess-audit",
		TurnID:        "turn-1",
		ToolCallID:    "call-1",
		ToolName:      "terminal",
		ArgsRedacted:  strings.Repeat("a", maxAuditSummaryRunes+100),
		ResultSummary: "ok",
		Status:        "ok",
		DurationMS:    42,
		ApprovalID:    "approval-1",
		CreatedAt:     now,
	}
	if err := store.RecordToolAudit(ctx, audit); err != nil {
		t.Fatalf("record tool audit: %v", err)
	}
	records, err := store.ToolAuditRecords(ctx, "sess-audit")
	if err != nil {
		t.Fatalf("read tool audit: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("tool audit rows = %d, want 1", len(records))
	}
	got := records[0]
	if got.TurnID != "turn-1" || got.ToolCallID != "call-1" || got.ToolName != "terminal" ||
		got.Status != "ok" || got.DurationMS != 42 || got.ApprovalID != "approval-1" {
		t.Errorf("tool audit = %+v", got)
	}
	if want := maxAuditSummaryRunes + 3; len([]rune(got.ArgsRedacted)) != want {
		t.Errorf("args summary runes = %d, want %d", len([]rune(got.ArgsRedacted)), want)
	}
	if !got.CreatedAt.Equal(now) {
		t.Errorf("created at = %v, want %v", got.CreatedAt, now)
	}

	invalid := audit
	invalid.Status = "started"
	if err := store.RecordToolAudit(ctx, invalid); err == nil {
		t.Fatal("record tool audit with invalid status: want error")
	}

	request := model.ApprovalRecord{
		ID:             "approval-1",
		SessionID:      "sess-audit",
		TurnID:         "turn-1",
		ToolCallID:     "call-1",
		ToolName:       "terminal",
		CommandSummary: "rm -rf build",
		Risk:           "high",
		CreatedAt:      now,
	}
	if err := store.RecordApproval(ctx, request); err != nil {
		t.Fatalf("record approval request: %v", err)
	}
	decision := request
	decision.Decision = "denied"
	decision.ResolvedAt = now.Add(time.Minute)
	if err := store.RecordApproval(ctx, decision); err != nil {
		t.Fatalf("record approval decision: %v", err)
	}
	approvals, err := store.ApprovalRecords(ctx, "sess-audit")
	if err != nil {
		t.Fatalf("read approvals: %v", err)
	}
	if len(approvals) != 1 {
		t.Fatalf("approval rows = %d, want 1 (upsert)", len(approvals))
	}
	if approvals[0].Decision != "denied" || approvals[0].TurnID != "turn-1" ||
		approvals[0].ToolCallID != "call-1" || !approvals[0].ResolvedAt.Equal(now.Add(time.Minute)) {
		t.Errorf("approval = %+v", approvals[0])
	}
}

func TestOpenReadOnlySeesWALAndRejectsWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	ctx := context.Background()
	writer, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("open writer: %v", err)
	}
	defer func() { _ = writer.Close() }()
	seedUsageSession(t, writer, "conv-ro", "sess-ro")
	if err := writer.RecordUsage(ctx, model.UsageRecord{
		SessionID: "sess-ro",
		Model:     "model-a",
		Usage:     model.Usage{InputTokens: 7, CostUSD: 0.01},
	}); err != nil {
		t.Fatalf("record usage: %v", err)
	}

	reader, err := OpenReadOnly(ctx, path)
	if err != nil {
		t.Fatalf("open read-only: %v", err)
	}
	defer func() { _ = reader.Close() }()
	if err := reader.Ping(ctx); err != nil {
		t.Fatalf("ping read-only: %v", err)
	}
	summary, err := reader.QueryUsage(ctx, model.UsageFilter{})
	if err != nil {
		t.Fatalf("read usage: %v", err)
	}
	if summary.Calls != 1 || summary.Usage.InputTokens != 7 {
		t.Errorf("read-only summary = %+v", summary)
	}
	err = reader.RecordUsage(ctx, model.UsageRecord{
		SessionID: "sess-ro",
		Usage:     model.Usage{InputTokens: 1},
	})
	if err == nil {
		t.Fatal("write through read-only store: want error")
	}

	snapshot, err := Inspect(ctx, path)
	if err != nil {
		t.Fatalf("inspect while writer open: %v", err)
	}
	if snapshot.SchemaVersion != snapshot.LatestVersion || snapshot.SizeBytes == 0 {
		t.Errorf("snapshot = %+v", snapshot)
	}
}

func TestInspectRejectsCorruptAndNewerDatabases(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.db")
	if _, err := Inspect(ctx, missing); !model.IsCode(err, model.CodeNotFound) {
		t.Errorf("inspect missing error = %v, want not found", err)
	}

	corrupt := filepath.Join(dir, "corrupt.db")
	if err := os.WriteFile(corrupt, []byte("this is not a sqlite database at all, just bytes"), 0o600); err != nil {
		t.Fatalf("write corrupt database: %v", err)
	}
	if _, err := Inspect(ctx, corrupt); err == nil {
		t.Error("inspect corrupt database: want error")
	}

	newer := filepath.Join(dir, "newer.db")
	store, err := Open(ctx, newer)
	if err != nil {
		t.Fatalf("open newer database: %v", err)
	}
	latest, err := LatestSchemaVersion()
	if err != nil {
		t.Fatalf("latest schema: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE schema_version SET version = ?`, latest+1); err != nil {
		t.Fatalf("bump schema version: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close newer database: %v", err)
	}
	if _, err := Inspect(ctx, newer); err == nil {
		t.Error("inspect newer schema: want error")
	}
}

func TestConversationUsageSumsAllSessionSegments(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	for _, conversationID := range []string{"conv-1", "conv-2"} {
		if err := store.CreateConversation(ctx, model.Conversation{
			ID:        conversationID,
			Kind:      model.ConversationCLI,
			CreatedAt: now,
			UpdatedAt: now,
		}); err != nil {
			t.Fatalf("create conversation %s: %v", conversationID, err)
		}
	}
	if err := store.CreateConversation(ctx, model.Conversation{
		ID: "conv-sub", Kind: model.ConversationSubagent, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("create subagent conversation: %v", err)
	}
	for _, session := range []struct {
		id, conversationID, parentID string
	}{
		{"sess-parent", "conv-1", ""},
		{"sess-child", "conv-1", "sess-parent"},
		{"sess-other", "conv-2", ""},
		{"sess-sub", "conv-sub", "sess-parent"},
	} {
		if err := store.CreateSession(ctx, model.Session{
			ID:              session.id,
			ConversationID:  session.conversationID,
			ParentSessionID: session.parentID,
			Source:          model.SourceCLI,
			Model:           "model-a",
			Status:          model.SessionActive,
			StartedAt:       now,
		}); err != nil {
			t.Fatalf("create session %s: %v", session.id, err)
		}
	}
	records := []model.UsageRecord{
		{SessionID: "sess-parent", Usage: model.Usage{InputTokens: 100, OutputTokens: 10, CostUSD: 0.25}, CreatedAt: now},
		{SessionID: "sess-child", Usage: model.Usage{InputTokens: 50, OutputTokens: 5, CostUSD: 0.5}, CreatedAt: now},
		{SessionID: "sess-other", Usage: model.Usage{InputTokens: 900, OutputTokens: 90, CostUSD: 9}, CreatedAt: now},
		{SessionID: "sess-sub", Usage: model.Usage{InputTokens: 7, OutputTokens: 3, CostUSD: 0.05}, CreatedAt: now},
	}
	for _, record := range records {
		if err := store.RecordUsage(ctx, record); err != nil {
			t.Fatalf("record usage: %v", err)
		}
	}

	usage, err := store.ConversationUsage(ctx, "conv-1")
	if err != nil {
		t.Fatalf("ConversationUsage() error = %v", err)
	}
	if usage.InputTokens != 157 || usage.OutputTokens != 18 {
		t.Errorf("tokens = %+v, want conv-1 segments plus the subagent child", usage)
	}
	if math.Abs(usage.CostUSD-0.80) > 1e-9 {
		t.Errorf("cost = %f, want 0.80", usage.CostUSD)
	}

	empty, err := store.ConversationUsage(ctx, "conv-empty")
	if err != nil {
		t.Fatalf("ConversationUsage(empty) error = %v", err)
	}
	if empty != (model.Usage{}) {
		t.Errorf("empty conversation usage = %+v, want zero", empty)
	}
	if _, err := store.ConversationUsage(ctx, " "); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("blank conversation id error = %v, want invalid input", err)
	}
}
