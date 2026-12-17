package kernel

import (
	"testing"
	"time"
)

func TestSessionCacheLimitIdleAndClose(t *testing.T) {
	cache := NewSessionCache[*timedValue](1, time.Second)
	if cache.Limit() != 1 {
		t.Fatal("limit mismatch")
	}
	cache.SetLimit(4)
	cache.SetIdleTimeout(2 * time.Second)
	if cache.Limit() != 4 {
		t.Fatal("limit not updated")
	}
	cache.Put("a", &timedValue{id: "a"})
	if cache.Len() != 1 {
		t.Fatal("put failed")
	}
	cache.Close()
	if !cache.Closed() {
		t.Fatal("cache not closed")
	}
	cache.Close()
}
