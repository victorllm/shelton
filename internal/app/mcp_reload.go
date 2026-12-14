package app

import (
	"context"
	"strings"

	"shelton/internal/model"
	"shelton/internal/tool"
)

// ReloadMCP re-discovers MCP tools and refreshes the frozen tool snapshots.
// Sessions that are running or queued are left untouched and reported as a
// conflict; idle sessions are rebuilt with the new snapshot.
func (r *Runtime) ReloadMCP(ctx context.Context) ([]string, error) {
	if r == nil || r.mcp == nil {
		return nil, model.NewError(model.CodeUnavailable, "app.runtime.mcp",
			"MCP is not configured")
	}
	if ctx == nil {
		return nil, model.NewError(model.CodeInvalidInput, "app.runtime.mcp", "context is nil")
	}
	names, err := r.mcp.Reload(ctx)
	if err != nil {
		return nil, model.WrapError(model.CodeUnavailable, "app.runtime.mcp", err)
	}
	r.createMu.Lock()
	defer r.createMu.Unlock()

	// Check every resident session first so a busy session cannot cause a
	// partially refreshed runtime.
	r.mu.Lock()
	sessions := make([]*runtimeSession, 0, len(r.sessions))
	for _, managed := range r.sessions {
		sessions = append(sessions, managed)
	}
	r.mu.Unlock()
	for _, managed := range sessions {
		if managed.actor.State() != "idle" || managed.actor.Pending() > 0 {
			return nil, model.NewError(model.CodeConflict, "app.runtime.mcp",
				"cannot reload MCP while a turn is running or queued")
		}
	}
	refresh := func(tools *chatTools) (*tool.Set, error) {
		if tools == nil {
			return nil, nil
		}
		tools.registry.UnregisterToolsetPrefix("mcp:")
		if _, err := r.mcp.RegisterTools(tools.registry, r.approvals); err != nil {
			return nil, model.WrapError(model.CodeInternal, "app.runtime.mcp", err)
		}
		return tools.Freeze(ctx)
	}
	if r.tools != nil {
		set, err := refresh(r.tools)
		if err != nil {
			return nil, err
		}
		r.toolSet = set
	}
	r.workspaceMu.Lock()
	stacks := make([]*workspaceStack, 0, len(r.workspaceStacks))
	for _, stack := range r.workspaceStacks {
		stacks = append(stacks, stack)
	}
	r.workspaceMu.Unlock()
	for _, stack := range stacks {
		set, err := refresh(stack.tools)
		if err != nil {
			return nil, err
		}
		stack.set = set
	}
	updated := make([]string, 0, len(sessions))
	for _, managed := range sessions {
		if managed.actor.State() != "idle" || managed.actor.Pending() > 0 {
			continue
		}
		managed.lifecycle.Lock()
		managed.switching.Store(true)
		set := r.toolSet
		if !sameWorkspace(managed.workspace, r.defaultWorkspace) && managed.stack != nil {
			set = managed.stack.set
		}
		if managed.stack != nil {
			managed.stack.set = set
		}
		runner, err := managed.newRunner(managed.currentModel())
		if err != nil {
			managed.switching.Store(false)
			managed.lifecycle.Unlock()
			return names, err
		}
		if err := managed.actor.SwapRunner(runner); err != nil {
			managed.switching.Store(false)
			managed.lifecycle.Unlock()
			return names, err
		}
		managed.runner = runner
		managed.switching.Store(false)
		managed.lifecycle.Unlock()
		updated = append(updated, managed.key)
	}
	_ = strings.TrimSpace
	_ = updated
	return names, nil
}
