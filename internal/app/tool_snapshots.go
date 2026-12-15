package app

import (
	"strings"
	"time"

	"shelton/internal/tool"
)

// publishToolSnapshot records a new immutable snapshot for a workspace.
func (r *Runtime) publishToolSnapshot(workspace string, tools *chatTools, set *tool.Set) (*tool.ToolSnapshot, error) {
	if r.snapshots == nil {
		r.snapshots = tool.NewSnapshotStore(8)
	}
	sources := []tool.ToolSource{{Kind: "builtin", Count: len(set.Names())}}
	var mcpStates map[string]tool.MCPServerState
	if tools != nil && tools.mcp != nil {
		mcpNames := tools.mcp.ToolNames()
		if len(mcpNames) > 0 {
			sources = append(sources, tool.ToolSource{Kind: "mcp", Count: len(mcpNames)})
			mcpStates = make(map[string]tool.MCPServerState)
			// Group by server prefix when possible; tool names are already
			// qualified as mcp__<server>__<tool>.
			byServer := make(map[string]int)
			for _, name := range mcpNames {
				server := "mcp"
				parts := strings.Split(name, "__")
				if len(parts) >= 2 && parts[0] == "mcp" {
					server = parts[1]
				}
				byServer[server]++
			}
			for server, count := range byServer {
				mcpStates[server] = tool.MCPServerState{Name: server, Status: "ok",
					ToolCount: count, LastSuccessAt: time.Now().UTC()}
			}
		}
	}
	return r.snapshots.Publish(workspace, set, sources, mcpStates)
}

// ToolSnapshot returns the current snapshot for workspace.
func (r *Runtime) ToolSnapshot(workspace string) *tool.ToolSnapshot {
	if r == nil || r.snapshots == nil {
		return nil
	}
	return r.snapshots.Current(workspace)
}
