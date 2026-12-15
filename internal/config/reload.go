package config

import (
	"reflect"
	"sort"
)

type ChangeClass string

const (
	ClassHot       ChangeClass = "hot"
	ClassRestart   ChangeClass = "restart_required"
	ClassForbidden ChangeClass = "forbidden"
)

type ConfigChange struct {
	Path   string      `json:"path"`
	Class  ChangeClass `json:"class"`
	Reason string      `json:"reason,omitempty"`
}

type ReloadPlan struct {
	Changes         []ConfigChange `json:"changes,omitempty"`
	Hot             []string       `json:"hot,omitempty"`
	RestartRequired []string       `json:"restart_required,omitempty"`
	Forbidden       []string       `json:"forbidden,omitempty"`
}

// CanApply reports whether the plan contains only hot-reloadable changes.
func (p ReloadPlan) CanApply() bool {
	return len(p.RestartRequired) == 0 && len(p.Forbidden) == 0
}

var hotConfigPaths = map[string]bool{
	"Logging.Level":                                        true,
	"Logging.AuditRetentionDays":                           true,
	"Cron.RunRetentionDays":                                true,
	"Context.ArtifactTTLDays":                              true,
	"Gateway.ControlPlane.Limits.BacklogWarn":              true,
	"Gateway.ControlPlane.Limits.OldestPendingWarnSeconds": true,
}

// ClassifyChanges compares two validated configs and classifies every changed
// path. Unknown or security-sensitive changes default to forbidden/restart.
func ClassifyChanges(old, new *Config) ReloadPlan {
	plan := ReloadPlan{}
	if old == nil || new == nil {
		return plan
	}
	var changes []ConfigChange
	diffConfig(reflect.ValueOf(old).Elem(), reflect.ValueOf(new).Elem(), "", &changes)
	sort.Slice(changes, func(i, j int) bool { return changes[i].Path < changes[j].Path })
	for _, change := range changes {
		plan.Changes = append(plan.Changes, change)
		switch change.Class {
		case ClassHot:
			plan.Hot = append(plan.Hot, change.Path)
		case ClassForbidden:
			plan.Forbidden = append(plan.Forbidden, change.Path)
		default:
			plan.RestartRequired = append(plan.RestartRequired, change.Path)
		}
	}
	return plan
}

func diffConfig(old, new reflect.Value, prefix string, out *[]ConfigChange) {
	switch old.Kind() {
	case reflect.Struct:
		for i := 0; i < old.NumField(); i++ {
			field := old.Type().Field(i)
			if !field.IsExported() {
				continue
			}
			name := field.Name
			path := name
			if prefix != "" {
				path = prefix + "." + name
			}
			diffConfig(old.Field(i), new.Field(i), path, out)
		}
	default:
		if reflect.DeepEqual(old.Interface(), new.Interface()) {
			return
		}
		class := defaultFieldRegistry.Class(prefix)
		reason := "restart required"
		if class == ClassHot {
			reason = "safe operational setting"
		} else if class == ClassForbidden {
			reason = "forbidden online change"
		}
		if !defaultFieldRegistry.Knows(prefix) {
			class = ClassForbidden
			reason = "unclassified field cannot change online"
		}
		*out = append(*out, ConfigChange{Path: prefix, Class: class, Reason: reason})
	}
}

func knownFieldPath(path string) bool {
	if _, ok := defaultFieldRegistry.specs[path]; ok {
		return true
	}
	return false
}
