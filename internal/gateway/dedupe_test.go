package gateway

import (
	"strconv"
	"testing"
	"time"
)

func TestDedupeBasics(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	dedupe := NewDedupe(time.Minute, 2)
	if dedupe.Seen("a", now) {
		t.Fatal("first sighting reported as duplicate")
	}
	if !dedupe.Seen("a", now.Add(time.Second)) {
		t.Fatal("second sighting was not a duplicate")
	}
	if dedupe.Seen("a", now.Add(2*time.Minute)) {
		t.Fatal("sighting after TTL reported as duplicate")
	}
	if dedupe.Seen("", now) {
		t.Fatal("empty key reported as duplicate")
	}
}

func TestDedupeForgetAllowsRetry(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	dedupe := NewDedupe(time.Hour, 8)
	if dedupe.Seen("key", now) {
		t.Fatal("first Seen reported duplicate")
	}
	if !dedupe.Seen("key", now) {
		t.Fatal("second Seen did not report duplicate")
	}
	dedupe.Forget("key")
	if dedupe.Seen("key", now) {
		t.Fatal("Seen after Forget reported duplicate")
	}
	dedupe.Forget("")
	dedupe.Forget("never-seen")
}

func TestDedupeBounded(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	dedupe := NewDedupe(time.Hour, 4)
	for i := 0; i < 100; i++ {
		dedupe.Seen("key-"+strconv.Itoa(i), now)
	}
	dedupe.mu.Lock()
	entries := len(dedupe.entries)
	order := len(dedupe.order)
	dedupe.mu.Unlock()
	if entries > 4 {
		t.Errorf("entries = %d, want <= 4", entries)
	}
	if order > 8 {
		t.Errorf("order = %d, want <= 8", order)
	}
}

func TestDedupeRepeatedKeyDoesNotGrowOrder(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	dedupe := NewDedupe(time.Second, 2)
	for i := 0; i < 100; i++ {
		dedupe.Seen("same", now.Add(time.Duration(i)*2*time.Second))
	}
	dedupe.mu.Lock()
	order := len(dedupe.order)
	entries := len(dedupe.entries)
	dedupe.mu.Unlock()
	if order > 4 {
		t.Errorf("order grew to %d for one repeated key", order)
	}
	if entries != 1 {
		t.Errorf("entries = %d, want 1", entries)
	}
}
