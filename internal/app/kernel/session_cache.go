// Package sessionregistry owns the runtime's resident session cache: LRU
// ordering, soft capacity enforcement, idle eviction, deletion markers and the
// background reaper. It is deliberately independent of the concrete runtime
// session type so it can be unit-tested in isolation.
package kernel

import (
	"sort"
	"sync"
	"time"
)

// Timed is implemented by cache values that expose their last-use timestamp.
type Timed interface {
	LastUsed() time.Time
	Touch(time.Time)
}

// SessionCacheEntry is one keyed cache snapshot.
type SessionCacheEntry[T any] struct {
	Key   string
	Value T
}

// SessionRegistryStats reports cache capacity and eviction counters without exposing keys.
type SessionRegistryStats struct {
	Active    int
	Limit     int
	Evictions uint64
	OverCap   bool
}

// SessionCache is a bounded LRU cache with explicit deletion markers. All methods are
// safe for concurrent use.
type SessionCache[T Timed] struct {
	mu            sync.Mutex
	entries       map[string]T
	limit         int
	idleTimeout   time.Duration
	evictions     uint64
	overCapWarned bool
	deleting      map[string]struct{}
	closed        bool
}

// New creates a cache. Non-positive limits select the documented defaults.
func NewSessionCache[T Timed](limit int, idleTimeout time.Duration) *SessionCache[T] {
	if limit <= 0 {
		limit = 128
	}
	if idleTimeout <= 0 {
		idleTimeout = 45 * time.Minute
	}
	return &SessionCache[T]{
		entries:     make(map[string]T),
		limit:       limit,
		idleTimeout: idleTimeout,
		deleting:    make(map[string]struct{}),
	}
}

// Get returns the value without refreshing its LRU position.
func (c *SessionCache[T]) Get(key string) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	value, ok := c.entries[key]
	return value, ok
}

// GetTouch returns the value and refreshes its LRU position.
func (c *SessionCache[T]) GetTouch(key string) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	value, ok := c.entries[key]
	if ok {
		value.Touch(time.Now().UTC())
	}
	return value, ok
}

// Touch refreshes the LRU position of an existing entry.
func (c *SessionCache[T]) Touch(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if value, ok := c.entries[key]; ok {
		value.Touch(time.Now().UTC())
	}
}

// Put inserts or replaces a value and refreshes its LRU position.
func (c *SessionCache[T]) Put(key string, value T) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	value.Touch(time.Now().UTC())
	c.entries[key] = value
}

// SetLastUsed updates one entry's timestamp. It is used by maintenance and
// deterministic tests.
func (c *SessionCache[T]) SetLastUsed(key string, at time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	value, ok := c.entries[key]
	if !ok {
		return false
	}
	value.Touch(at)
	return true
}

// LastUsed returns one entry's LRU timestamp.
func (c *SessionCache[T]) LastUsed(key string) (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	value, ok := c.entries[key]
	if !ok {
		return time.Time{}, false
	}
	return value.LastUsed(), true
}

// Delete removes and returns one entry.
func (c *SessionCache[T]) Delete(key string) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	value, ok := c.entries[key]
	if ok {
		delete(c.entries, key)
	}
	return value, ok
}

// DeleteIfEqual removes key only while it still maps to value.
func (c *SessionCache[T]) DeleteIfEqual(key string, value T) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	current, ok := c.entries[key]
	if !ok || any(current) != any(value) {
		return false
	}
	delete(c.entries, key)
	return true
}

// Entries returns a keyed snapshot.
func (c *SessionCache[T]) Entries() []SessionCacheEntry[T] {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]SessionCacheEntry[T], 0, len(c.entries))
	for key, value := range c.entries {
		out = append(out, SessionCacheEntry[T]{Key: key, Value: value})
	}
	return out
}

// Values returns a value snapshot.
func (c *SessionCache[T]) Values() []T {
	entries := c.Entries()
	out := make([]T, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.Value)
	}
	return out
}

// Len reports the resident entry count.
func (c *SessionCache[T]) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// Limit reports the configured soft cap.
func (c *SessionCache[T]) Limit() int { return c.limit }

// SetLimit updates the soft cap. Existing entries are not evicted until the
// next Evict call.
func (c *SessionCache[T]) SetLimit(limit int) {
	if limit <= 0 {
		return
	}
	c.mu.Lock()
	c.limit = limit
	c.mu.Unlock()
}

// SetIdleTimeout updates the idle eviction threshold.
func (c *SessionCache[T]) SetIdleTimeout(timeout time.Duration) {
	if timeout <= 0 {
		return
	}
	c.mu.Lock()
	c.idleTimeout = timeout
	c.mu.Unlock()
}

// Closed reports whether Close was called.
func (c *SessionCache[T]) Closed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// MarkDeleting installs a deletion marker. It returns false when a marker was
// already present or the cache is closed.
func (c *SessionCache[T]) MarkDeleting(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	if _, exists := c.deleting[key]; exists {
		return false
	}
	c.deleting[key] = struct{}{}
	return true
}

// ClearDeleting removes one deletion marker.
func (c *SessionCache[T]) ClearDeleting(key string) {
	c.mu.Lock()
	delete(c.deleting, key)
	c.mu.Unlock()
}

// IsDeleting reports whether a deletion is in flight for key.
func (c *SessionCache[T]) IsDeleting(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.deleting[key]
	return ok
}

// SessionRegistryStats returns a health snapshot.
func (c *SessionCache[T]) Stats() SessionRegistryStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return SessionRegistryStats{
		Active: len(c.entries), Limit: c.limit,
		Evictions: c.evictions, OverCap: len(c.entries) > c.limit,
	}
}

// Evict removes eligible entries oldest-first. idleOnly requires an entry to be
// older than the idle timeout. It returns the removed values, post-eviction
// stats and whether an over-cap warning should be emitted.
func (c *SessionCache[T]) Evict(now time.Time, idleOnly bool, excludeKey string,
	evictable func(T) bool,
) (closing []T, stats SessionRegistryStats, warn bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, SessionRegistryStats{Limit: c.limit}, false
	}
	type candidate struct {
		key      string
		value    T
		lastUsed time.Time
	}
	candidates := make([]candidate, 0, len(c.entries))
	for key, value := range c.entries {
		candidates = append(candidates, candidate{key: key, value: value, lastUsed: value.LastUsed()})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].lastUsed.Equal(candidates[j].lastUsed) {
			return candidates[i].key < candidates[j].key
		}
		return candidates[i].lastUsed.Before(candidates[j].lastUsed)
	})
	for _, item := range candidates {
		if item.key == excludeKey {
			continue
		}
		if idleOnly && now.Sub(item.lastUsed) < c.idleTimeout {
			continue
		}
		if evictable != nil && !evictable(item.value) {
			continue
		}
		delete(c.entries, item.key)
		closing = append(closing, item.value)
		c.evictions++
		if !idleOnly && len(c.entries) <= c.limit {
			break
		}
	}
	active := len(c.entries)
	over := active > c.limit
	if over && !c.overCapWarned {
		warn = true
		c.overCapWarned = true
	}
	if !over {
		c.overCapWarned = false
	}
	stats = SessionRegistryStats{Active: active, Limit: c.limit, Evictions: c.evictions, OverCap: over}
	return closing, stats, warn
}

// StartReaper runs periodic idle eviction until the returned stop function is
// called. onEvict receives each evicted batch outside the cache lock.
func (c *SessionCache[T]) StartReaper(interval time.Duration, evictable func(T) bool,
	onEvict func([]T), onWarn func(SessionRegistryStats),
) func() {
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case now := <-ticker.C:
				closing, stats, warn := c.Evict(now.UTC(), true, "", evictable)
				if len(closing) > 0 && onEvict != nil {
					onEvict(closing)
				}
				if warn && onWarn != nil {
					onWarn(stats)
				}
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(stop)
			<-done
		})
	}
}

// Close marks the cache closed, clears deletion markers and returns all
// resident values for shutdown.
func (c *SessionCache[T]) Close() []T {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	values := make([]T, 0, len(c.entries))
	for _, value := range c.entries {
		values = append(values, value)
	}
	c.entries = make(map[string]T)
	c.deleting = make(map[string]struct{})
	return values
}
