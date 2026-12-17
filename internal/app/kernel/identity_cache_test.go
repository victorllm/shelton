package kernel

import "testing"

func TestBoundedIDCacheDoesNotGrowWithoutBound(t *testing.T) {
	cache := NewBoundedIDCache(3)
	for _, key := range []string{"a", "b", "c", "d", "e"} {
		cache.Set(key, "id-"+key)
	}
	if got := cache.Len(); got > 3 {
		t.Fatalf("cache len = %d, want <= 3", got)
	}
	cache.Delete("e")
	if _, ok := cache.Get("e"); ok {
		t.Fatal("deleted key remained in cache")
	}
}
