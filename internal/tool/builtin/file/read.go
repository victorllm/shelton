package file

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"shelton/internal/tool"
)

const readSchema = `{
	"type": "object",
	"properties": {
		"path": {"type": "string", "minLength": 1, "description": "File path relative to the workspace root."},
		"offset": {"type": "integer", "minimum": 1, "description": "First line to read (1-based). Defaults to 1."},
		"limit": {"type": "integer", "minimum": 1, "maximum": 5000, "description": "Maximum number of lines to return. Defaults to 2000, maximum 5000."}
	},
	"required": ["path"],
	"additionalProperties": false
}`

type readTool struct {
	config *config
}

// Name implements tool.Tool.
func (*readTool) Name() string { return "read_file" }

// Description implements tool.Tool.
func (*readTool) Description() string {
	return "Read a text file with line numbers. Supports offset and limit, rejects binary files, and refuses paths outside the workspace or in protected locations."
}

// Schema implements tool.Tool.
func (*readTool) Schema() json.RawMessage { return json.RawMessage(readSchema) }

// Toolset implements tool.Tool.
func (*readTool) Toolset() string { return "core" }

// IsAvailable implements tool.Tool.
func (t *readTool) IsAvailable(context.Context) bool {
	return t.config != nil && t.config.environment != nil
}

type readArguments struct {
	Path   string `json:"path"`
	Offset *int   `json:"offset"`
	Limit  *int   `json:"limit"`
}

type readResult struct {
	Path       string `json:"path"`
	StartLine  int    `json:"start_line"`
	EndLine    int    `json:"end_line"`
	TotalLines int    `json:"total_lines"`
	SizeBytes  int64  `json:"size_bytes"`
	Content    string `json:"content"`
	Truncated  bool   `json:"truncated,omitempty"`
	HasMore    bool   `json:"has_more,omitempty"`
	NextOffset int    `json:"next_offset,omitempty"`
}

type readPlan struct {
	path    string
	display string
	offset  int
	limit   int
}

func (t *readTool) preparePlan(call tool.Call) (readPlan, error) {
	var args readArguments
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return readPlan{}, tool.Errorf(tool.CodeInvalidArguments, "invalid read_file arguments")
	}
	offset := 1
	if args.Offset != nil {
		offset = *args.Offset
	}
	limit := defaultReadLines
	if limit > t.config.maxReadLines {
		limit = t.config.maxReadLines
	}
	if args.Limit != nil {
		limit = *args.Limit
	}
	if offset <= 0 {
		return readPlan{}, tool.NewError(tool.CodeInvalidArguments, "offset must be at least 1")
	}
	if limit <= 0 {
		return readPlan{}, tool.NewError(tool.CodeInvalidArguments, "limit must be at least 1")
	}
	if limit > t.config.maxReadLines {
		return readPlan{}, tool.Errorf(tool.CodeInvalidArguments, "limit exceeds the maximum of %d lines", t.config.maxReadLines)
	}
	return readPlan{path: args.Path, display: displayPath(args.Path), offset: offset, limit: limit}, nil
}

// Execute implements tool.Tool.
func (t *readTool) Execute(ctx context.Context, call tool.Call) (tool.Result, error) {
	if ctx == nil {
		return tool.Result{}, tool.NewError(tool.CodeInvalidArguments, "context is nil")
	}
	var args readArguments
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return tool.Result{}, tool.Errorf(tool.CodeInvalidArguments, "invalid read_file arguments")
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

func (t *readTool) executePlan(ctx context.Context, plan readPlan) (tool.Result, error) {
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

	lines := splitLines(data)
	content, endLine, truncated, hasMore := formatReadLines(lines, plan.offset, plan.limit, t.config.maxOutputChars)
	result := readResult{
		Path:       plan.display,
		StartLine:  plan.offset,
		EndLine:    endLine,
		TotalLines: len(lines),
		SizeBytes:  info.Size,
		Content:    content,
		Truncated:  truncated,
		HasMore:    hasMore,
	}
	if hasMore {
		result.NextOffset = endLine + 1
	}
	return marshalResult(result)
}

func formatReadLines(lines []string, offset, limit, budget int) (content string, endLine int, truncated, hasMore bool) {
	total := len(lines)
	if offset > total {
		return "", offset - 1, false, false
	}
	start := offset - 1
	end := start + limit
	if end > total {
		end = total
	}

	var builder strings.Builder
	used := 0
	last := start - 1
	for index := start; index < end; index++ {
		line := strings.TrimSuffix(lines[index], "\r")
		line, lineTruncated := truncateLine(line, maxLineRunes)
		prefix := fmt.Sprintf("%6d\t", index+1)
		newline := 0
		if index > start {
			newline = 1
		}
		remaining := budget - used - newline - utf8.RuneCountInString(prefix)
		if remaining <= 0 {
			truncated = true
			break
		}
		if utf8.RuneCountInString(line) > remaining {
			line = truncateRunes(line, remaining)
			lineTruncated = true
		}
		if lineTruncated {
			truncated = true
		}
		if newline == 1 {
			builder.WriteByte('\n')
			used++
		}
		builder.WriteString(prefix)
		builder.WriteString(line)
		used += utf8.RuneCountInString(prefix) + utf8.RuneCountInString(line)
		last = index
	}
	endLine = last + 1
	if last < start {
		endLine = start
	}
	return builder.String(), endLine, truncated, end < total || last < end-1
}
