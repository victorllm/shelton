package app

import (
	"context"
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

func (r *Runtime) markSessionToolsStale(workspace string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	sessions := make([]*runtimeSession, 0, len(r.sessions))
	for _, managed := range r.sessions {
		if sameWorkspace(managed.workspace, workspace) {
			sessions = append(sessions, managed)
		}
	}
	r.mu.Unlock()
	for _, managed := range sessions {
		managed.mu.Lock()
		managed.toolsStale = true
		managed.mu.Unlock()
	}
}

func (r *Runtime) sessionToolsStale(managed *runtimeSession) bool {
	if managed == nil {
		return false
	}
	managed.mu.Lock()
	defer managed.mu.Unlock()
	return managed.toolsStale
}

func (r *Runtime) refreshSessionToolsForTurn(ctx context.Context, managed *runtimeSession) error {
	if managed == nil || !r.sessionToolsStale(managed) {
		return nil
	}
	managed.lifecycle.Lock()
	defer managed.lifecycle.Unlock()
	if managed.actor.State() != "idle" || managed.actor.Pending() > 0 {
		return nil
	}
	if managed.switching.Load() {
		return nil
	}
	snapshot := r.ToolSnapshot(managed.workspace)
	if snapshot == nil || snapshot.Set == nil {
		return nil
	}
	managed.switching.Store(true)
	defer managed.switching.Store(false)
	if managed.stack != nil {
		managed.stack.set = snapshot.Set
	}
	runner, err := managed.newRunner(managed.currentModel())
	if err != nil {
		return err
	}
	if err := managed.actor.SwapRunner(runner); err != nil {
		return err
	}
	managed.runner = runner
	managed.mu.Lock()
	managed.toolVersion = snapshot.Version
	managed.toolsStale = false
	managed.mu.Unlock()
	_ = ctx
	return nil
}
