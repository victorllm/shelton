package agentops

import (
	"time"

	"shelton/internal/tool"
)

// SnapshotService is the single owner of immutable per-workspace tool snapshots.
// Snapshot versions are runtime-scoped (monotonic within one Runtime lifetime
// and reset on restart); audits correlate them with runtime_started_at.
type SnapshotService struct {
	store *tool.SnapshotStore
	now   func() time.Time
}

func NewSnapshotService(history int) *SnapshotService {
	return &SnapshotService{store: tool.NewSnapshotStore(history), now: func() time.Time { return time.Now().UTC() }}
}

func (s *SnapshotService) Publish(workspace string, set *tool.Set,
	sources []tool.ToolSource, mcpStates map[string]tool.MCPServerState,
) (*tool.ToolSnapshot, error) {
	return s.store.Publish(workspace, set, sources, mcpStates)
}

func (s *SnapshotService) Current(workspace string) *tool.ToolSnapshot {
	return s.store.Current(workspace)
}

// PublishBuiltinWithServerStates publishes one snapshot using explicit MCP
// server metadata supplied by the MCP manager/reload result.
func (s *SnapshotService) PublishBuiltinWithServerStates(workspace string, set *tool.Set,
	serverStates []tool.MCPServerState,
) (*tool.ToolSnapshot, error) {
	sources := []tool.ToolSource{{Kind: "builtin", Count: len(set.Names())}}
	var totalMCP int
	mcpStates := make(map[string]tool.MCPServerState, len(serverStates))
	for _, state := range serverStates {
		totalMCP += state.ToolCount
		mcpStates[state.Name] = state
	}
	if totalMCP > 0 {
		sources = append(sources, tool.ToolSource{Kind: "mcp", Count: totalMCP})
	}
	if len(mcpStates) == 0 {
		mcpStates = nil
	}
	return s.store.Publish(workspace, set, sources, mcpStates)
}
