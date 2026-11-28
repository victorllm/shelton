package mcp

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

var environmentNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// baseEnvironmentNames is the minimal host environment an MCP server may
// inherit. Everything else, including credentials, is opt-in through the
// server's explicit env map. PATH is required to resolve commands such as npx
// or uvx; HOME and the platform temp/locale variables keep normal runtimes
// working without exposing Shelton's process environment.
var baseEnvironmentNames = []string{
	"PATH",
	"HOME",
	"USERPROFILE",
	"TMPDIR",
	"TMP",
	"TEMP",
	"LANG",
	"LC_ALL",
	"LC_CTYPE",
	"TZ",
	"SYSTEMROOT",
	"WINDIR",
	"COMSPEC",
	"PATHEXT",
}

// buildEnvironment returns a deterministic environment for one MCP server.
// Explicit entries override the safe baseline; unrelated host variables are
// never copied.
func buildEnvironment(explicit map[string]string, lookup func(string) (string, bool), workspace string) ([]string, error) {
	if lookup == nil {
		return nil, fmt.Errorf("environment lookup is nil")
	}
	if len(explicit) > 256 {
		return nil, fmt.Errorf("too many explicit environment entries")
	}
	type entry struct {
		name  string
		value string
	}
	byKey := make(map[string]entry, len(baseEnvironmentNames)+len(explicit))
	order := make([]string, 0, len(baseEnvironmentNames)+len(explicit))
	add := func(name, value string) {
		key := strings.ToUpper(name)
		if _, exists := byKey[key]; !exists {
			order = append(order, key)
		}
		byKey[key] = entry{name: name, value: value}
	}
	for _, name := range baseEnvironmentNames {
		if value, ok := lookup(name); ok {
			add(name, value)
		}
	}

	names := make([]string, 0, len(explicit))
	for name := range explicit {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if !environmentNamePattern.MatchString(name) {
			return nil, fmt.Errorf("invalid environment variable name %q", name)
		}
		value := explicit[name]
		if strings.ContainsRune(value, '\x00') {
			return nil, fmt.Errorf("environment variable %s contains NUL", name)
		}
		add(name, value)
	}

	if workspace != "" {
		add("PWD", workspace)
	}

	result := make([]string, 0, len(order))
	for _, key := range order {
		item := byKey[key]
		result = append(result, item.name+"="+item.value)
	}
	return result, nil
}
