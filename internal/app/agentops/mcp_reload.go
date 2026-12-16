package agentops

import (
	"time"

	mcpclient "shelton/internal/mcp"
	"shelton/internal/tool"
)

// MCPServerStatesFromReload converts an explicit MCP reload result into
// immutable snapshot metadata without parsing qualified tool names.
func MCPServerStatesFromReload(servers []mcpclient.ServerReloadResult) map[string]tool.MCPServerState {
	if len(servers) == 0 {
		return nil
	}
	out := make(map[string]tool.MCPServerState, len(servers))
	now := time.Now().UTC()
	for _, server := range servers {
		status := server.Status
		if status == "" {
			status = "ok"
		}
		out[server.Name] = tool.MCPServerState{
			Name: server.Name, Status: status, ToolCount: server.ToolCount,
			ErrorSummary: server.ErrorSummary, LastSuccessAt: now,
		}
	}
	return out
}
