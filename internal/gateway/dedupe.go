package gateway

import (
	"sync"
	"time"
)

// Dedupe remembers recently seen platform message ids. It is bounded in both
// age and size so a busy or hostile chat cannot grow memory without limit.
type Dedupe struct {
	mu      sync.Mutex
	ttl     time.Duration
	max     int
	entries map[string]time.Time
	order   []string
}

// NewDedupe creates a dedupe set. A non-positive ttl defaults to 10 minutes
// and a non-positive max defaults to 1024 entries.
func NewDedupe(ttl time.Duration, max int) *Dedupe {
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	if max <= 0 {
		max = 1024
	}
	return &Dedupe{ttl: ttl, max: max, entries: make(map[string]time.Time)}
}

// Seen reports whether key was already observed and records it otherwise.
func (d *Dedupe) Seen(key string, now time.Time) bool {
	if d == nil || key == "" {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if seenAt, ok := d.entries[key]; ok {
		if now.Sub(seenAt) < d.ttl {
			return true
		}
		delete(d.entries, key)
	}
	d.entries[key] = now
	d.order = append(d.order, key)
	d.evictLocked(now)
	return false
}

// Forget removes key so a failed delivery can be retried. It is a no-op for a
// key that was never seen. Stale order entries are ignored by eviction.
func (d *Dedupe) Forget(key string) {
	if d == nil || key == "" {
		return
	}
	d.mu.Lock()
	delete(d.entries, key)
	d.mu.Unlock()
}

func (d *Dedupe) evictLocked(now time.Time) {
	// The order slice can contain stale ids after a key expires and is seen
	// again, so compact whenever it grows well past the entry bound.
	if len(d.order) <= 2*d.max && len(d.entries) <= d.max {
		return
	}
	// Build newest-first so one key can appear only once even if it was
	// re-recorded after expiring; duplicates would otherwise grow without bound.
	seen := make(map[string]struct{}, len(d.order))
	kept := make([]string, 0, len(d.order))
	for i := len(d.order) - 1; i >= 0; i-- {
		key := d.order[i]
		if _, duplicate := seen[key]; duplicate {
			continue
		}
		seen[key] = struct{}{}
		seenAt, ok := d.entries[key]
		if !ok {
			continue
		}
		if now.Sub(seenAt) >= d.ttl {
			delete(d.entries, key)
			continue
		}
		kept = append(kept, key)
	}
	for left, right := 0, len(kept)-1; left < right; left, right = left+1, right-1 {
		kept[left], kept[right] = kept[right], kept[left]
	}
	d.order = kept
	for len(d.entries) > d.max && len(d.order) > 0 {
		key := d.order[0]
		d.order = d.order[1:]
		delete(d.entries, key)
	}
}
