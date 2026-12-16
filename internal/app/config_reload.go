package app

import (
	"context"
	"reflect"
	"shelton/internal/app/kernel"
	"strings"
	"time"

	"shelton/internal/config"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/observability"
)

// ReloadConfig reloads config.yaml/.env, classifies the diff and applies only
// hot-reloadable operational fields. Any restart/forbidden change rejects the
// entire reload without touching the running configuration.
func (r *Runtime) ReloadConfig(ctx context.Context) (localapi.ConfigReloadResponse, error) {
	if r == nil || r.config() == nil {
		return localapi.ConfigReloadResponse{}, model.NewError(model.CodeInternal, "app.config_reload", "runtime is not configured")
	}
	if ctx == nil {
		return localapi.ConfigReloadResponse{}, model.NewError(model.CodeInvalidInput, "app.config_reload", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return localapi.ConfigReloadResponse{}, model.WrapError(model.CodeCanceled, "app.config_reload", err)
	}
	r.contractMu.Lock()
	defer r.contractMu.Unlock()
	loaded, err := config.LoadAndValidate(config.Options{
		Home: r.paths.BaseHome, Profile: r.paths.Profile,
	})
	if err != nil {
		r.configReloadError.Add(1)
		return localapi.ConfigReloadResponse{}, model.WrapError(model.CodeInvalidInput, "app.config_reload", err)
	}
	current := r.settings()
	if len(current.Env) > 0 && !reflect.DeepEqual(current.Env, loaded.Env) {
		r.configReloadRejected.Add(1)
		return localapi.ConfigReloadResponse{Forbidden: []string{"env"}},
			model.NewError(model.CodeConflict, "app.config_reload", "environment/.env changes require restart")
	}
	plan := config.ClassifyChanges(current.Config, loaded.Config)
	result := localapi.ConfigReloadResponse{Applied: append([]string(nil), plan.Hot...),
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
		r.configReloadRejected.Add(1)
		return result, model.NewError(model.CodeConflict, "app.config_reload", strings.Join(parts, "; "))
	}
	// Only hot operational fields are swapped. Sessions, tools, listener and
	// security policy remain untouched.
	level, levelErr := observability.ParseLevel(loaded.Config.Logging.Level)
	if levelErr != nil {
		return result, model.WrapError(model.CodeInvalidInput, "app.config_reload", levelErr)
	}
	r.publishSettings(&kernel.Settings{Config: loaded.Config, Env: loaded.Env,
		Revision: current.Revision + 1, StartedAt: current.StartedAt, LoadedAt: time.Now().UTC()})
	if r.leveler != nil {
		r.leveler.Set(level)
	}
	r.configReloadOK.Add(1)
	return result, nil
}
