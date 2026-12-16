package app

import (
	"shelton/internal/app/kernel"
)

func (r *Runtime) settings() *kernel.Settings {
	if r == nil || r.settingsStore == nil {
		return nil
	}
	return r.settingsStore.Current()
}

func (r *Runtime) publishSettings(settings *kernel.Settings) {
	if r == nil || r.settingsStore == nil {
		return
	}
	r.settingsStore.Publish(settings)
}
