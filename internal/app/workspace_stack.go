package app

import (
	"context"

	"shelton/internal/model"
	"shelton/internal/tool"
)

// workspaceStack is one workspace's tool stack: its own execution environment,
// checkpoint manager, process manager, registry and frozen tool set. MCP
// servers are process-wide, so secondary stacks register the shared manager
// instead of starting their own. The default workspace reuses the stack built
// at startup and is never reference-counted; other stacks are cached per
// canonical workspace and closed when the last session releases them.
type workspaceStack struct {
	workspace string
	tools     *chatTools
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
	if workspace == "" || sameWorkspace(workspace, r.defaultWorkspace) {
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
	key := pathKey(workspace)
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
	built, err := newChatTools(ctx, r.config(), r.paths, r.memories, r.approvals, r.cronService, r.store,
		r.settings().Env, r.version, r.logger, chatToolsConfig{
			workspace: workspace,
			sharedMCP: true,
			mcp:       r.mcp,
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
		key := pathKey(stack.workspace)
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
