package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"shelton/internal/approval"
)

func TestFileAlwaysGrantStorePersistsExpiryAndRevokes(t *testing.T) {
	dir := t.TempDir()
	store := newFileAlwaysGrantStore(dir)
	grant := approval.AlwaysGrant{Hash: "hash-only", ExpiresAt: time.Now().UTC().Add(time.Hour)}
	if err := store.Add(context.Background(), grant); err != nil {
		t.Fatalf("Add: %v", err)
	}
	loaded, err := store.Load(context.Background())
	if err != nil || len(loaded) != 1 || loaded[0].Hash != grant.Hash {
		t.Fatalf("Load = %+v err=%v", loaded, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "approval-always-grants.json"))
	if err != nil {
		t.Fatalf("read grant file: %v", err)
	}
	if string(raw) == "" || string(raw) == "chmod 777 file" {
		t.Fatalf("unexpected grant file content: %q", raw)
	}
	info, err := os.Stat(filepath.Join(dir, "approval-always-grants.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("grant file mode = %v err=%v", info, err)
	}
	if err := store.Revoke(context.Background(), grant.Hash); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	loaded, err = store.Load(context.Background())
	if err != nil || len(loaded) != 0 {
		t.Fatalf("Load after revoke = %+v err=%v", loaded, err)
	}
}
