package sqlite

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"shelton/internal/model"
)

func TestStoreBackupCreatesConsistentSnapshot(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := Open(ctx, filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer func() { _ = store.Close() }()

	now := time.Unix(1_700_000_000, 0).UTC()
	conversation := model.Conversation{
		ID:        "conv-backup",
		Kind:      model.ConversationCLI,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.CreateConversation(ctx, conversation); err != nil {
		t.Fatalf("CreateConversation() error = %v", err)
	}
	session := model.Session{
		ID:             "sess-backup",
		ConversationID: conversation.ID,
		Source:         model.SourceCLI,
		Model:          "test-model",
		Status:         model.SessionActive,
		StartedAt:      now,
	}
	if err := store.CreateSession(ctx, session); err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	if _, err := store.AppendMessage(ctx, session.ID, model.UserMessage("snapshot me")); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}

	dest := filepath.Join(t.TempDir(), "snapshot.db")
	if err := store.Backup(ctx, dest); err != nil {
		t.Fatalf("Backup() error = %v", err)
	}
	info, err := os.Stat(dest)
	if err != nil {
		t.Fatalf("stat snapshot: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("snapshot mode = %o, want 600", info.Mode().Perm())
	}
	snapshot, err := Inspect(ctx, dest)
	if err != nil {
		t.Fatalf("Inspect() error = %v", err)
	}
	if snapshot.SchemaVersion == 0 {
		t.Error("snapshot schema version = 0")
	}
	if snapshot.WALBytes != 0 {
		t.Errorf("snapshot WAL bytes = %d, want 0 (VACUUM INTO has no sidecars)", snapshot.WALBytes)
	}

	readOnly, err := OpenReadOnly(ctx, dest)
	if err != nil {
		t.Fatalf("OpenReadOnly() error = %v", err)
	}
	defer func() { _ = readOnly.Close() }()
	messages, err := readOnly.Messages(ctx, session.ID)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if len(messages) != 1 || messages[0].Text() != "snapshot me" {
		t.Fatalf("snapshot messages = %#v", messages)
	}

	if err := store.Backup(ctx, dest); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("Backup() over existing file error = %v, want INVALID_INPUT", err)
	}
}

func TestStoreBackupRejectsEmptyDestination(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer func() { _ = store.Close() }()
	if err := store.Backup(ctx, " "); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("Backup() error = %v, want INVALID_INPUT", err)
	}
}
