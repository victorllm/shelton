package agent

import (
	"testing"

	"shelton/internal/prompt"
)

func TestActiveTurnGuardSerializesAndReleases(t *testing.T) {
	guard := newActiveTurnGuard()
	turnID, release, err := guard.begin("s1")
	if err != nil || turnID == "" {
		t.Fatalf("begin = %q, %v", turnID, err)
	}
	if _, _, err := guard.begin("s1"); err == nil {
		t.Fatal("second concurrent turn was accepted")
	}
	guard.adopt("s1", "s2", turnID)
	release()
	if next, release2, err := guard.begin("s2"); err != nil || next == "" {
		t.Fatalf("begin after release = %q, %v", next, err)
	} else {
		release2()
	}
}

func TestPromptSnapshotCacheStoresPerSession(t *testing.T) {
	cache := newPromptSnapshotCache()
	if _, ok := cache.get("missing"); ok {
		t.Fatal("unexpected snapshot")
	}
	snap := prompt.Snapshot{ContentHash: "hash-1"}
	cache.put("s1", snap)
	got, ok := cache.get("s1")
	if !ok || got.ContentHash != "hash-1" {
		t.Fatalf("get = %+v, %v", got, ok)
	}
}
