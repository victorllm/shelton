package kernel

import "sync/atomic"

// SettingsStore owns the single immutable settings snapshot for a Runtime.
type SettingsStore struct {
	current atomic.Pointer[Settings]
}

func NewSettingsStore(initial *Settings) *SettingsStore {
	store := &SettingsStore{}
	store.Publish(initial)
	return store
}

func (s *SettingsStore) Current() *Settings {
	if s == nil {
		return nil
	}
	return s.current.Load()
}

func (s *SettingsStore) Publish(settings *Settings) {
	if s == nil || settings == nil {
		return
	}
	s.current.Store(settings.clone())
}
