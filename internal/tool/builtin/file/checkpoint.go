package file

import (
	"context"

	"shelton/internal/approval"
	"shelton/internal/checkpoint"
	"shelton/internal/tool"
)

func (c *config) beginCheckpoint(ctx context.Context, toolName string) (*checkpoint.Handle, error) {
	if c.checkpoints == nil {
		return nil, nil
	}
	handle, err := c.checkpoints.Begin(ctx, checkpoint.Meta{
		SessionID: approval.SessionFromContext(ctx),
		Tool:      toolName,
	})
	if err != nil {
		return nil, checkpointToolError(err)
	}
	return handle, nil
}

func (c *config) finishCheckpoint(ctx context.Context, handle *checkpoint.Handle, paths []string) error {
	if handle == nil {
		return nil
	}
	if err := c.checkpoints.Finish(ctx, handle, paths); err != nil {
		return checkpointToolError(err)
	}
	return nil
}

func (c *config) abortCheckpoint(ctx context.Context, handle *checkpoint.Handle) {
	if handle == nil {
		return
	}
	_ = c.checkpoints.Abort(ctx, handle)
}

func checkpointToolError(err error) error {
	return tool.Errorf(tool.CodeToolError, "checkpoint failed: %v", err)
}
