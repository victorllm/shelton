package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

func TestRuntimeBackgroundCompactsGatewaySession(t *testing.T) {
	testRuntimeBackgroundCompacts(t, model.ConversationGateway, model.SourceGateway, "gw:webhook:private:background")
}

func TestRuntimeBackgroundCompactsCLISession(t *testing.T) {
	testRuntimeBackgroundCompacts(t, model.ConversationCLI, model.SourceCLI, "cli:local:background")
}

func testRuntimeBackgroundCompacts(t *testing.T, kind model.ConversationKind, source model.Source, key string) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	content := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
  max_output_tokens: 500
  metadata:
    local/test-model:
      context_window: 100000
      max_output_tokens: 500
context:
  gateway_threshold: 0.05
providers:
  local:
    type: openai_chat
    base_url: %q
`, fake.URL)
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	ctx := context.Background()
	store, err := sqlite.Open(ctx, filepath.Join(home, "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	now := time.Now().UTC()
	const (
		conversationID = "conv-background"
		sessionID      = "sess-background"
	)
	if err := store.CreateConversation(ctx, model.Conversation{
		ID: conversationID, Kind: kind, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	if err := store.CreateSession(ctx, model.Session{
		ID: sessionID, ConversationID: conversationID, Source: source,
		Status: model.SessionActive, StartedAt: now,
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	messages := make([]model.Message, 0, 12)
	for i := 0; i < 12; i++ {
		messages = append(messages, model.UserMessage(fmt.Sprintf("old question %d", i)))
		messages = append(messages, model.AssistantMessage(fmt.Sprintf("old answer %d", i)))
	}
	if _, err := store.AppendMessages(ctx, sessionID, messages); err != nil {
		t.Fatalf("append history: %v", err)
	}
	if err := store.BindSession(ctx, sqlite.Binding{
		SessionKey: key, ConversationID: conversationID,
		ActiveSessionID: sessionID, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("bind session: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close seed store: %v", err)
	}

	runtime := openTestRuntime(t, home)
	if _, err := runtime.Submit(ctx, key, "new question", false); err != nil {
		t.Fatalf("Submit: %v", err)
	}

	var active model.Session
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		current, err := runtime.store.ActiveSession(ctx, conversationID)
		if err == nil && current.ID != sessionID {
			active = current
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if active.ID == "" {
		t.Fatal("background compaction did not create a child segment")
	}
	stored, err := runtime.store.GetSession(ctx, active.ID)
	if err != nil {
		t.Fatalf("get child session: %v", err)
	}
	if stored.Metadata[model.SessionMetadataCacheInvalidationCause] != "background" {
		t.Fatalf("child metadata = %+v, want background compaction", stored.Metadata)
	}
}
