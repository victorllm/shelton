package config

import "encoding/json"

// Clone returns an isolated copy of the configuration. Config is treated as an
// immutable snapshot once loaded; callers that expose it outside the runtime
// use this explicit copy instead of mutating the stored pointer.
func (c *Config) Clone() *Config {
	if c == nil {
		return nil
	}
	raw, err := json.Marshal(c)
	if err != nil {
		copied := *c
		return &copied
	}
	var out Config
	if err := json.Unmarshal(raw, &out); err != nil {
		copied := *c
		return &copied
	}
	return &out
}
