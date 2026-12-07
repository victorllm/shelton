package app

import (
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/prompt"
	"shelton/internal/provider"
	"shelton/internal/store/sqlite"
)

func sessionAdminHome(t *testing.T) (string, config.Paths) {
	t.Helper()
	home := t.TempDir()
	body := `config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: "http://127.0.0.1:1"
`
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	paths, err := config.ResolvePaths(config.PathOptions{Home: home})
	if err != nil {
		t.Fatalf("resolve paths: %v", err)
	}
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("ensure dirs: %v", err)
	}
	return home, paths
}

// seedSessionAdminProfile writes one conversation, session, binding, messages
// and usage row directly through the write store.
func seedSessionAdminProfile(t *testing.T, paths config.Paths, secret string) (string, string) {
	t.Helper()
	ctx := context.Background()
	store, err := sqlite.Open(ctx, paths.StateDB())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now().UTC()
	if err := store.CreateConversation(ctx, model.Conversation{
		ID:        "conv-admin",
		Kind:      model.ConversationCLI,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	if err := store.CreateSession(ctx, model.Session{
		ID:             "sess-admin",
		ConversationID: "conv-admin",
		Source:         model.SourceCLI,
		Status:         model.SessionActive,
		StartedAt:      now,
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if _, err := store.AppendMessages(ctx, "sess-admin", []model.Message{
		model.UserMessage("secret marker: " + secret),
		model.AssistantMessage("ack"),
	}); err != nil {
		t.Fatalf("append messages: %v", err)
	}
	if err := store.RecordUsage(ctx, model.UsageRecord{
		SessionID: "sess-admin",
		Usage:     model.Usage{InputTokens: 12, OutputTokens: 4},
		CreatedAt: now,
	}); err != nil {
		t.Fatalf("record usage: %v", err)
	}
	if err := store.BindSession(ctx, sqlite.Binding{
		SessionKey:      "cli:local:admin",
		ConversationID:  "conv-admin",
		ActiveSessionID: "sess-admin",
		UpdatedAt:       now,
	}); err != nil {
		t.Fatalf("bind session: %v", err)
	}
	return "conv-admin", "sess-admin"
}

func TestSessionListShowWorkUnderProfileLock(t *testing.T) {
	home, paths := sessionAdminHome(t)
	seedSessionAdminProfile(t, paths, "list-show")

	lock, err := acquireProfileLock(paths, "test-version")
	if err != nil {
		t.Fatalf("acquire profile lock: %v", err)
	}
	defer func() { _ = lock.Close() }()

	options := SessionCLIOptions{Home: home, Version: "test-version"}
	listed, err := SessionListCLI(context.Background(), options, model.SessionListQuery{Limit: 10})
	if err != nil {
		t.Fatalf("list under lock: %v", err)
	}
	if len(listed.Sessions) != 1 || listed.Sessions[0].ID != "sess-admin" {
		t.Fatalf("listed = %+v", listed.Sessions)
	}
	if len(listed.Sessions[0].SessionKeys) != 1 {
		t.Fatalf("session keys = %v", listed.Sessions[0].SessionKeys)
	}
	detail, err := SessionShowCLI(context.Background(), options, "cli:local:admin")
	if err != nil {
		t.Fatalf("show under lock: %v", err)
	}
	if detail.Session.ID != "sess-admin" || detail.Usage.InputTokens != 12 {
		t.Fatalf("detail = %+v", detail)
	}
}

func TestSessionShowReportsContextEstimate(t *testing.T) {
	home, paths := sessionAdminHome(t)
	snapshot, err := prompt.NewBuilder().Build(prompt.BuildOptions{
		Model: provider.ModelInfo{
			ID:                "test-model",
			ContextWindow:     100000,
			MaxOutputTokens:   8000,
			SupportsTools:     true,
			SupportsStreaming: true,
			Known:             true,
		},
	})
	if err != nil {
		t.Fatalf("build prompt: %v", err)
	}
	encoded, err := snapshot.Encode()
	if err != nil {
		t.Fatalf("encode prompt: %v", err)
	}
	ctx := context.Background()
	store, err := sqlite.Open(ctx, paths.StateDB())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	now := time.Now().UTC()
	if err := store.CreateConversation(ctx, model.Conversation{
		ID: "conv-context", Kind: model.ConversationCLI, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	if err := store.CreateSession(ctx, model.Session{
		ID: "sess-context", ConversationID: "conv-context", Source: model.SourceCLI,
		Status: model.SessionActive, StartedAt: now, PromptSnapshot: encoded,
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if _, err := store.AppendMessages(ctx, "sess-context", []model.Message{
		model.UserMessage("hello"), model.AssistantMessage("hi"),
	}); err != nil {
		t.Fatalf("append messages: %v", err)
	}
	if err := store.BindSession(ctx, sqlite.Binding{
		SessionKey: "cli:local:context", ConversationID: "conv-context",
		ActiveSessionID: "sess-context", UpdatedAt: now,
	}); err != nil {
		t.Fatalf("bind session: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	detail, err := SessionShowCLI(context.Background(), SessionCLIOptions{Home: home}, "cli:local:context")
	if err != nil {
		t.Fatalf("SessionShowCLI: %v", err)
	}
	if detail.Context == nil {
		t.Fatal("context estimate is missing")
	}
	if detail.Context.ContextWindow != 100000 || detail.Context.MaxOutputTokens != 8000 {
		t.Fatalf("context = %+v", detail.Context)
	}
	if detail.Context.EstimatedTokens < snapshot.EstimatedTokens || detail.Context.Percent <= 0 {
		t.Fatalf("context estimate = %+v", detail.Context)
	}
}

func TestSessionSearchWorksUnderProfileLock(t *testing.T) {
	home, paths := sessionAdminHome(t)
	seedSessionAdminProfile(t, paths, "writelockmarker")

	before, err := os.ReadFile(paths.StateDB())
	if err != nil {
		t.Fatalf("read database before search: %v", err)
	}
	beforeSum := sha256.Sum256(before)

	lock, err := acquireProfileLock(paths, "test-version")
	if err != nil {
		t.Fatalf("acquire profile lock: %v", err)
	}
	defer func() { _ = lock.Close() }()

	options := SessionCLIOptions{Home: home, Version: "test-version"}
	err = SessionSearchCLI(context.Background(), options, func(ctx context.Context, service *SessionSearchService) error {
		result, searchErr := service.Search(ctx, model.SessionSearchQuery{
			Query: "writelockmarker",
			Limit: 10,
		})
		if searchErr != nil {
			return searchErr
		}
		if len(result.Hits) != 1 {
			t.Fatalf("hits = %d, want 1", len(result.Hits))
		}
		if result.Hits[0].SessionID != "sess-admin" {
			t.Fatalf("hit session = %q, want sess-admin", result.Hits[0].SessionID)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("search under profile lock: %v", err)
	}

	after, err := os.ReadFile(paths.StateDB())
	if err != nil {
		t.Fatalf("read database after search: %v", err)
	}
	if sha256.Sum256(after) != beforeSum {
		t.Fatal("session search wrote to the database")
	}
	auditFiles, err := filepath.Glob(filepath.Join(paths.LogsDir(), "audit-*.jsonl"))
	if err != nil {
		t.Fatalf("glob audit files: %v", err)
	}
	if len(auditFiles) != 0 {
		t.Fatalf("session search wrote audit files: %v", auditFiles)
	}
}

func TestSessionSearchFailsClosedOnCorruptDatabase(t *testing.T) {
	home, paths := sessionAdminHome(t)
	if err := os.WriteFile(paths.StateDB(), []byte("not a sqlite database"), 0o600); err != nil {
		t.Fatalf("write corrupt database: %v", err)
	}

	options := SessionCLIOptions{Home: home, Version: "test-version"}
	err := SessionSearchCLI(context.Background(), options, func(ctx context.Context, service *SessionSearchService) error {
		_, searchErr := service.Search(ctx, model.SessionSearchQuery{Query: "needle", Limit: 10})
		return searchErr
	})
	if err == nil {
		t.Fatal("search on corrupt database succeeded, want error")
	}
}

func TestSessionDeleteDryRunAndAudit(t *testing.T) {
	home, paths := sessionAdminHome(t)
	seedSessionAdminProfile(t, paths, "delete-audit-marker")
	options := SessionDeleteOptions{
		SessionCLIOptions: SessionCLIOptions{Home: home, Version: "test-version"},
		Target:            model.SessionDeleteTarget{Session: "cli:local:admin"},
		DryRun:            true,
	}

	plan, err := SessionDeleteCLI(context.Background(), options)
	if err != nil {
		t.Fatalf("dry-run delete: %v", err)
	}
	if plan.Counts.Messages != 2 || plan.Counts.UsageEvents != 1 || plan.Counts.SessionBindings != 1 {
		t.Fatalf("dry-run counts = %+v", plan.Counts)
	}
	// Neither data nor audit may be written by a dry run.
	store, err := sqlite.OpenReadOnly(context.Background(), paths.StateDB())
	if err != nil {
		t.Fatalf("open read-only store: %v", err)
	}
	detail, err := store.ShowSession(context.Background(), "cli:local:admin")
	_ = store.Close()
	if err != nil {
		t.Fatalf("show after dry-run: %v", err)
	}
	if detail.Session.MessageCount != 2 {
		t.Fatalf("messages after dry-run = %d", detail.Session.MessageCount)
	}
	auditFiles, err := filepath.Glob(filepath.Join(paths.LogsDir(), "audit-*.jsonl"))
	if err != nil {
		t.Fatalf("glob audit files: %v", err)
	}
	if len(auditFiles) != 0 {
		t.Fatalf("dry-run wrote audit files: %v", auditFiles)
	}

	options.DryRun = false
	plan, err = SessionDeleteCLI(context.Background(), options)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if plan.TargetConversationID != "conv-admin" || plan.Counts.Messages != 2 {
		t.Fatalf("delete plan = %+v", plan)
	}
	store, err = sqlite.OpenReadOnly(context.Background(), paths.StateDB())
	if err != nil {
		t.Fatalf("reopen read-only store: %v", err)
	}
	_, err = store.ShowSession(context.Background(), "sess-admin")
	_ = store.Close()
	if !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("show after delete error = %v, want not found", err)
	}

	events := readAuditEvents(t, paths.LogsDir())
	var deleted *observability.AuditEvent
	for index := range events {
		if events[index].Type == "session.deleted" {
			deleted = &events[index]
		}
	}
	if deleted == nil {
		t.Fatal("missing session.deleted audit event")
	}
	if deleted.ConversationID != "conv-admin" || deleted.SessionID != "sess-admin" {
		t.Fatalf("audit event = %+v", deleted)
	}
	if !strings.Contains(deleted.Detail, "messages=2") {
		t.Fatalf("audit detail = %q, want counts", deleted.Detail)
	}
	raw, err := os.ReadFile(filepath.Join(paths.LogsDir(), "audit-"+time.Now().UTC().Format("2006-01-02")+".jsonl"))
	if err != nil {
		t.Fatalf("read audit file: %v", err)
	}
	if strings.Contains(string(raw), "delete-audit-marker") {
		t.Fatal("audit file contains message text")
	}
}

func TestSessionDeleteRequiresExclusiveLock(t *testing.T) {
	home, paths := sessionAdminHome(t)
	seedSessionAdminProfile(t, paths, "locked-delete")
	lock, err := acquireProfileLock(paths, "test-version")
	if err != nil {
		t.Fatalf("acquire profile lock: %v", err)
	}
	defer func() { _ = lock.Close() }()

	_, err = SessionDeleteCLI(context.Background(), SessionDeleteOptions{
		SessionCLIOptions: SessionCLIOptions{Home: home, Version: "test-version"},
		Target:            model.SessionDeleteTarget{Conversation: "conv-admin"},
	})
	if err == nil {
		t.Fatal("delete under held profile lock succeeded, want conflict")
	}
	store, openErr := sqlite.OpenReadOnly(context.Background(), paths.StateDB())
	if openErr != nil {
		t.Fatalf("open read-only store: %v", openErr)
	}
	detail, showErr := store.ShowSession(context.Background(), "sess-admin")
	_ = store.Close()
	if showErr != nil || detail.Session.ID != "sess-admin" {
		t.Fatalf("conversation changed after refused delete: %v", showErr)
	}
}

func TestSessionExportWritesConversation(t *testing.T) {
	home, paths := sessionAdminHome(t)
	seedSessionAdminProfile(t, paths, "export-marker")
	out := filepath.Join(t.TempDir(), "export")
	result, err := SessionExportCLI(context.Background(), SessionExportOptions{
		SessionCLIOptions: SessionCLIOptions{Home: home}, Out: out,
	}, "cli:local:admin")
	if err != nil {
		t.Fatalf("SessionExportCLI: %v", err)
	}
	if result.Messages != 2 || result.SessionID == "" {
		t.Fatalf("result = %+v", result)
	}
	data, err := os.ReadFile(filepath.Join(out, "session.json"))
	if err != nil || !strings.Contains(string(data), "export-marker") {
		t.Fatalf("session.json = %q err=%v", data, err)
	}
}
