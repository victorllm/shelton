package app

import "sync"

// boundedIDCache bounds stable-event-id memoization. Event identity is derived
// from durable state; the cache is only an optimization and must never grow
// without bound in a long-running profile.
type boundedIDCache struct {
	mu      sync.Mutex
	entries map[string]string
	max     int
}

func newBoundedIDCache(max int) *boundedIDCache {
	if max <= 0 {
		max = 4096
	}
	return &boundedIDCache{entries: make(map[string]string), max: max}
}

func (c *boundedIDCache) Get(key string) (string, bool) {
	if c == nil {
		return "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	value, ok := c.entries[key]
	return value, ok
}

func (c *boundedIDCache) Set(key, value string) {
	if c == nil || key == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= c.max {
		c.entries = make(map[string]string)
	}
	c.entries[key] = value
}

func (c *boundedIDCache) Delete(key string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	delete(c.entries, key)
	c.mu.Unlock()
}

func (c *boundedIDCache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}
