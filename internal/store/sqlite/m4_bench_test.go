package sqlite

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"shelton/internal/model"
)

// m4BenchFixture builds 100 sessions with 10 messages each so the search
// benchmarks exercise FTS, trigram and LIKE paths on a realistically sized
// database rather than a single row.
func m4BenchFixture(b *testing.B) (*Store, context.Context) {
	b.Helper()
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(b.TempDir(), "state.db"))
	if err != nil {
		b.Fatalf("open store: %v", err)
	}
	b.Cleanup(func() { _ = store.Close() })

	base := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	for sessionIndex := 0; sessionIndex < 100; sessionIndex++ {
		conversationID := fmt.Sprintf("conv-m4-%03d", sessionIndex)
		sessionID := fmt.Sprintf("sess-m4-%03d", sessionIndex)
		if err := store.CreateConversation(ctx, model.Conversation{
			ID:        conversationID,
			Kind:      model.ConversationCLI,
			CreatedAt: base,
			UpdatedAt: base,
		}); err != nil {
			b.Fatalf("create conversation: %v", err)
		}
		if err := store.CreateSession(ctx, model.Session{
			ID:             sessionID,
			ConversationID: conversationID,
			Source:         model.SourceCLI,
			Model:          "test-model",
			Status:         model.SessionActive,
			StartedAt:      base,
		}); err != nil {
			b.Fatalf("create session: %v", err)
		}
		messages := make([]model.Message, 0, 10)
		for messageIndex := 0; messageIndex < 10; messageIndex++ {
			text := fmt.Sprintf(
				"database migration plan %d for tenant %d; 数据库迁移计划 第%d步",
				messageIndex, sessionIndex, messageIndex)
			role := model.RoleUser
			if messageIndex%2 == 1 {
				role = model.RoleAssistant
			}
			message := model.Message{Role: role, CreatedAt: base.Add(time.Duration(messageIndex) * time.Minute)}
			message.Content = []model.ContentPart{model.TextPart(text)}
			messages = append(messages, message)
		}
		if _, err := store.AppendMessages(ctx, sessionID, messages); err != nil {
			b.Fatalf("append messages: %v", err)
		}
	}
	return store, ctx
}

func BenchmarkM4SearchASCII(b *testing.B) {
	store, ctx := m4BenchFixture(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := store.SearchSessionMessages(ctx, model.SessionSearchQuery{
			Query: "database migration", Limit: 20, Context: 1,
		}); err != nil {
			b.Fatalf("search: %v", err)
		}
	}
}

func BenchmarkM4SearchCJKTrigram(b *testing.B) {
	store, ctx := m4BenchFixture(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := store.SearchSessionMessages(ctx, model.SessionSearchQuery{
			Query: "数据库迁移", Limit: 20, Context: 1,
		}); err != nil {
			b.Fatalf("search: %v", err)
		}
	}
}

func BenchmarkM4SearchShortCJKLike(b *testing.B) {
	store, ctx := m4BenchFixture(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := store.SearchSessionMessages(ctx, model.SessionSearchQuery{
			Query: "迁移", Limit: 20,
		}); err != nil {
			b.Fatalf("search: %v", err)
		}
	}
}

// TestM4SQLiteWriteLatency records the local P95 append latency against the
// design target of 5 ms. It logs the measured value and only fails on a gross
// regression so it stays useful on shared CI machines.
func TestM4SQLiteWriteLatency(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.CreateConversation(ctx, model.Conversation{
		ID: "conv-m4-write", Kind: model.ConversationCLI,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	if err := store.CreateSession(ctx, model.Session{
		ID: "sess-m4-write", ConversationID: "conv-m4-write",
		Source: model.SourceCLI, Status: model.SessionActive, StartedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}

	const samples = 200
	latencies := make([]time.Duration, 0, samples)
	for i := 0; i < samples; i++ {
		start := time.Now()
		if _, err := store.AppendMessage(ctx, "sess-m4-write",
			model.UserMessage(fmt.Sprintf("write latency sample %d", i))); err != nil {
			t.Fatalf("append message: %v", err)
		}
		latencies = append(latencies, time.Since(start))
	}
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	p50 := latencies[(samples*50)/100]
	p95 := latencies[(samples*95)/100]
	t.Logf("SQLite append latency: p50=%s p95=%s (target p95 < 5ms)", p50, p95)
	if p95 > 50*time.Millisecond {
		t.Errorf("p95 append latency = %s, want < 50ms", p95)
	}
}

// TestM4SQLiteDiskFull fails writes with SQLITE_FULL by lowering
// max_page_count, then verifies the store reports a typed error and recovers
// once space is available again. This exercises the same SQLite error path an
// ENOSPC disk produces without requiring a privileged mount.
func TestM4SQLiteDiskFull(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())

	var pageCount, configuredMax int
	if err := store.db.QueryRowContext(ctx, "PRAGMA page_count").Scan(&pageCount); err != nil {
		t.Fatalf("read page_count: %v", err)
	}
	if err := store.db.QueryRowContext(ctx, "PRAGMA max_page_count").Scan(&configuredMax); err != nil {
		t.Fatalf("read max_page_count: %v", err)
	}
	if pageCount < 1 {
		t.Fatalf("page_count = %d", pageCount)
	}
	limit := pageCount + 2
	if limit >= configuredMax {
		limit = pageCount + 1
	}
	if _, err := store.db.ExecContext(ctx, fmt.Sprintf("PRAGMA max_page_count = %d", limit)); err != nil {
		t.Fatalf("lower max_page_count: %v", err)
	}

	payload := strings.Repeat("x", 8192)
	var writeErr error
	for i := 0; i < 200; i++ {
		_, writeErr = store.AppendMessage(ctx, testSession().ID,
			model.UserMessage(fmt.Sprintf("%d %s", i, payload)))
		if writeErr != nil {
			break
		}
	}
	if writeErr == nil {
		t.Fatal("writes kept succeeding under a two-page limit")
	}
	if !model.IsCode(writeErr, model.CodeStore) {
		t.Fatalf("write error = %v, want store error", writeErr)
	}
	t.Logf("disk-full write error: %v", writeErr)

	if _, err := store.db.ExecContext(ctx, fmt.Sprintf("PRAGMA max_page_count = %d", configuredMax)); err != nil {
		t.Fatalf("restore max_page_count: %v", err)
	}
	stored, err := store.AppendMessage(ctx, testSession().ID,
		model.UserMessage("write after freeing space"))
	if err != nil {
		t.Fatalf("append after recovery: %v", err)
	}
	if stored.ID == "" {
		t.Fatal("append after recovery returned an empty message")
	}
	if err := store.checkIntegrity(ctx); err != nil {
		t.Fatalf("integrity after recovery: %v", err)
	}
}

// TestM4CorruptDatabaseFailsClosed verifies Open refuses a corrupt database
// and leaves the file untouched so an operator can restore or repair it.
func TestM4CorruptDatabaseFailsClosed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	garbage := bytes.Repeat([]byte("this is not a sqlite database\n"), 64)
	if err := os.WriteFile(path, garbage, 0o600); err != nil {
		t.Fatalf("write corrupt database: %v", err)
	}
	if _, err := Open(context.Background(), path); err == nil {
		t.Fatal("Open(corrupt database) succeeded")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read corrupt database: %v", err)
	}
	if !bytes.Equal(after, garbage) {
		t.Fatal("Open modified the corrupt database; recovery must preserve it")
	}
}
