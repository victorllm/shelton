package app

import (
	"context"
	"strings"

	"shelton/internal/config"
	"shelton/internal/model"
)

// ConfigReloadResult reports which configuration fields were applied or why a
// reload was rejected.
type ConfigReloadResult struct {
	Applied         []string `json:"applied,omitempty"`
	RestartRequired []string `json:"restart_required,omitempty"`
	Forbidden       []string `json:"forbidden,omitempty"`
}

// ReloadConfig reloads config.yaml/.env, classifies the diff and applies only
// hot-reloadable operational fields. Any restart/forbidden change rejects the
// entire reload without touching the running configuration.
func (r *Runtime) ReloadConfig(ctx context.Context) (ConfigReloadResult, error) {
	if r == nil || r.cfg == nil {
		return ConfigReloadResult{}, model.NewError(model.CodeInternal, "app.config_reload", "runtime is not configured")
	}
	if ctx == nil {
		return ConfigReloadResult{}, model.NewError(model.CodeInvalidInput, "app.config_reload", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return ConfigReloadResult{}, model.WrapError(model.CodeCanceled, "app.config_reload", err)
	}
	r.contractMu.Lock()
	defer r.contractMu.Unlock()
	loaded, err := config.LoadAndValidate(config.Options{
		Home: r.paths.BaseHome, Profile: r.paths.Profile,
	})
	if err != nil {
		return ConfigReloadResult{}, model.WrapError(model.CodeInvalidInput, "app.config_reload", err)
	}
	plan := config.ClassifyChanges(r.cfg, loaded.Config)
	result := ConfigReloadResult{Applied: append([]string(nil), plan.Hot...),
		RestartRequired: append([]string(nil), plan.RestartRequired...),
		Forbidden:       append([]string(nil), plan.Forbidden...)}
	if !plan.CanApply() {
		parts := make([]string, 0, 2)
		if len(result.RestartRequired) > 0 {
			parts = append(parts, "restart required: "+strings.Join(result.RestartRequired, ", "))
		}
		if len(result.Forbidden) > 0 {
			parts = append(parts, "forbidden online change: "+strings.Join(result.Forbidden, ", "))
		}
		return result, model.NewError(model.CodeConflict, "app.config_reload", strings.Join(parts, "; "))
	}
	// Only hot operational fields are swapped. Sessions, tools, listener and
	// security policy remain untouched.
	r.cfg = loaded.Config
	return result, nil
}
