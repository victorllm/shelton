package file

import (
	"context"
	"encoding/json"
	"io/fs"
	"strings"

	"shelton/internal/tool"
)

const patchSchema = `{
	"type": "object",
	"properties": {
		"path": {"type": "string", "minLength": 1, "description": "File path relative to the workspace root."},
		"old_string": {"type": "string", "minLength": 1, "description": "Exact text to replace."},
		"new_string": {"type": "string", "description": "Replacement text. Use an empty string to delete."},
		"replace_all": {"type": "boolean", "description": "Replace every occurrence instead of requiring a unique match."}
	},
	"required": ["path", "old_string", "new_string"],
	"additionalProperties": false
}`

type patchTool struct {
	config *config
}

// Name implements tool.Tool.
func (*patchTool) Name() string { return "patch" }

// Description implements tool.Tool.
func (*patchTool) Description() string {
	return "Replace exact text in a text file. By default old_string must occur exactly once; set replace_all to replace every occurrence. Writes are atomic."
}

// Schema implements tool.Tool.
func (*patchTool) Schema() json.RawMessage { return json.RawMessage(patchSchema) }

// Toolset implements tool.Tool.
func (*patchTool) Toolset() string { return "core" }

// IsAvailable implements tool.Tool.
func (t *patchTool) IsAvailable(context.Context) bool {
	return t.config != nil && t.config.environment != nil
}

type patchArguments struct {
	Path       string  `json:"path"`
	OldString  *string `json:"old_string"`
	NewString  *string `json:"new_string"`
	ReplaceAll bool    `json:"replace_all"`
}

type patchResult struct {
	Path         string `json:"path"`
	Replacements int    `json:"replacements"`
	Changed      bool   `json:"changed"`
	SizeBytes    int    `json:"size_bytes"`
}

type patchPlan struct {
	path       string
	display    string
	oldString  string
	newString  string
	replaceAll bool
}

func (t *patchTool) preparePlan(call tool.Call) (patchPlan, error) {
	var args patchArguments
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return patchPlan{}, tool.Errorf(tool.CodeInvalidArguments, "invalid patch arguments")
	}
	if args.OldString == nil || *args.OldString == "" {
		return patchPlan{}, tool.NewError(tool.CodeInvalidArguments, "old_string is required")
	}
	if args.NewString == nil {
		return patchPlan{}, tool.NewError(tool.CodeInvalidArguments, "new_string is required")
	}
	return patchPlan{
		path: args.Path, display: displayPath(args.Path),
		oldString: *args.OldString, newString: *args.NewString, replaceAll: args.ReplaceAll,
	}, nil
}

// Execute implements tool.Tool.
func (t *patchTool) Execute(ctx context.Context, call tool.Call) (tool.Result, error) {
	if ctx == nil {
		return tool.Result{}, tool.NewError(tool.CodeInvalidArguments, "context is nil")
	}
	var args patchArguments
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return tool.Result{}, tool.Errorf(tool.CodeInvalidArguments, "invalid patch arguments")
	}
	if err := requirePath(ctx, args.Path); err != nil {
		return tool.Result{}, err
	}
	plan, err := t.preparePlan(call)
	if err != nil {
		return tool.Result{}, err
	}
	return t.executePlan(ctx, plan)
}

func (t *patchTool) executePlan(ctx context.Context, plan patchPlan) (tool.Result, error) {
	info, err := t.config.environment.Stat(ctx, plan.path)
	if err != nil {
		return tool.Result{}, mapExecutionError(ctx, err, plan.display)
	}
	if info.Size > t.config.maxReadBytes {
		return tool.Result{}, tool.Errorf(CodeFileTooLarge, "%s: file is %d bytes; maximum is %d", plan.display, info.Size, t.config.maxReadBytes)
	}
	data, err := t.config.environment.ReadFile(ctx, plan.path, 0, 0)
	if err != nil {
		return tool.Result{}, mapExecutionError(ctx, err, plan.display)
	}
	if int64(len(data)) > t.config.maxReadBytes {
		return tool.Result{}, tool.Errorf(CodeFileTooLarge, "%s: file exceeds %d bytes", plan.display, t.config.maxReadBytes)
	}
	if looksBinary(data) {
		return tool.Result{}, tool.Errorf(CodeBinaryFile, "%s: file appears to be binary", plan.display)
	}

	content := string(data)
	count := strings.Count(content, plan.oldString)
	if count == 0 {
		return tool.Result{}, tool.Errorf(CodePatchConflict, "%s: old_string was not found", plan.display)
	}
	if count > 1 && !plan.replaceAll {
		return tool.Result{}, tool.Errorf(CodePatchConflict,
			"%s: old_string occurs %d times; provide more context or set replace_all", plan.display, count)
	}
	replacements := count
	if !plan.replaceAll {
		replacements = 1
	}
	updated := strings.Replace(content, plan.oldString, plan.newString, replacements)
	changed := updated != content

	permission := info.Mode.Perm()
	if permission == 0 {
		permission = fs.FileMode(0o644)
	}
	if changed {
		handle, err := t.config.beginCheckpoint(ctx, t.Name())
		if err != nil {
			return tool.Result{}, err
		}
		if err := t.config.environment.WriteFile(ctx, plan.path, []byte(updated), permission); err != nil {
			t.config.abortCheckpoint(ctx, handle)
			return tool.Result{}, mapExecutionError(ctx, err, plan.display)
		}
		if err := t.config.finishCheckpoint(ctx, handle, []string{plan.path}); err != nil {
			return tool.Result{}, err
		}
	}
	return marshalResult(patchResult{
		Path:         plan.display,
		Replacements: replacements,
		Changed:      changed,
		SizeBytes:    len(updated),
	})
}
