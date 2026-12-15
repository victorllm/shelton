package app

import (
	"context"
	"strings"
	"time"

	"shelton/internal/localapi"
	mcpclient "shelton/internal/mcp"
	"shelton/internal/model"
	"shelton/internal/tool"
)

// ReloadMCP re-discovers MCP tools and publishes new immutable snapshots.
// It never waits for running sessions: current turns keep their snapshot and
// the next turn picks up the new version at a turn boundary.
func (r *Runtime) ReloadMCP(ctx context.Context) ([]string, error) {
	result, err := r.ReloadMCPDetailed(ctx)
	if err != nil {
		return nil, err
	}
	return result.Tools, nil
}

// MCPReloadResult is the structured Local API/ACP reload response.
type MCPReloadResult struct {
	Version  uint64                         `json:"version,omitempty"`
	Tools    []string                       `json:"tools"`
	Servers  []mcpclient.ServerReloadResult `json:"servers,omitempty"`
	Warnings []string                       `json:"warnings,omitempty"`
}

// ReloadMCPDetailed refreshes MCP tools and publishes snapshots without
// requiring any resident session to be idle.
func (r *Runtime) ReloadMCPDetailed(ctx context.Context) (localapi.MCPReloadResponse, error) {
	if r == nil || r.mcp == nil {
		return localapi.MCPReloadResponse{}, model.NewError(model.CodeUnavailable, "app.runtime.mcp", "MCP is not configured")
	}
	if ctx == nil {
		return localapi.MCPReloadResponse{}, model.NewError(model.CodeInvalidInput, "app.runtime.mcp", "context is nil")
	}
	reload, err := r.mcp.ReloadDetailed(ctx)
	if err != nil {
		return localapi.MCPReloadResponse{Version: 0, Tools: reload.Tools, Servers: serverStates(reload.Servers), Warnings: reload.Warnings},
			model.WrapError(model.CodeUnavailable, "app.runtime.mcp", err)
	}
	r.createMu.Lock()
	defer r.createMu.Unlock()

	mcpStates := make(map[string]tool.MCPServerState, len(reload.Servers))
	for _, server := range reload.Servers {
		mcpStates[server.Name] = tool.MCPServerState{Name: server.Name, Status: server.Status,
			ToolCount: server.ToolCount, ErrorSummary: server.ErrorSummary, LastSuccessAt: time.Now().UTC()}
	}
	refresh := func(tools *chatTools) (*tool.Set, []tool.ToolSource, error) {
		if tools == nil {
			return nil, nil, nil
		}
		tools.registry.UnregisterToolsetPrefix("mcp:")
		if _, err := r.mcp.RegisterTools(tools.registry, r.approvals); err != nil {
			return nil, nil, model.WrapError(model.CodeInternal, "app.runtime.mcp", err)
		}
		set, err := tools.Freeze(ctx)
		if err != nil {
			return nil, nil, err
		}
		sources := []tool.ToolSource{{Kind: "builtin", Count: len(set.Names())}}
		if len(reload.Tools) > 0 {
			sources = append(sources, tool.ToolSource{Kind: "mcp", Count: len(reload.Tools)})
		}
		return set, sources, nil
	}
	var version uint64
	if r.tools != nil {
		set, sources, err := refresh(r.tools)
		if err != nil {
			return localapi.MCPReloadResponse{}, err
		}
		r.toolSet = set
		snapshot, err := r.snapshots.Publish(r.defaultWorkspace, set, sources, mcpStates)
		if err != nil {
			return localapi.MCPReloadResponse{}, err
		}
		version = snapshot.Version
		r.markSessionToolsStale(r.defaultWorkspace)
	}
	r.workspaceMu.Lock()
	stacks := make([]*workspaceStack, 0, len(r.workspaceStacks))
	for _, stack := range r.workspaceStacks {
		stacks = append(stacks, stack)
	}
	r.workspaceMu.Unlock()
	for _, stack := range stacks {
		set, sources, err := refresh(stack.tools)
		if err != nil {
			return localapi.MCPReloadResponse{}, err
		}
		stack.set = set
		snapshot, err := r.snapshots.Publish(stack.workspace, set, sources, mcpStates)
		if err != nil {
			return localapi.MCPReloadResponse{}, err
		}
		if version == 0 || snapshot.Version > version {
			version = snapshot.Version
		}
		r.markSessionToolsStale(stack.workspace)
	}
	return localapi.MCPReloadResponse{Version: version, Tools: reload.Tools, Servers: serverStates(reload.Servers), Warnings: reload.Warnings}, nil
}

var _ = strings.TrimSpace

func serverStates(servers []mcpclient.ServerReloadResult) []localapi.MCPServerState {
	out := make([]localapi.MCPServerState, 0, len(servers))
	for _, server := range servers {
		out = append(out, localapi.MCPServerState{Name: server.Name, Status: server.Status,
			ToolCount: server.ToolCount, ErrorSummary: server.ErrorSummary})
	}
	return out
}
