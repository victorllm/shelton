// Package toolruntime owns per-workspace tool stacks, reference counting,
// immutable ToolSnapshots and MCP reload. Runtime and session actors hold only
// opaque stack handles and never mutate the workspace map directly.
package toolruntime

import (
	"context"
	"sync"

	"shelton/internal/app/agentops"
	"shelton/internal/approval"
	mcpclient "shelton/internal/mcp"
	"shelton/internal/model"
	"shelton/internal/tool"
)

// Stack is one acquired workspace tool stack. Tools and Set are immutable
// snapshots for the duration of a turn; Set is replaced atomically on MCP
// reload.
type Stack struct {
	Workspace string
	Tools     *agentops.ChatTools
	Set       *tool.Set

	refs   int
	closed bool
	shared bool
}

// BuildFunc builds one complete stack for a workspace.
type BuildFunc func(ctx context.Context, workspace string) (*agentops.ChatTools, *tool.Set, error)

// Options configures the default stack and the optional builder for additional
// workspaces.
type Options struct {
	DefaultWorkspace string
	DefaultTools     *agentops.ChatTools
	DefaultSet       *tool.Set
	Build            BuildFunc
	Snapshots        *agentops.SnapshotService
	MCP              *mcpclient.Manager
	Approvals        *approval.Service
	OnStale          func(workspace string)
}

// MCPReloadResult is the runtime-independent MCP reload result.
type MCPReloadResult struct {
	Version    uint64
	Tools      []string
	Servers    []mcpclient.ServerReloadResult
	Warnings   []string
	Workspaces []string
}

// Runtime owns the default stack and the reference-counted per-workspace
// stacks.
type Runtime struct {
	mu               sync.Mutex
	defaultWorkspace string
	defaultStack     *Stack
	stacks           map[string]*Stack
	build            BuildFunc
	snapshots        *agentops.SnapshotService
	mcp              *mcpclient.Manager
	approvals        *approval.Service
	onStale          func(string)
	closed           bool
}

// New creates a ToolRuntime. The default stack is shared and never reference
// counted; non-default stacks are reference counted by canonical workspace.
func New(options Options) (*Runtime, error) {
	if options.DefaultWorkspace == "" {
		return nil, model.NewError(model.CodeInvalidInput, "app.toolruntime", "default workspace is empty")
	}
	defaultStack := &Stack{
		Workspace: options.DefaultWorkspace, Tools: options.DefaultTools,
		Set: options.DefaultSet, shared: true,
	}
	return &Runtime{
		defaultWorkspace: options.DefaultWorkspace,
		defaultStack:     defaultStack,
		stacks:           make(map[string]*Stack),
		build:            options.Build,
		snapshots:        options.Snapshots,
		mcp:              options.MCP,
		approvals:        options.Approvals,
		onStale:          options.OnStale,
	}, nil
}

// DefaultWorkspace returns the configured default workspace.
func (r *Runtime) DefaultWorkspace() string { return r.defaultWorkspace }

// Default returns the shared default stack.
func (r *Runtime) Default() *Stack { return r.defaultStack }

// Snapshots returns the snapshot service owned by this ToolRuntime.
func (r *Runtime) Snapshots() *agentops.SnapshotService {
	if r == nil {
		return nil
	}
	return r.snapshots
}

// CurrentSnapshot returns the latest immutable snapshot for workspace.
func (r *Runtime) CurrentSnapshot(workspace string) *tool.ToolSnapshot {
	if r == nil || r.snapshots == nil {
		return nil
	}
	return r.snapshots.Current(workspace)
}

// PublishSnapshot publishes an immutable snapshot for workspace.
func (r *Runtime) PublishSnapshot(ctx context.Context, workspace string,
	tools *agentops.ChatTools, set *tool.Set,
) (*tool.ToolSnapshot, error) {
	if r == nil || r.snapshots == nil {
		return nil, nil
	}
	var states []tool.MCPServerState
	if tools != nil && tools.MCP() != nil {
		states = tools.MCP().ServerStates()
	}
	return r.snapshots.PublishBuiltinWithServerStates(ctx, workspace, set, states)
}

// Acquire returns the stack for workspace, building and caching one on first
// use for non-default workspaces. The caller must Release it.
func (r *Runtime) Acquire(ctx context.Context, workspace string) (*Stack, error) {
	if workspace == "" || agentops.SameWorkspace(workspace, r.defaultWorkspace) {
		if r.defaultStack == nil || r.defaultStack.Tools == nil || r.defaultStack.Set == nil {
			return nil, model.NewError(model.CodeConflict, "app.toolruntime", "runtime is shutting down")
		}
		return r.defaultStack, nil
	}
	key := agentops.PathKey(workspace)
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, model.NewError(model.CodeConflict, "app.toolruntime", "runtime is shutting down")
	}
	if existing := r.stacks[key]; existing != nil {
		existing.refs++
		r.mu.Unlock()
		return existing, nil
	}
	r.mu.Unlock()
	if r.build == nil {
		return nil, model.NewError(model.CodeUnavailable, "app.toolruntime", "workspace builder is not configured")
	}
	built, set, err := r.build(ctx, workspace)
	if err != nil {
		return nil, err
	}
	if err := r.publish(ctx, workspace, built, set); err != nil {
		if built != nil {
			built.Close()
		}
		return nil, err
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		if built != nil {
			built.Close()
		}
		return nil, model.NewError(model.CodeConflict, "app.toolruntime", "runtime is shutting down")
	}
	if existing := r.stacks[key]; existing != nil {
		existing.refs++
		r.mu.Unlock()
		if built != nil {
			built.Close()
		}
		return existing, nil
	}
	stack := &Stack{Workspace: workspace, Tools: built, Set: set, refs: 1}
	r.stacks[key] = stack
	r.mu.Unlock()
	return stack, nil
}

// Release drops one reference and closes a non-default stack once unused.
func (r *Runtime) Release(stack *Stack) {
	if stack == nil || stack.shared {
		return
	}
	r.mu.Lock()
	stack.refs--
	if stack.refs > 0 || r.closed {
		r.mu.Unlock()
		return
	}
	key := agentops.PathKey(stack.Workspace)
	if r.stacks[key] == stack {
		delete(r.stacks, key)
	}
	r.mu.Unlock()
	r.closeStack(stack)
}

// Shared reports whether this stack is the process-wide default stack.
func (s *Stack) Shared() bool { return s != nil && s.shared }

// Lookup returns a resident non-default stack for workspace, if any.
func (r *Runtime) Lookup(workspace string) *Stack {
	if r == nil || agentops.SameWorkspace(workspace, r.defaultWorkspace) {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stacks[agentops.PathKey(workspace)]
}

func (r *Runtime) closeStack(stack *Stack) {
	if stack == nil {
		return
	}
	r.mu.Lock()
	if stack.closed {
		r.mu.Unlock()
		return
	}
	stack.closed = true
	r.mu.Unlock()
	if stack.Tools != nil {
		stack.Tools.Close()
	}
}

func (r *Runtime) publish(ctx context.Context, workspace string, tools *agentops.ChatTools, set *tool.Set) error {
	_, err := r.PublishSnapshot(ctx, workspace, tools, set)
	return err
}

// ReloadMCP re-discovers MCP tools and atomically publishes new immutable
// snapshots for every resident workspace stack.
func (r *Runtime) ReloadMCP(ctx context.Context) (MCPReloadResult, error) {
	result := MCPReloadResult{}
	if r == nil || r.mcp == nil {
		return result, model.NewError(model.CodeUnavailable, "app.toolruntime.mcp", "MCP is not configured")
	}
	if ctx == nil {
		return result, model.NewError(model.CodeInvalidInput, "app.toolruntime.mcp", "context is nil")
	}
	reload, err := r.mcp.ReloadDetailed(ctx)
	result.Tools = reload.Tools
	result.Servers = reload.Servers
	result.Warnings = reload.Warnings
	if err != nil {
		return result, model.WrapError(model.CodeUnavailable, "app.toolruntime.mcp", err)
	}
	mcpStates := agentops.MCPServerStatesFromReload(reload.Servers)
	refresh := func(tools *agentops.ChatTools) (*tool.Set, []tool.ToolSource, error) {
		if tools == nil {
			return nil, nil, nil
		}
		tools.Registry().UnregisterToolsetPrefix("mcp:")
		if _, err := r.mcp.RegisterTools(tools.Registry()); err != nil {
			return nil, nil, model.WrapError(model.CodeInternal, "app.toolruntime.mcp", err)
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
	r.mu.Lock()
	defaultStack := r.defaultStack
	stacks := make([]*Stack, 0, len(r.stacks))
	for _, stack := range r.stacks {
		stacks = append(stacks, stack)
	}
	r.mu.Unlock()
	publish := func(stack *Stack) error {
		if stack == nil || stack.Tools == nil {
			return nil
		}
		set, sources, err := refresh(stack.Tools)
		if err != nil {
			return err
		}
		stack.Set = set
		if r.snapshots == nil {
			return nil
		}
		snapshot, err := r.snapshots.Publish(ctx, stack.Workspace, set, sources, mcpStates)
		if err != nil {
			return err
		}
		if result.Version == 0 || snapshot.Version > result.Version {
			result.Version = snapshot.Version
		}
		result.Workspaces = append(result.Workspaces, stack.Workspace)
		return nil
	}
	if err := publish(defaultStack); err != nil {
		return result, err
	}
	for _, stack := range stacks {
		if err := publish(stack); err != nil {
			return result, err
		}
	}
	if r.onStale != nil {
		for _, workspace := range result.Workspaces {
			r.onStale(workspace)
		}
	}
	return result, nil
}

// Close releases every resident stack, including the default stack.
func (r *Runtime) Close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	stacks := make([]*Stack, 0, len(r.stacks)+1)
	for _, stack := range r.stacks {
		stacks = append(stacks, stack)
	}
	r.stacks = make(map[string]*Stack)
	if r.defaultStack != nil {
		stacks = append(stacks, r.defaultStack)
	}
	r.mu.Unlock()
	for _, stack := range stacks {
		r.closeStack(stack)
	}
}

func (s *Stack) WorkspacePath() string {
	if s == nil {
		return ""
	}
	return s.Workspace
}

func (s *Stack) ToolSet() *tool.Set {
	if s == nil {
		return nil
	}
	return s.Set
}

func (s *Stack) SetToolSet(set *tool.Set) {
	if s != nil {
		s.Set = set
	}
}

func (s *Stack) CloseProcesses(ctx context.Context, ids []string) error {
	if s == nil || s.Tools == nil {
		return nil
	}
	return s.Tools.CloseSessionProcesses(ctx, ids)
}
