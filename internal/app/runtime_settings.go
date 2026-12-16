package app

import (
	"encoding/json"

	"shelton/internal/app/kernel"
	"shelton/internal/config"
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

// cloneConfig returns an isolated copy for read-only callers of Config().
func cloneConfig(cfg *config.Config) *config.Config {
	if cfg == nil {
		return nil
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return cfg
	}
	var out config.Config
	if err := json.Unmarshal(raw, &out); err != nil {
		return cfg
	}
	return &out
}
