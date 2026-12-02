package terminal

import (
	"context"

	"shelton/internal/approval"
	"shelton/internal/checkpoint"
	"shelton/internal/tool"
)

func (t *Tool) beginCheckpoint(ctx context.Context) (*checkpoint.Handle, error) {
	if t.checkpoints == nil {
		return nil, nil
	}
	handle, err := t.checkpoints.Begin(ctx, checkpoint.Meta{
		SessionID: approval.SessionFromContext(ctx),
		Tool:      t.Name(),
	})
	if err != nil {
		return nil, tool.Errorf(tool.CodeToolError, "checkpoint failed: %v", err)
	}
	return handle, nil
}

func (t *Tool) finishCheckpoint(ctx context.Context, handle *checkpoint.Handle) error {
	if handle == nil {
		return nil
	}
	// A nil path hint asks the manager to diff the workspace, which discovers
	// paths modified by arbitrary shell commands.
	if err := t.checkpoints.Finish(ctx, handle, nil); err != nil {
		return tool.Errorf(tool.CodeToolError, "checkpoint failed: %v", err)
	}
	return nil
}
