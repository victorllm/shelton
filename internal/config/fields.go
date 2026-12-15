package config

import (
	"reflect"
	"sort"
	"strings"
)

// FieldSpec classifies one configuration leaf path.
type FieldSpec struct {
	Path  string
	Class ChangeClass
}

// FieldRegistry maps every known leaf field to its reload class. Unregistered
// paths fail closed as forbidden.
type FieldRegistry struct {
	specs map[string]ChangeClass
}

var defaultFieldRegistry = NewFieldRegistry(defaultFieldSpecs())

func NewFieldRegistry(specs []FieldSpec) *FieldRegistry {
	registry := &FieldRegistry{specs: make(map[string]ChangeClass, len(specs))}
	for _, spec := range specs {
		if spec.Path != "" {
			registry.specs[spec.Path] = spec.Class
		}
	}
	return registry
}

func (r *FieldRegistry) Class(path string) ChangeClass {
	if r != nil {
		if class, ok := r.specs[path]; ok {
			return class
		}
	}
	if strings.HasPrefix(path, "Approvals.") || path == "Approvals" || path == "Profile" {
		return ClassForbidden
	}
	return ClassForbidden
}

func (r *FieldRegistry) Knows(path string) bool {
	if r == nil {
		return false
	}
	_, ok := r.specs[path]
	return ok
}

func (r *FieldRegistry) HotPaths() []string {
	out := make([]string, 0)
	for path, class := range r.specs {
		if class == ClassHot {
			out = append(out, path)
		}
	}
	sort.Strings(out)
	return out
}

func defaultFieldSpecs() []FieldSpec {
	hot := map[string]bool{
		"Logging.Level":                                        true,
		"Logging.AuditRetentionDays":                           true,
		"Cron.RunRetentionDays":                                true,
		"Context.ArtifactTTLDays":                              true,
		"Gateway.ControlPlane.Limits.BacklogWarn":              true,
		"Gateway.ControlPlane.Limits.OldestPendingWarnSeconds": true,
	}
	forbiddenPrefixes := []string{"Approvals", "Profile"}
	var out []FieldSpec
	var walk func(reflect.Type, string)
	walk = func(t reflect.Type, prefix string) {
		if t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if t.Kind() != reflect.Struct {
			class := ClassRestart
			if hot[prefix] {
				class = ClassHot
			}
			for _, forbidden := range forbiddenPrefixes {
				if prefix == forbidden || strings.HasPrefix(prefix, forbidden+".") {
					class = ClassForbidden
				}
			}
			out = append(out, FieldSpec{Path: prefix, Class: class})
			return
		}
		for i := 0; i < t.NumField(); i++ {
			field := t.Field(i)
			if !field.IsExported() {
				continue
			}
			path := field.Name
			if prefix != "" {
				path = prefix + "." + field.Name
			}
			walk(field.Type, path)
		}
	}
	walk(reflect.TypeOf(Config{}), "")
	return out
}
