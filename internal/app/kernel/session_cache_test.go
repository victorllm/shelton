package kernel

import (
	"testing"
	"time"
)

type timedValue struct {
	id        string
	lastUsed  time.Time
	evictable bool
}

func (v *timedValue) LastUsed() time.Time { return v.lastUsed }
func (v *timedValue) Touch(at time.Time)  { v.lastUsed = at }
func (v *timedValue) String() string      { return v.id }

func TestCacheLRUCapAndProtection(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	cache := NewSessionCache[*timedValue](1, time.Hour)
	a := &timedValue{id: "a", evictable: true}
	b := &timedValue{id: "b", evictable: true}
	cache.Put("a", a)
	cache.Put("b", b)
	cache.SetLastUsed("a", now)
	cache.SetLastUsed("b", now.Add(time.Second))
	closing, stats, warn := cache.Evict(now.Add(3*time.Second), false, "", func(v *timedValue) bool { return v.evictable })
	if len(closing) != 1 || closing[0].id != "a" || stats.Active != 1 || warn {
		t.Fatalf("closing=%v stats=%+v warn=%v", closing, stats, warn)
	}
	// A protected entry is never evicted; two protected entries stay over cap
	// and emit the warning only once.
	cache.Put("c", &timedValue{id: "c", evictable: false})
	cache.Put("d", &timedValue{id: "d", evictable: false})
	closing, stats, warn = cache.Evict(now.Add(4*time.Second), false, "", func(v *timedValue) bool { return v.evictable })
	if len(closing) != 1 || closing[0].id != "b" || stats.Active != 2 || !stats.OverCap || !warn {
		t.Fatalf("protected over cap = %v stats=%+v warn=%v", closing, stats, warn)
	}
	if _, _, warn = cache.Evict(now.Add(5*time.Second), false, "", func(v *timedValue) bool { return v.evictable }); warn {
		t.Fatal("over-cap warning repeated")
	}
}

func TestCacheIdleEvictionAndDeletingMarkers(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	cache := NewSessionCache[*timedValue](4, 10*time.Minute)
	old := &timedValue{id: "old", lastUsed: now.Add(-20 * time.Minute), evictable: true}
	fresh := &timedValue{id: "fresh", lastUsed: now, evictable: true}
	cache.Put("old", old)
	cache.Put("fresh", fresh)
	cache.SetLastUsed("fresh", now)
	closing, stats, _ := cache.Evict(now, true, "", func(v *timedValue) bool { return v.evictable })
	if len(closing) != 1 || closing[0].id != "old" || stats.Active != 1 {
		t.Fatalf("idle eviction = %v stats=%+v", closing, stats)
	}
	if !cache.MarkDeleting("fresh") || cache.MarkDeleting("fresh") || !cache.IsDeleting("fresh") {
		t.Fatal("deletion marker semantics broken")
	}
	cache.ClearDeleting("fresh")
	if cache.IsDeleting("fresh") {
		t.Fatal("deletion marker was not cleared")
	}
	if cache.DeleteIfEqual("fresh", fresh) == false {
		t.Fatal("DeleteIfEqual failed for current value")
	}
	if cache.Len() != 0 {
		t.Fatalf("len = %d, want 0", cache.Len())
	}
}

func TestCacheCloseAndReaper(t *testing.T) {
	now := time.Now().UTC()
	cache := NewSessionCache[*timedValue](8, time.Millisecond)
	value := &timedValue{id: "x", lastUsed: now.Add(-time.Hour), evictable: true}
	cache.Put("x", value)
	evicted := make(chan []*timedValue, 1)
	stop := cache.StartReaper(time.Millisecond, func(v *timedValue) bool { return v.evictable },
		func(values []*timedValue) { evicted <- values }, nil)
	select {
	case values := <-evicted:
		if len(values) != 1 || values[0].id != "x" {
			t.Fatalf("evicted = %v", values)
		}
	case <-time.After(time.Second):
		t.Fatal("reaper did not evict")
	}
	stop()
	remaining := cache.Close()
	if len(remaining) != 0 || !cache.Closed() {
		t.Fatalf("remaining=%v closed=%v", remaining, cache.Closed())
	}
}

func TestSessionCacheDeletionMarkerHelpers(t *testing.T) {
	cache := NewSessionCache[*timedValue](2, time.Hour)
	value := &timedValue{id: "x"}
	cache.Put("x", value)
	if !cache.MarkDeleting("x") || !cache.IsDeleting("x") {
		t.Fatal("deleting marker not set")
	}
	if !cache.DeleteIfEqual("x", value) {
		t.Fatal("DeleteIfEqual did not remove value")
	}
	cache.ClearDeleting("x")
	if cache.IsDeleting("x") || cache.Len() != 0 {
		t.Fatalf("cache state after delete: len=%d deleting=%v", cache.Len(), cache.IsDeleting("x"))
	}
}
