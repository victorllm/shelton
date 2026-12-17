package kernel

import (
	"testing"
	"time"
)

func TestSessionCacheReaperStopAndEntriesCopy(t *testing.T) {
	cache := NewSessionCache[*timedValue](2, time.Hour)
	cache.Put("a", &timedValue{id: "a"})
	entries := cache.Entries()
	if len(entries) != 1 || entries[0].Key != "a" {
		t.Fatalf("entries = %+v", entries)
	}
	entries[0].Key = "mutated"
	if again := cache.Entries(); again[0].Key != "a" {
		t.Fatalf("entries not isolated: %+v", again)
	}
}
