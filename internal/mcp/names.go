package mcp

import (
	"fmt"
	"regexp"
	"strings"
)

const maxQualifiedToolNameBytes = 64

// serverNamePattern keeps configured server names safe inside a qualified tool
// name and the mcp:<server> toolset label. It matches the configuration
// validator so a library caller cannot bypass naming rules.
var serverNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,23}$`)

// remoteToolNamePattern matches the tool name a server may expose. The
// qualified name must also fit the tool registry's 64-byte limit, which caps
// the usable server and tool name sizes.
var remoteToolNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// qualifiedName builds mcp__<server>__<tool> and rejects names the registry
// would refuse. Skipping such tools is safer than silently rewriting a name the
// server's own call protocol expects.
func qualifiedName(server, tool string) (string, error) {
	server = strings.TrimSpace(server)
	tool = strings.TrimSpace(tool)
	if server == "" {
		return "", fmt.Errorf("server name is empty")
	}
	if !remoteToolNamePattern.MatchString(tool) {
		return "", fmt.Errorf("tool name %q contains unsupported characters", tool)
	}
	name := "mcp__" + server + "__" + tool
	if len(name) > maxQualifiedToolNameBytes {
		return "", fmt.Errorf("qualified name %q exceeds %d bytes", name, maxQualifiedToolNameBytes)
	}
	return name, nil
}

// filterTools applies include/exclude by remote tool name. An empty include
// list exposes every tool; exclude always wins. Matching is exact.
func filterTools(tools []DiscoveredTool, include, exclude []string) []DiscoveredTool {
	includes := nameSet(include)
	excludes := nameSet(exclude)
	filtered := make([]DiscoveredTool, 0, len(tools))
	for _, item := range tools {
		name := strings.TrimSpace(item.Name)
		if excludes[name] {
			continue
		}
		if len(includes) > 0 && !includes[name] {
			continue
		}
		filtered = append(filtered, item)
	}
	return filtered
}

func nameSet(names []string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name != "" {
			set[name] = true
		}
	}
	return set
}
