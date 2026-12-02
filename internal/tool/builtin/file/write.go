package file

import (
	"context"
	"encoding/json"
	"io/fs"

	"shelton/internal/model"
	"shelton/internal/tool"
)

const writeSchema = `{
	"type": "object",
	"properties": {
		"path": {"type": "string", "minLength": 1, "description": "File path relative to the workspace root."},
		"content": {"type": "string", "description": "Complete file content. An empty string creates or truncates the file."}
	},
	"required": ["path", "content"],
	"additionalProperties": false
}`

type writeTool struct {
	config *config
}

// Name implements tool.Tool.
func (*writeTool) Name() string { return "write_file" }

// Description implements tool.Tool.
func (*writeTool) Description() string {
	return "Atomically write a text file. Creates the file if needed, preserves existing permissions, and refuses paths outside the workspace or in protected locations."
}

// Schema implements tool.Tool.
func (*writeTool) Schema() json.RawMessage { return json.RawMessage(writeSchema) }

// Toolset implements tool.Tool.
func (*writeTool) Toolset() string { return "core" }

// IsAvailable implements tool.Tool.
func (t *writeTool) IsAvailable(context.Context) bool {
	return t.config != nil && t.config.environment != nil
}

type writeArguments struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

type writeResult struct {
	Path         string `json:"path"`
	BytesWritten int    `json:"bytes_written"`
	Created      bool   `json:"created"`
}

// Execute implements tool.Tool.
func (t *writeTool) Execute(ctx context.Context, call tool.Call) (tool.Result, error) {
	var args writeArguments
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return tool.Result{}, tool.Errorf(tool.CodeInvalidArguments, "invalid write_file arguments")
	}
	if err := requirePath(ctx, args.Path); err != nil {
		return tool.Result{}, err
	}
	display := displayPath(args.Path)

	permission := fs.FileMode(0o644)
	created := false
	info, err := t.config.environment.Stat(ctx, args.Path)
	switch {
	case err == nil:
		permission = info.Mode.Perm()
		if permission == 0 {
			permission = 0o644
		}
	case model.IsCode(err, model.CodeNotFound):
		created = true
	default:
		return tool.Result{}, mapEnvironmentError(err, display)
	}

	handle, err := t.config.beginCheckpoint(ctx, t.Name())
	if err != nil {
		return tool.Result{}, err
	}
	if err := t.config.environment.WriteFile(ctx, args.Path, []byte(args.Content), permission); err != nil {
		t.config.abortCheckpoint(ctx, handle)
		return tool.Result{}, mapEnvironmentError(err, display)
	}
	if err := t.config.finishCheckpoint(ctx, handle, []string{args.Path}); err != nil {
		return tool.Result{}, err
	}
	return marshalResult(writeResult{
		Path:         display,
		BytesWritten: len(args.Content),
		Created:      created,
	})
}
