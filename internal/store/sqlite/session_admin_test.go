package sqlite

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"shelton/internal/model"
)

func adminStarted(hour int) time.Time {
	return time.Date(2026, 1, 2, hour, 0, 0, 0, time.UTC)
}

func seedAdminSession(t *testing.T, store *Store, conversationID, sessionID string,
	kind model.ConversationKind, source model.Source, started time.Time, parentSessionID string,
) {
	t.Helper()
	ctx := context.Background()
	var conversations int
	if err := store.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM conversations WHERE id = ?`, conversationID).Scan(&conversations); err != nil {
		t.Fatalf("count conversation %s: %v", conversationID, err)
	}
	if conversations == 0 {
		if err := store.CreateConversation(ctx, model.Conversation{
			ID:        conversationID,
			Kind:      kind,
			CreatedAt: started,
			UpdatedAt: started,
		}); err != nil {
			t.Fatalf("create conversation %s: %v", conversationID, err)
		}
	}
	if err := store.CreateSession(ctx, model.Session{
		ID:              sessionID,
		ConversationID:  conversationID,
		ParentSessionID: parentSessionID,
		Source:          source,
		Status:          model.SessionActive,
		StartedAt:       started,
	}); err != nil {
		t.Fatalf("create session %s: %v", sessionID, err)
	}
	if _, err := store.AppendMessages(ctx, sessionID, []model.Message{
		model.UserMessage("hello from " + sessionID),
		model.AssistantMessage("reply from " + sessionID),
	}); err != nil {
		t.Fatalf("append messages for %s: %v", sessionID, err)
	}
}

func TestListSessionSummariesAndShow(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	seedAdminSession(t, store, "conv-a", "sess-a", model.ConversationCLI, model.SourceCLI, adminStarted(1), "")
	seedAdminSession(t, store, "conv-b", "sess-b", model.ConversationCron, model.SourceCron, adminStarted(2), "")
	if err := store.BindSession(ctx, Binding{
		SessionKey:      "cli:local:admin",
		ConversationID:  "conv-a",
		ActiveSessionID: "sess-a",
		UpdatedAt:       adminStarted(1),
	}); err != nil {
		t.Fatalf("bind session: %v", err)
	}
	if err := store.RecordUsage(ctx, model.UsageRecord{
		SessionID: "sess-a",
		Usage:     model.Usage{InputTokens: 10, OutputTokens: 5, CostUSD: 0.002},
		CreatedAt: adminStarted(1),
	}); err != nil {
		t.Fatalf("record usage: %v", err)
	}

	listed, err := store.ListSessionSummaries(ctx, model.SessionListQuery{Limit: 10})
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(listed.Sessions) != 2 {
		t.Fatalf("sessions = %d, want 2", len(listed.Sessions))
	}
	if listed.Sessions[0].ID != "sess-b" {
		t.Fatalf("first session = %s, want newest sess-b", listed.Sessions[0].ID)
	}
	var cronSummary *model.SessionSummary
	for index := range listed.Sessions {
		if listed.Sessions[index].ID == "sess-a" {
			cronSummary = &listed.Sessions[index]
		}
	}
	if cronSummary == nil {
		t.Fatal("sess-a missing from listing")
	}
	if cronSummary.Usage.Total() != 15 || cronSummary.MessageCount != 2 {
		t.Fatalf("summary = %+v", cronSummary)
	}
	if len(cronSummary.SessionKeys) != 1 || cronSummary.SessionKeys[0] != "cli:local:admin" {
		t.Fatalf("session keys = %v", cronSummary.SessionKeys)
	}

	filtered, err := store.ListSessionSummaries(ctx, model.SessionListQuery{Limit: 10, Source: model.SourceCron})
	if err != nil {
		t.Fatalf("list sessions by source: %v", err)
	}
	if len(filtered.Sessions) != 1 || filtered.Sessions[0].ID != "sess-b" {
		t.Fatalf("filtered sessions = %+v", filtered.Sessions)
	}

	if _, err := store.ListSessionSummaries(ctx, model.SessionListQuery{Limit: 201}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("limit 201 error = %v, want invalid input", err)
	}

	detail, err := store.ShowSession(ctx, "cli:local:admin")
	if err != nil {
		t.Fatalf("show by key: %v", err)
	}
	if detail.Session.ID != "sess-a" || detail.Conversation.ID != "conv-a" {
		t.Fatalf("detail = %+v", detail)
	}
	if len(detail.Segments) != 1 || len(detail.Bindings) != 1 {
		t.Fatalf("segments/bindings = %d/%d", len(detail.Segments), len(detail.Bindings))
	}
	if detail.Bindings[0].SessionKey != "cli:local:admin" {
		t.Fatalf("binding = %+v", detail.Bindings[0])
	}

	if _, err := store.ShowSession(ctx, "sess-missing"); !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("missing show error = %v, want not found", err)
	}
	if _, err := store.ShowSession(ctx, "  "); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("empty show error = %v, want invalid input", err)
	}
}

func TestListAndShowUseStableSessionIDAcrossCompression(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	seedAdminSession(t, store, "conv-stable", "sess-root", model.ConversationCLI,
		model.SourceCLI, adminStarted(1), "")
	updateSessionStatus(t, store, "sess-root", model.SessionEnded)
	seedAdminSession(t, store, "conv-stable", "sess-child", model.ConversationCLI,
		model.SourceCLI, adminStarted(2), "sess-root")
	if err := store.BindSession(ctx, Binding{
		SessionKey: "cli:local:stable", ConversationID: "conv-stable",
		ActiveSessionID: "sess-child", UpdatedAt: adminStarted(2),
	}); err != nil {
		t.Fatalf("bind session: %v", err)
	}

	listed, err := store.ListSessionSummaries(ctx, model.SessionListQuery{Limit: 10})
	if err != nil {
		t.Fatalf("ListSessionSummaries: %v", err)
	}
	if len(listed.Sessions) != 1 {
		t.Fatalf("listed = %+v, want one row per conversation", listed.Sessions)
	}
	if listed.Sessions[0].ID != "sess-root" {
		t.Fatalf("listed id = %q, want stable root sess-root", listed.Sessions[0].ID)
	}
	if listed.Sessions[0].Status != model.SessionActive {
		t.Fatalf("listed status = %q, want latest segment active", listed.Sessions[0].Status)
	}

	detail, err := store.ShowSession(ctx, "cli:local:stable")
	if err != nil {
		t.Fatalf("ShowSession: %v", err)
	}
	if detail.Session.ID != "sess-root" || detail.ActiveSessionID != "sess-child" {
		t.Fatalf("detail ids = %q active=%q, want sess-root/sess-child",
			detail.Session.ID, detail.ActiveSessionID)
	}
	if len(detail.Segments) != 2 {
		t.Fatalf("segments = %d, want internal history preserved", len(detail.Segments))
	}
}

func updateSessionStatus(t *testing.T, store *Store, sessionID string, status model.SessionStatus) {
	t.Helper()
	if _, err := store.db.ExecContext(context.Background(),
		`UPDATE sessions SET status = ? WHERE id = ?`, string(status), sessionID); err != nil {
		t.Fatalf("update session %s status: %v", sessionID, err)
	}
}

func TestResolveActiveSessionFollowsCompression(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	seedAdminSession(t, store, "conv-resolve", "sess-parent", model.ConversationCLI,
		model.SourceCLI, adminStarted(1), "")
	if err := store.BindSession(ctx, Binding{
		SessionKey:      "cli:local:resolve",
		ConversationID:  "conv-resolve",
		ActiveSessionID: "sess-parent",
		UpdatedAt:       adminStarted(1),
	}); err != nil {
		t.Fatalf("bind session: %v", err)
	}

	byID, err := store.ResolveActiveSession(ctx, "sess-parent")
	if err != nil {
		t.Fatalf("resolve by id: %v", err)
	}
	if byID.SessionID != "sess-parent" || byID.StableSessionID != "sess-parent" ||
		byID.ConversationID != "conv-resolve" || byID.SessionKey != "cli:local:resolve" ||
		!byID.Active || byID.Status != model.SessionActive {
		t.Fatalf("resolve by id = %+v", byID)
	}
	byKey, err := store.ResolveActiveSession(ctx, "cli:local:resolve")
	if err != nil {
		t.Fatalf("resolve by key: %v", err)
	}
	if byKey.SessionID != byID.SessionID || byKey.SessionKey != byID.SessionKey {
		t.Fatalf("resolve by key = %+v, want %+v", byKey, byID)
	}

	// Compression retires the parent and creates the child segment. A binding
	// still left on the compressed parent must follow the active child.
	updateSessionStatus(t, store, "sess-parent", model.SessionEnded)
	seedAdminSession(t, store, "conv-resolve", "sess-child", model.ConversationCLI,
		model.SourceCLI, adminStarted(2), "sess-parent")
	child, err := store.ResolveActiveSession(ctx, "sess-parent")
	if err != nil {
		t.Fatalf("resolve compressed parent: %v", err)
	}
	if child.SessionID != "sess-child" || child.StableSessionID != "sess-parent" ||
		child.ConversationID != "conv-resolve" || !child.Active ||
		child.SessionKey != "cli:local:resolve" {
		t.Fatalf("resolve compressed parent = %+v", child)
	}
	childByKey, err := store.ResolveActiveSession(ctx, "cli:local:resolve")
	if err != nil {
		t.Fatalf("resolve stale binding key: %v", err)
	}
	if childByKey.SessionID != "sess-child" || childByKey.StableSessionID != "sess-parent" ||
		childByKey.SessionKey != "cli:local:resolve" {
		t.Fatalf("resolve stale binding key = %+v", childByKey)
	}
	childByStable, err := store.ResolveActiveSession(ctx, "sess-parent")
	if err != nil {
		t.Fatalf("resolve stable id: %v", err)
	}
	if childByStable.SessionID != "sess-child" || childByStable.StableSessionID != "sess-parent" {
		t.Fatalf("resolve stable id = %+v", childByStable)
	}
	childByConversation, err := store.ResolveActiveSession(ctx, "conv-resolve")
	if err != nil {
		t.Fatalf("resolve conversation id: %v", err)
	}
	if childByConversation.SessionID != "sess-child" ||
		childByConversation.StableSessionID != "sess-parent" ||
		childByConversation.SessionKey != "cli:local:resolve" {
		t.Fatalf("resolve conversation id = %+v", childByConversation)
	}
	// The runtime refreshes the binding when it reopens the key.
	if err := store.BindSession(ctx, Binding{
		SessionKey:      "cli:local:resolve",
		ConversationID:  "conv-resolve",
		ActiveSessionID: "sess-child",
		UpdatedAt:       adminStarted(2),
	}); err != nil {
		t.Fatalf("rebind session: %v", err)
	}

	// An interrupted segment stays attachable; the runtime reactivates it.
	updateSessionStatus(t, store, "sess-child", model.SessionInterrupted)
	interrupted, err := store.ResolveActiveSession(ctx, "cli:local:resolve")
	if err != nil {
		t.Fatalf("resolve interrupted: %v", err)
	}
	if interrupted.SessionID != "sess-child" || interrupted.StableSessionID != "sess-parent" ||
		interrupted.Active || interrupted.Status != model.SessionInterrupted {
		t.Fatalf("resolve interrupted = %+v", interrupted)
	}

	// A terminated conversation cannot be attached.
	updateSessionStatus(t, store, "sess-child", model.SessionEnded)
	if _, err := store.ResolveActiveSession(ctx, "cli:local:resolve"); !model.IsCode(err, model.CodeConflict) {
		t.Fatalf("resolve ended error = %v, want conflict", err)
	}
	if _, err := store.ResolveActiveSession(ctx, "sess-missing"); !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("resolve missing error = %v, want not found", err)
	}
	if _, err := store.ResolveActiveSession(ctx, "  "); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("resolve empty error = %v, want invalid input", err)
	}
	if stable, err := store.StableSessionID(ctx, "conv-resolve"); err != nil || stable != "sess-parent" {
		t.Fatalf("StableSessionID() = %q, %v, want sess-parent", stable, err)
	}
	if _, err := store.StableSessionID(ctx, "  "); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("StableSessionID(empty) error = %v, want invalid input", err)
	}
	if _, err := store.StableSessionID(ctx, "conv-missing"); !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("StableSessionID(missing) error = %v, want not found", err)
	}
	for _, identifier := range []string{"sess-parent", "sess-child", "cli:local:resolve", "conv-resolve"} {
		got, err := store.PublicSessionID(ctx, identifier)
		if err != nil || got != "sess-parent" {
			t.Fatalf("PublicSessionID(%q) = %q, %v, want sess-parent", identifier, got, err)
		}
	}
	if _, err := store.PublicSessionID(ctx, "sess-missing"); !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("PublicSessionID(missing) error = %v, want not found", err)
	}
}

func TestActiveSegmentHelper(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	seedAdminSession(t, store, "conv-helper", "sess-helper-root", model.ConversationCLI,
		model.SourceCLI, adminStarted(1), "")
	updateSessionStatus(t, store, "sess-helper-root", model.SessionEnded)
	seedAdminSession(t, store, "conv-helper", "sess-helper-child", model.ConversationCLI,
		model.SourceCLI, adminStarted(2), "sess-helper-root")
	if err := store.BindSession(ctx, Binding{
		SessionKey: "cli:local:helper", ConversationID: "conv-helper",
		ActiveSessionID: "sess-helper-child", UpdatedAt: adminStarted(2),
	}); err != nil {
		t.Fatalf("bind session: %v", err)
	}
	segment, err := store.ActiveSegment(ctx, "conv-helper")
	if err != nil {
		t.Fatalf("ActiveSegment() error = %v", err)
	}
	if segment.ID != "sess-helper-child" {
		t.Fatalf("ActiveSegment().ID = %q, want sess-helper-child", segment.ID)
	}
}

func TestStableSessionIDForEvent(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	seedAdminSession(t, store, "conv-event", "sess-event-root", model.ConversationCLI,
		model.SourceCLI, adminStarted(1), "")
	updateSessionStatus(t, store, "sess-event-root", model.SessionEnded)
	seedAdminSession(t, store, "conv-event", "sess-event-child", model.ConversationCLI,
		model.SourceCLI, adminStarted(2), "sess-event-root")

	cases := []struct{ sessionID, conversationID, want string }{
		{"sess-event-root", "", "sess-event-root"},
		{"sess-event-child", "", "sess-event-root"},
		{"sess-event-child", "conv-event", "sess-event-root"},
		{"", "conv-event", "sess-event-root"},
	}
	for _, tc := range cases {
		got, err := store.StableSessionIDForEvent(ctx, tc.sessionID, tc.conversationID)
		if err != nil || got != tc.want {
			t.Fatalf("StableSessionIDForEvent(%q,%q) = %q,%v want %q",
				tc.sessionID, tc.conversationID, got, err, tc.want)
		}
	}
	if _, err := store.StableSessionIDForSession(ctx, "sess-missing"); !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("missing session error = %v, want not found", err)
	}
	if _, err := store.StableSessionIDForEvent(ctx, "", ""); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("empty event id error = %v, want invalid input", err)
	}
}

func TestSetSessionModelOnlyOnActiveSegment(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	seedAdminSession(t, store, "conv-model", "sess-model", model.ConversationCLI,
		model.SourceCLI, adminStarted(1), "")

	if err := store.SetSessionModel(ctx, "sess-model", "local/next-model"); err != nil {
		t.Fatalf("SetSessionModel() error = %v", err)
	}
	stored, err := store.GetSession(ctx, "sess-model")
	if err != nil {
		t.Fatalf("GetSession() error = %v", err)
	}
	if stored.Model != "local/next-model" {
		t.Fatalf("model = %q, want local/next-model", stored.Model)
	}

	if err := store.SetSessionModel(ctx, "sess-model", "  "); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("empty model error = %v, want invalid input", err)
	}
	if err := store.SetSessionModel(ctx, "sess-missing", "local/next-model"); !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("missing session error = %v, want not found", err)
	}

	updateSessionStatus(t, store, "sess-model", model.SessionEnded)
	if err := store.SetSessionModel(ctx, "sess-model", "local/next-model"); !model.IsCode(err, model.CodeConflict) {
		t.Fatalf("ended session error = %v, want conflict", err)
	}
}

// seedDeleteFixture builds a parent conversation with a compressed child
// segment, a subagent child conversation, an unrelated conversation, and one
// row in every table the cascade touches. It returns the parent conversation
// id and the binding key.
func seedDeleteFixture(t *testing.T, store *Store) (string, string) {
	t.Helper()
	ctx := context.Background()
	const (
		parentConv = "conv-parent"
		childConv  = "conv-child"
		otherConv  = "conv-other"
		bindingKey = "cli:local:parent"
	)
	seedAdminSession(t, store, parentConv, "sess-parent-1", model.ConversationCLI, model.SourceCLI, adminStarted(1), "")
	seedAdminSession(t, store, parentConv, "sess-parent-2", model.ConversationCLI, model.SourceCLI, adminStarted(2), "sess-parent-1")
	seedAdminSession(t, store, childConv, "sess-child", model.ConversationSubagent, model.SourceSubagent, adminStarted(3), "")
	seedAdminSession(t, store, otherConv, "sess-other", model.ConversationCLI, model.SourceCLI, adminStarted(4), "")

	for key, conversationID := range map[string]string{
		bindingKey:        parentConv,
		"subagent:test":   childConv,
		"cli:local:other": otherConv,
	} {
		active := map[string]string{
			bindingKey:        "sess-parent-2",
			"subagent:test":   "sess-child",
			"cli:local:other": "sess-other",
		}[key]
		if err := store.BindSession(ctx, Binding{
			SessionKey:      key,
			ConversationID:  conversationID,
			ActiveSessionID: active,
			UpdatedAt:       adminStarted(4),
		}); err != nil {
			t.Fatalf("bind %s: %v", key, err)
		}
	}

	if err := store.CreateSubagentJobs(ctx, []model.SubagentJob{{
		ID:                   "job-1",
		ParentConversationID: parentConv,
		BatchID:              "batch-1",
		TaskIndex:            0,
		ChildConversationID:  childConv,
		Goal:                 "summarize",
		Status:               model.SubagentQueued,
		CreatedAt:            adminStarted(3),
	}}); err != nil {
		t.Fatalf("create subagent job: %v", err)
	}
	if _, err := store.db.ExecContext(ctx,
		`UPDATE subagent_jobs SET status = ?, completed_at = ? WHERE id = ?`,
		string(model.SubagentDone), adminStarted(3).Unix(), "job-1"); err != nil {
		t.Fatalf("complete subagent job: %v", err)
	}

	if err := store.RecordUsage(ctx, model.UsageRecord{
		SessionID: "sess-parent-1",
		Usage:     model.Usage{InputTokens: 100, OutputTokens: 40},
		CreatedAt: adminStarted(1),
	}); err != nil {
		t.Fatalf("record usage: %v", err)
	}
	if err := store.RecordUsage(ctx, model.UsageRecord{
		SessionID: "sess-child",
		Usage:     model.Usage{InputTokens: 7, OutputTokens: 3},
		CreatedAt: adminStarted(3),
	}); err != nil {
		t.Fatalf("record child usage: %v", err)
	}
	if err := store.RecordApproval(ctx, model.ApprovalRecord{
		ID:        "approval-1",
		SessionID: "sess-parent-1",
		CreatedAt: adminStarted(1),
	}); err != nil {
		t.Fatalf("record approval: %v", err)
	}
	if err := store.RecordToolAudit(ctx, model.ToolAuditRecord{
		SessionID:  "sess-parent-2",
		ToolCallID: "call-1",
		ToolName:   "terminal",
		Status:     "ok",
		CreatedAt:  adminStarted(2),
	}); err != nil {
		t.Fatalf("record tool audit: %v", err)
	}
	if _, err := store.db.ExecContext(ctx,
		`INSERT INTO cron_runs (id, job_id, session_id, started_at, status) VALUES (?, ?, ?, ?, ?)`,
		"run-1", "job-cron", "sess-parent-1", adminStarted(1).Unix(), "success"); err != nil {
		t.Fatalf("insert cron run: %v", err)
	}
	if _, err := store.db.ExecContext(ctx,
		`INSERT INTO gateway_principals (principal_id, kind, channel, external_id, trust, status, created_at, last_seen_at)
		 VALUES (?, 'external_user', 'telegram', '42', 'untrusted', 'active', ?, ?)`,
		"prin-1", adminStarted(1).Unix(), adminStarted(1).Unix()); err != nil {
		t.Fatalf("insert gateway principal: %v", err)
	}
	if _, err := store.db.ExecContext(ctx,
		`INSERT INTO gateway_bindings (binding_id, channel, peer_id, principal_id, session_key, agent_profile, binding_mode, status, created_at, last_seen_at)
		 VALUES (?, 'telegram', '42', 'prin-1', ?, 'default', 'isolated', 'active', ?, ?)`,
		"bind-1", bindingKey, adminStarted(1).Unix(), adminStarted(1).Unix()); err != nil {
		t.Fatalf("insert gateway binding: %v", err)
	}
	if _, err := store.db.ExecContext(ctx,
		`INSERT INTO gateway_inbox (id, event_id, idempotency_key, direction, kind, channel, session_key, envelope, status, received_at, updated_at)
		 VALUES (?, ?, ?, 'inbound', 'message', 'telegram', ?, '{}', ?, ?, ?)`,
		"gin-1", "evt-1", "idem-1", bindingKey, string(model.GatewayInboxCompleted),
		adminStarted(1).Unix(), adminStarted(1).Unix()); err != nil {
		t.Fatalf("insert gateway inbox: %v", err)
	}
	if _, err := store.db.ExecContext(ctx,
		`INSERT INTO gateway_outbox (id, idempotency_key, event_id, channel, peer_id, session_key, payload, status, created_at, updated_at)
		 VALUES (?, ?, ?, 'telegram', '42', ?, '{}', ?, ?, ?)`,
		"gout-1", "idem-out-1", "evt-out-1", bindingKey, string(model.GatewayOutboxSent),
		adminStarted(1).Unix(), adminStarted(1).Unix()); err != nil {
		t.Fatalf("insert gateway outbox: %v", err)
	}
	if _, err := store.db.ExecContext(ctx,
		`INSERT INTO gateway_events (event_id, type, session_key, summary, created_at)
		 VALUES ('gwe-1', 'gateway.inbound', ?, 'inbound message', ?)`,
		bindingKey, adminStarted(1).Unix()); err != nil {
		t.Fatalf("insert gateway event: %v", err)
	}
	return parentConv, bindingKey
}

func countTableRows(t *testing.T, store *Store, table, column, value string) int {
	t.Helper()
	var count int
	if err := store.db.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM `+table+` WHERE `+column+` = ?`, value).Scan(&count); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return count
}

func TestPreviewAndDeleteSessionCascade(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	parentConv, bindingKey := seedDeleteFixture(t, store)

	preview, err := store.PreviewSessionDelete(ctx, model.SessionDeleteTarget{Session: bindingKey})
	if err != nil {
		t.Fatalf("preview delete: %v", err)
	}
	want := model.SessionDeleteCounts{
		Conversations:   2,
		Sessions:        3,
		Messages:        6,
		UsageEvents:     2,
		SessionBindings: 2,
		GatewayBindings: 1,
		Approvals:       1,
		ToolAudit:       1,
		SubagentJobs:    1,
		CronRunsCleared: 1,
		GatewayInbox:    1,
		GatewayOutbox:   1,
	}
	if preview.Counts != want {
		t.Fatalf("preview counts = %+v, want %+v", preview.Counts, want)
	}
	if preview.TargetConversationID != parentConv || preview.TargetSessionID != "sess-parent-2" {
		t.Fatalf("preview target = %+v", preview)
	}
	if len(preview.ConversationIDs) != 2 || len(preview.SessionIDs) != 3 {
		t.Fatalf("preview ids = %+v", preview)
	}
	// Dry-run must not write anything.
	if got := countTableRows(t, store, "messages", "conversation_id", parentConv); got != 4 {
		t.Fatalf("messages after preview = %d, want 4", got)
	}
	var cronSession string
	if err := store.db.QueryRowContext(ctx,
		`SELECT session_id FROM cron_runs WHERE id = 'run-1'`).Scan(&cronSession); err != nil {
		t.Fatalf("read cron run after preview: %v", err)
	}
	if cronSession != "sess-parent-1" {
		t.Fatalf("cron session after preview = %q", cronSession)
	}

	plan, err := store.DeleteSessionConversation(ctx, model.SessionDeleteTarget{Conversation: parentConv})
	if err != nil {
		t.Fatalf("delete conversation: %v", err)
	}
	if plan.Counts != want {
		t.Fatalf("delete counts = %+v, want %+v", plan.Counts, want)
	}

	for _, check := range []struct {
		table  string
		column string
		value  string
	}{
		{"conversations", "id", parentConv},
		{"conversations", "id", "conv-child"},
		{"sessions", "conversation_id", parentConv},
		{"sessions", "conversation_id", "conv-child"},
		{"messages", "conversation_id", parentConv},
		{"messages", "conversation_id", "conv-child"},
		{"usage_events", "session_id", "sess-parent-1"},
		{"usage_events", "session_id", "sess-child"},
		{"approvals", "session_id", "sess-parent-1"},
		{"tool_audit", "session_id", "sess-parent-2"},
		{"session_bindings", "session_key", bindingKey},
		{"gateway_bindings", "session_key", bindingKey},
		{"gateway_inbox", "session_key", bindingKey},
		{"gateway_outbox", "session_key", bindingKey},
		{"subagent_jobs", "id", "job-1"},
	} {
		if got := countTableRows(t, store, check.table, check.column, check.value); got != 0 {
			t.Fatalf("%s rows for %s=%s = %d, want 0", check.table, check.column, check.value, got)
		}
	}
	// Only the unrelated conversation's two messages may remain in the FTS
	// index; the six cascade messages must be gone via the delete triggers.
	var fts int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages_fts`).Scan(&fts); err != nil {
		t.Fatalf("count FTS rows: %v", err)
	}
	if fts != 2 {
		t.Fatalf("FTS rows after delete = %d, want 2", fts)
	}

	var cronSessionAfter sql.NullString
	if err := store.db.QueryRowContext(ctx,
		`SELECT session_id FROM cron_runs WHERE id = 'run-1'`).Scan(&cronSessionAfter); err != nil {
		t.Fatalf("read cron run after delete: %v", err)
	}
	if cronSessionAfter.Valid {
		t.Fatalf("cron session after delete = %q, want NULL", cronSessionAfter.String)
	}
	// Retained records survive: gateway principals/events and unrelated data.
	if got := countTableRows(t, store, "gateway_principals", "principal_id", "prin-1"); got != 1 {
		t.Fatalf("gateway principals = %d, want 1", got)
	}
	if got := countTableRows(t, store, "gateway_events", "session_key", bindingKey); got != 1 {
		t.Fatalf("gateway events = %d, want 1", got)
	}
	if got := countTableRows(t, store, "messages", "conversation_id", "conv-other"); got != 2 {
		t.Fatalf("unrelated messages = %d, want 2", got)
	}
	if got := countTableRows(t, store, "session_bindings", "session_key", "cli:local:other"); got != 1 {
		t.Fatalf("unrelated binding = %d, want 1", got)
	}
	if _, err := store.DeleteSessionConversation(ctx, model.SessionDeleteTarget{Conversation: parentConv}); !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("second delete error = %v, want not found", err)
	}
	if _, err := store.PreviewSessionDelete(ctx, model.SessionDeleteTarget{}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("empty target error = %v, want invalid input", err)
	}
}

func TestDeleteSessionRefusesActiveJobsAndQueues(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	seedAdminSession(t, store, "conv-p", "sess-p", model.ConversationCLI, model.SourceCLI, adminStarted(1), "")
	seedAdminSession(t, store, "conv-c", "sess-c", model.ConversationSubagent, model.SourceSubagent, adminStarted(2), "")
	if err := store.BindSession(ctx, Binding{
		SessionKey:      "cli:local:p",
		ConversationID:  "conv-p",
		ActiveSessionID: "sess-p",
		UpdatedAt:       adminStarted(1),
	}); err != nil {
		t.Fatalf("bind: %v", err)
	}
	if err := store.CreateSubagentJobs(ctx, []model.SubagentJob{{
		ID:                   "job-active",
		ParentConversationID: "conv-p",
		BatchID:              "batch-x",
		TaskIndex:            0,
		ChildConversationID:  "conv-c",
		Goal:                 "work",
		Status:               model.SubagentQueued,
		CreatedAt:            adminStarted(2),
	}}); err != nil {
		t.Fatalf("create active job: %v", err)
	}
	target := model.SessionDeleteTarget{Conversation: "conv-p"}
	if _, err := store.DeleteSessionConversation(ctx, target); !model.IsCode(err, model.CodeConflict) {
		t.Fatalf("active subagent delete error = %v, want conflict", err)
	}
	if got := countTableRows(t, store, "messages", "conversation_id", "conv-p"); got != 2 {
		t.Fatalf("messages after refused delete = %d, want 2", got)
	}

	if _, err := store.db.ExecContext(ctx,
		`UPDATE subagent_jobs SET status = ?, completed_at = ? WHERE id = ?`,
		string(model.SubagentDone), adminStarted(2).Unix(), "job-active"); err != nil {
		t.Fatalf("complete job: %v", err)
	}
	if _, err := store.db.ExecContext(ctx,
		`INSERT INTO gateway_inbox (id, event_id, idempotency_key, direction, kind, channel, session_key, envelope, status, received_at, updated_at)
		 VALUES ('gin-p', 'evt-p', 'idem-p', 'inbound', 'message', 'telegram', 'cli:local:p', '{}', 'pending', ?, ?)`,
		adminStarted(1).Unix(), adminStarted(1).Unix()); err != nil {
		t.Fatalf("insert pending inbox: %v", err)
	}
	if _, err := store.DeleteSessionConversation(ctx, target); !model.IsCode(err, model.CodeConflict) {
		t.Fatalf("pending inbox delete error = %v, want conflict", err)
	}
	if _, err := store.db.ExecContext(ctx,
		`UPDATE gateway_inbox SET status = ? WHERE id = 'gin-p'`, string(model.GatewayInboxCompleted)); err != nil {
		t.Fatalf("complete inbox: %v", err)
	}
	if _, err := store.db.ExecContext(ctx,
		`INSERT INTO gateway_outbox (id, idempotency_key, event_id, channel, peer_id, session_key, payload, status, created_at, updated_at)
		 VALUES ('gout-p', 'idem-out-p', 'evt-out-p', 'telegram', '7', 'cli:local:p', '{}', 'retry_wait', ?, ?)`,
		adminStarted(1).Unix(), adminStarted(1).Unix()); err != nil {
		t.Fatalf("insert pending outbox: %v", err)
	}
	if _, err := store.DeleteSessionConversation(ctx, target); !model.IsCode(err, model.CodeConflict) {
		t.Fatalf("pending outbox delete error = %v, want conflict", err)
	}
	if got := countTableRows(t, store, "messages", "conversation_id", "conv-p"); got != 2 {
		t.Fatalf("messages after second refusal = %d, want 2", got)
	}

	if _, err := store.db.ExecContext(ctx,
		`UPDATE gateway_outbox SET status = ? WHERE id = 'gout-p'`, string(model.GatewayOutboxSent)); err != nil {
		t.Fatalf("complete outbox: %v", err)
	}
	plan, err := store.DeleteSessionConversation(ctx, target)
	if err != nil {
		t.Fatalf("delete after terminal rows: %v", err)
	}
	if plan.Counts.SubagentJobs != 1 || plan.Counts.GatewayInbox != 1 || plan.Counts.GatewayOutbox != 1 {
		t.Fatalf("counts = %+v", plan.Counts)
	}
}

func TestDeleteSessionRollsBackOnForeignKeyFailure(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	seedAdminSession(t, store, "conv-p", "sess-p", model.ConversationCLI, model.SourceCLI, adminStarted(1), "")
	// An out-of-cascade session still references the target session, so the
	// final session delete violates the self-referencing foreign key and the
	// whole transaction must roll back.
	seedAdminSession(t, store, "conv-u", "sess-u", model.ConversationCLI, model.SourceCLI, adminStarted(2), "sess-p")
	if err := store.RecordApproval(ctx, model.ApprovalRecord{
		ID:        "approval-p",
		SessionID: "sess-p",
		CreatedAt: adminStarted(1),
	}); err != nil {
		t.Fatalf("record approval: %v", err)
	}
	if _, err := store.DeleteSessionConversation(ctx, model.SessionDeleteTarget{Conversation: "conv-p"}); err == nil {
		t.Fatal("delete with blocking foreign key succeeded, want error")
	} else if !model.IsCode(err, model.CodeStore) && !strings.Contains(err.Error(), "FOREIGN KEY") {
		t.Fatalf("delete error = %v, want store/FK error", err)
	}
	for _, check := range []struct {
		table  string
		column string
		value  string
	}{
		{"conversations", "id", "conv-p"},
		{"sessions", "id", "sess-p"},
		{"messages", "session_id", "sess-p"},
		{"approvals", "session_id", "sess-p"},
	} {
		if got := countTableRows(t, store, check.table, check.column, check.value); got == 0 {
			t.Fatalf("%s rows for %s=%s = 0 after rollback, want > 0", check.table, check.column, check.value)
		}
	}
}
