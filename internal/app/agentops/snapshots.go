package agentops

import (
	"strings"
	"time"

	"shelton/internal/tool"
)

// SnapshotService is the single owner of immutable per-workspace tool snapshots.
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

// PublishBuiltinWithMCP builds source/state metadata from a frozen set plus the
// running MCP manager's tool names and publishes one immutable snapshot.
func (s *SnapshotService) PublishBuiltinWithMCP(workspace string, set *tool.Set, mcpNames []string,
) (*tool.ToolSnapshot, error) {
	sources := []tool.ToolSource{{Kind: "builtin", Count: len(set.Names())}}
	var mcpStates map[string]tool.MCPServerState
	if len(mcpNames) > 0 {
		sources = append(sources, tool.ToolSource{Kind: "mcp", Count: len(mcpNames)})
		mcpStates = make(map[string]tool.MCPServerState)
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
				ToolCount: count, LastSuccessAt: s.now()}
		}
	}
	return s.store.Publish(workspace, set, sources, mcpStates)
}
