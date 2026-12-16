package app

import (
	"context"
	mcpclient "shelton/internal/mcp"
	"strings"

	"shelton/internal/app/agentops"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/tool"
)

// publishToolSnapshot records a new immutable snapshot for a workspace.
func (r *Runtime) publishToolSnapshot(workspace string, tools *agentops.ChatTools, set *tool.Set) (*tool.ToolSnapshot, error) {
	if r.snapshots == nil {
		r.snapshots = agentops.NewSnapshotService(8)
	}
	var mcpStates []tool.MCPServerState
	if tools != nil && tools.MCP() != nil {
		mcpStates = tools.MCP().ServerStates()
	}
	return r.snapshots.PublishBuiltinWithServerStates(context.Background(), workspace, set, mcpStates)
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
		if agentops.SameWorkspace(managed.workspace, workspace) {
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

// workspaceStack is one workspace's tool stack: its own execution environment,
// checkpoint manager, process manager, registry and frozen tool set. MCP
// servers are process-wide, so secondary stacks register the shared manager
// instead of starting their own. The default workspace reuses the stack built
// at startup and is never reference-counted; other stacks are cached per
// canonical workspace and closed when the last session releases them.
type workspaceStack struct {
	workspace string
	tools     *agentops.ChatTools
	set       *tool.Set
	refs      int
	closed    bool
	// shared marks the default stack owned by Runtime. It is never closed here;
	// Runtime.Close closes it after every session has been stopped.
	shared bool
}

// acquireWorkspaceStack returns the stack for workspace, building and caching
// one on first use for non-default workspaces. The caller must release the
// returned stack.
func (r *Runtime) acquireWorkspaceStack(ctx context.Context, workspace string) (*workspaceStack, error) {
	if workspace == "" || agentops.SameWorkspace(workspace, r.defaultWorkspace) {
		stack := &workspaceStack{
			workspace: r.defaultWorkspace,
			tools:     r.tools,
			set:       r.toolSet,
			shared:    true,
		}
		if stack.tools == nil || stack.set == nil {
			return nil, model.NewError(model.CodeConflict, "app.runtime.workspace", "runtime is shutting down")
		}
		return stack, nil
	}
	key := agentops.PathKey(workspace)
	r.workspaceMu.Lock()
	if r.workspaceStacks == nil {
		r.workspaceMu.Unlock()
		return nil, model.NewError(model.CodeConflict, "app.runtime.workspace", "runtime is shutting down")
	}
	if stack := r.workspaceStacks[key]; stack != nil {
		stack.refs++
		r.workspaceMu.Unlock()
		return stack, nil
	}
	r.workspaceMu.Unlock()

	stack, err := r.buildWorkspaceStack(ctx, workspace)
	if err != nil {
		return nil, err
	}
	r.workspaceMu.Lock()
	if r.workspaceStacks == nil {
		r.workspaceMu.Unlock()
		stack.tools.Close()
		return nil, model.NewError(model.CodeConflict, "app.runtime.workspace", "runtime is shutting down")
	}
	if existing := r.workspaceStacks[key]; existing != nil {
		// Another session built the same stack while this one was working.
		existing.refs++
		r.workspaceMu.Unlock()
		stack.tools.Close()
		return existing, nil
	}
	stack.refs = 1
	r.workspaceStacks[key] = stack
	r.workspaceMu.Unlock()
	return stack, nil
}

// buildWorkspaceStack builds a complete tool stack rooted at workspace. It
// shares the process-wide MCP manager with the default stack.
func (r *Runtime) buildWorkspaceStack(ctx context.Context, workspace string) (*workspaceStack, error) {
	built, err := agentops.NewChatTools(ctx, r.config(), r.paths, r.memories, r.approvals, r.cronService, r.store,
		r.settings().Env, r.version, r.logger, agentops.ChatToolsConfig{
			Workspace: workspace,
			SharedMCP: true,
			MCP:       r.mcp,
		})
	if err != nil {
		return nil, err
	}
	if err := built.RegisterSkills(r.skills); err != nil {
		built.Close()
		return nil, err
	}
	set, err := built.Freeze(ctx)
	if err != nil {
		built.Close()
		return nil, err
	}
	if r.snapshots != nil {
		if _, err := r.publishToolSnapshot(workspace, built, set); err != nil {
			built.Close()
			return nil, err
		}
	}
	return &workspaceStack{workspace: workspace, tools: built, set: set}, nil
}

// releaseWorkspaceStack drops one reference and closes a non-default stack
// once no session uses it. Closing outside the lock keeps the teardown from
// blocking other workspace acquisitions.
func (r *Runtime) releaseWorkspaceStack(stack *workspaceStack) {
	if stack == nil || stack.shared {
		return
	}
	r.workspaceMu.Lock()
	stack.refs--
	if stack.refs > 0 {
		r.workspaceMu.Unlock()
		return
	}
	if r.workspaceStacks != nil {
		key := agentops.PathKey(stack.workspace)
		if r.workspaceStacks[key] == stack {
			delete(r.workspaceStacks, key)
		}
	}
	r.workspaceMu.Unlock()
	r.closeWorkspaceStack(stack)
}

// closeWorkspaceStack closes a stack exactly once.
func (r *Runtime) closeWorkspaceStack(stack *workspaceStack) {
	r.workspaceMu.Lock()
	if stack.closed {
		r.workspaceMu.Unlock()
		return
	}
	stack.closed = true
	r.workspaceMu.Unlock()
	stack.tools.Close()
}

// closeWorkspaceStacks closes every cached non-default stack. Sessions are
// stopped before this runs; it is a safety net for stacks whose sessions were
// already evicted.
func (r *Runtime) closeWorkspaceStacks() {
	r.workspaceMu.Lock()
	stacks := make([]*workspaceStack, 0, len(r.workspaceStacks))
	for _, stack := range r.workspaceStacks {
		stacks = append(stacks, stack)
	}
	r.workspaceStacks = nil
	r.workspaceMu.Unlock()
	for _, stack := range stacks {
		r.closeWorkspaceStack(stack)
	}
}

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

	mcpStates := agentops.MCPServerStatesFromReload(reload.Servers)
	refresh := func(tools *agentops.ChatTools) (*tool.Set, []tool.ToolSource, error) {
		if tools == nil {
			return nil, nil, nil
		}
		tools.Registry().UnregisterToolsetPrefix("mcp:")
		if _, err := r.mcp.RegisterTools(tools.Registry(), r.approvals); err != nil {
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
		snapshot, err := r.snapshots.Publish(ctx, r.defaultWorkspace, set, sources, mcpStates)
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
		snapshot, err := r.snapshots.Publish(ctx, stack.workspace, set, sources, mcpStates)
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
