package kernel

import (
	"testing"
	"time"
)

func TestSessionCacheSupervisorStatsAndEviction(t *testing.T) {
	cache := NewSessionCache[*timedValue](1, time.Hour)
	sup := NewSessionCacheSupervisor(cache)
	cache.Put("a", &timedValue{id: "a", evictable: true})
	stats, ok := sup.Stats()
	if !ok || stats.Active != 1 || stats.Limit != 1 {
		t.Fatalf("stats = %+v ok=%v", stats, ok)
	}
	closing, _, _ := sup.Evict(time.Now().Add(2*time.Hour), false, "", func(v *timedValue) bool { return v.evictable })
	if len(closing) != 1 {
		t.Fatalf("closing = %+v", closing)
	}
	sup.StopReaper()
}
