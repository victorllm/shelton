package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"shelton/internal/approval"
)

func TestFileSessionGrantStorePersistsHashes(t *testing.T) {
	dir := t.TempDir()
	store := newFileSessionGrantStore(dir)
	grant := approval.SessionGrant{SessionID: "sess-1", GrantHash: "abcdef0123456789", CreatedAt: "2026-12-08T00:00:00Z"}
	if err := store.Add(context.Background(), grant); err != nil {
		t.Fatalf("Add: %v", err)
	}
	loaded, err := store.Load(context.Background())
	if err != nil || len(loaded) != 1 || loaded[0] != grant {
		t.Fatalf("Load = %+v err=%v", loaded, err)
	}
	info, err := os.Stat(filepath.Join(dir, "approval-session-grants.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("grant file mode = %v err=%v", info, err)
	}
}
