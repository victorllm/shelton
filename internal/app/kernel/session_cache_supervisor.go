package kernel

import (
	"sync"
	"time"
)

// SessionCacheSupervisor owns the reaper stop handle and eviction orchestration
// for one SessionCache. The concrete value type remains supplied by the caller.
type SessionCacheSupervisor[T Timed] struct {
	mu    sync.Mutex
	cache *SessionCache[T]
	stop  func()
}

func NewSessionCacheSupervisor[T Timed](cache *SessionCache[T]) *SessionCacheSupervisor[T] {
	return &SessionCacheSupervisor[T]{cache: cache}
}

func (s *SessionCacheSupervisor[T]) StartReaper(interval time.Duration,
	evictable func(T) bool, onEvict func([]T), onWarn func(SessionRegistryStats),
) {
	if s == nil || s.cache == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stop != nil {
		return
	}
	s.stop = s.cache.StartReaper(interval, evictable, onEvict, onWarn)
}

func (s *SessionCacheSupervisor[T]) StopReaper() {
	if s == nil {
		return
	}
	s.mu.Lock()
	stop := s.stop
	s.stop = nil
	s.mu.Unlock()
	if stop != nil {
		stop()
	}
}

func (s *SessionCacheSupervisor[T]) Stats() (SessionRegistryStats, bool) {
	if s == nil || s.cache == nil {
		return SessionRegistryStats{}, false
	}
	return s.cache.Stats(), true
}

func (s *SessionCacheSupervisor[T]) Evict(now time.Time, idleOnly bool, excludeKey string,
	evictable func(T) bool,
) ([]T, SessionRegistryStats, bool) {
	if s == nil || s.cache == nil {
		return nil, SessionRegistryStats{}, false
	}
	return s.cache.Evict(now, idleOnly, excludeKey, evictable)
}
