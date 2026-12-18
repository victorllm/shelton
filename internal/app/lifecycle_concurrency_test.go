package app

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestSessionRegistryConcurrentEvictionAndClose(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeSessionCacheConfig(t, home, fake.URL, 3, 60)
	runtime := openTestRuntime(t, home)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 8; i++ {
				key := "race:local:" + string(rune('a'+worker)) + "-" + string(rune('0'+i))
				_, _ = runtime.SessionStatus(ctx, key)
				runtime.enforceSessionCap()
			}
		}(worker)
	}
	wg.Wait()
	stats := runtime.sessionStats()
	if stats.Limit != 3 {
		t.Fatalf("cache limit = %d, want 3", stats.Limit)
	}
	// Closing while idle must be idempotent and leave no active sessions.
	if err := runtime.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := runtime.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if runtime.sessionCache().Len() != 0 {
		t.Fatalf("sessions after close = %d", runtime.sessionCache().Len())
	}
}
