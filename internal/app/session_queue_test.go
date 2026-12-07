package app

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

func TestRuntimeRestoresDurableQueue(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeChatConfig(t, home, fake.URL)
	ctx := context.Background()
	store, err := sqlite.Open(ctx, filepath.Join(home, "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	now := time.Now().UTC()
	const (
		conversationID = "conv-durable"
		sessionID      = "sess-durable"
		key            = "cli:local:durable"
	)
	if err := store.CreateConversation(ctx, model.Conversation{
		ID: conversationID, Kind: model.ConversationCLI, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	if err := store.CreateSession(ctx, model.Session{
		ID: sessionID, ConversationID: conversationID, Source: model.SourceCLI,
		Status: model.SessionActive, StartedAt: now,
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := store.BindSession(ctx, sqlite.Binding{
		SessionKey: key, ConversationID: conversationID, ActiveSessionID: sessionID, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("bind: %v", err)
	}
	if err := store.EnqueueSessionMessage(ctx, model.SessionQueueMessage{
		ID: "q-restore", SessionKey: key, ConversationID: conversationID,
		Text: "queued before restart", Source: "cli", State: model.SessionQueueQueued,
		Priority: 50, CreatedAt: now,
	}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close seed store: %v", err)
	}

	runtime := openTestRuntime(t, home)
	if _, err := runtime.SessionStatus(ctx, key); err != nil {
		t.Fatalf("SessionStatus: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		messages, err := runtime.store.Messages(ctx, sessionID)
		if err == nil {
			for _, message := range messages {
				if strings.Contains(message.Text(), "queued before restart") {
					return
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("durable queued message was not restored and executed")
}
