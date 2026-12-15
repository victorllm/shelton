package app

import (
	"shelton/internal/app/ops"
	"shelton/internal/config"
)

type controlPlaneLimits = ops.ControlPlaneLimits

func controlPlaneLimitsFrom(cfg config.ControlPlaneLimits) controlPlaneLimits {
	return ops.LimitsFrom(cfg)
}

func (r *Runtime) controlPlaneLimits() controlPlaneLimits {
	if r == nil {
		return ops.LimitsFrom(config.ControlPlaneLimits{})
	}
	settings := r.settings()
	if settings == nil || settings.Config == nil {
		return ops.LimitsFrom(config.ControlPlaneLimits{})
	}
	return ops.LimitsFrom(settings.Config.Gateway.ControlPlane.Limits)
}
