package app

import "time"

func (r *Runtime) settings() *RuntimeSettings {
	if r == nil {
		return nil
	}
	if current := r.settingsPtr.Load(); current != nil {
		return current
	}
	return &RuntimeSettings{Config: r.cfg, Revision: 0, LoadedAt: time.Time{}}
}

func (r *Runtime) publishSettings(settings *RuntimeSettings) {
	if r == nil || settings == nil {
		return
	}
	r.settingsPtr.Store(settings)
}
