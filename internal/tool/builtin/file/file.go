// Package file provides the core file tools: read_file, write_file, patch and
// search_files. All path resolution, containment and symbolic-link checks are
// delegated to the execution environment; these tools never open paths
// directly.
package file

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"shelton/internal/checkpoint"
	"shelton/internal/env"
	"shelton/internal/model"
	"shelton/internal/security"
	"shelton/internal/tool"
)

const (
	defaultReadLines     = 2_000
	maxReadLines         = 5_000
	defaultReadBytes     = 2 << 20
	defaultOutputChars   = 40_000
	maxOutputChars       = 45_000
	maxLineRunes         = 2_000
	maxMatchRunes        = 500
	defaultSearchLimit   = 200
	maxSearchLimit       = 1_000
	defaultSearchBytes   = 1 << 20
	searchBudgetOverhead = 24
)

// Structured tool error codes. They are stable so models can correct calls
// without parsing prose.
const (
	CodeInvalidPath       tool.ErrorCode = "INVALID_PATH"
	CodeFileNotFound      tool.ErrorCode = "FILE_NOT_FOUND"
	CodeFileTooLarge      tool.ErrorCode = "FILE_TOO_LARGE"
	CodeBinaryFile        tool.ErrorCode = "BINARY_FILE"
	CodePatchConflict     tool.ErrorCode = "PATCH_CONFLICT"
	CodeSecurityViolation tool.ErrorCode = tool.CodeSecurityViolation
)

// Options configures the file tools. Zero values select package defaults.
type Options struct {
	// Environment performs all file operations and enforces path safety.
	Environment env.Environment
	// MaxReadLines bounds read_file's line limit. Defaults to 5000 and is
	// capped at the schema maximum.
	MaxReadLines int
	// MaxReadBytes bounds the size of a file read or patched. Defaults to
	// 2 MiB and is capped at env.DefaultMaxFileBytes.
	MaxReadBytes int64
	// MaxOutputChars bounds textual tool output before the registry applies
	// its own result limit.
	MaxOutputChars int
	// MaxSearchResults bounds search_files' default and maximum result count.
	// Defaults to 200 and is capped at 1000.
	MaxSearchResults int
	// MaxSearchFileBytes bounds each file inspected by search_files. Defaults
	// to 1 MiB.
	MaxSearchFileBytes int64
	// ExcludeDirs names directory basenames skipped by search_files. A nil
	// slice uses common build/cache directories; an empty slice disables the
	// exclusion list.
	ExcludeDirs []string
	// Checkpoints, when non-nil, snapshots the workspace before write_file or
	// patch modifies a file. A snapshot failure aborts the write.
	Checkpoints *checkpoint.Manager
}

type config struct {
	environment        env.Environment
	maxReadLines       int
	maxReadBytes       int64
	maxOutputChars     int
	maxSearchResults   int
	maxSearchFileBytes int64
	excludeDirs        []string
	checkpoints        *checkpoint.Manager
}

var defaultExcludeDirs = []string{
	".git", ".hg", ".svn", ".shelton",
	"node_modules", "vendor", "dist", "build", "target",
	".venv", "__pycache__",
}

func normalize(options Options) (*config, error) {
	if options.Environment == nil {
		return nil, errors.New("file: environment is nil")
	}
	cfg := &config{
		environment:        options.Environment,
		maxReadLines:       options.MaxReadLines,
		maxReadBytes:       options.MaxReadBytes,
		maxOutputChars:     options.MaxOutputChars,
		maxSearchResults:   options.MaxSearchResults,
		maxSearchFileBytes: options.MaxSearchFileBytes,
		checkpoints:        options.Checkpoints,
	}
	if cfg.maxReadLines <= 0 {
		cfg.maxReadLines = maxReadLines
	}
	if cfg.maxReadLines > maxReadLines {
		cfg.maxReadLines = maxReadLines
	}
	if cfg.maxReadBytes <= 0 {
		cfg.maxReadBytes = defaultReadBytes
	}
	if cfg.maxReadBytes > env.DefaultMaxFileBytes {
		cfg.maxReadBytes = env.DefaultMaxFileBytes
	}
	if cfg.maxOutputChars <= 0 {
		cfg.maxOutputChars = defaultOutputChars
	}
	if cfg.maxOutputChars > maxOutputChars {
		cfg.maxOutputChars = maxOutputChars
	}
	if cfg.maxSearchResults <= 0 {
		cfg.maxSearchResults = defaultSearchLimit
	}
	if cfg.maxSearchResults > maxSearchLimit {
		cfg.maxSearchResults = maxSearchLimit
	}
	if cfg.maxSearchFileBytes <= 0 {
		cfg.maxSearchFileBytes = defaultSearchBytes
	}
	if cfg.maxSearchFileBytes > env.DefaultMaxFileBytes {
		cfg.maxSearchFileBytes = env.DefaultMaxFileBytes
	}
	excludes := options.ExcludeDirs
	if excludes == nil {
		excludes = defaultExcludeDirs
	}
	cfg.excludeDirs = append([]string(nil), excludes...)
	return cfg, nil
}

// Register adds read_file, write_file, patch and search_files to a registry.
func Register(registry *tool.Registry, options Options) error {
	cfg, err := normalize(options)
	if err != nil {
		return err
	}
	tools := []tool.Tool{
		&readTool{config: cfg},
		&writeTool{config: cfg},
		&patchTool{config: cfg},
		&searchTool{config: cfg},
	}
	for _, instance := range tools {
		if err := registry.Register(instance); err != nil {
			return err
		}
	}
	return nil
}

func marshalResult(value any) (tool.Result, error) {
	payload, err := model.MarshalStable(value)
	if err != nil {
		return tool.Result{}, tool.Errorf(tool.CodeToolError, "encode file result")
	}
	return tool.Result{Content: string(payload)}, nil
}

func mapExecutionError(ctx context.Context, err error, path string) error {
	if _, bound := tool.ExecutionBindingFromContext(ctx); bound {
		if errors.Is(err, security.ErrPathEscape) || errors.Is(err, security.ErrProtectedPath) ||
			errors.Is(err, security.ErrDanglingSymlink) {
			return tool.Errorf(tool.CodeSecurityViolation,
				"%s: path violated policy at execution time", path)
		}
	}
	return mapEnvironmentError(err, path)
}

func mapEnvironmentError(err error, path string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.Is(err, env.ErrFileTooLarge):
		return tool.Errorf(CodeFileTooLarge, "%s: file exceeds the size limit", path)
	case errors.Is(err, security.ErrPathEscape):
		return tool.Errorf(CodeInvalidPath, "%s: path escapes the workspace root", path)
	case errors.Is(err, security.ErrProtectedPath):
		return tool.Errorf(CodeInvalidPath, "%s: path is protected", path)
	case errors.Is(err, security.ErrNotRegular):
		return tool.Errorf(CodeInvalidPath, "%s: path is not a regular file", path)
	case errors.Is(err, security.ErrNotDirectory):
		return tool.Errorf(CodeInvalidPath, "%s: path is not a directory", path)
	case errors.Is(err, security.ErrDanglingSymlink):
		return tool.Errorf(CodeInvalidPath, "%s: path is a dangling symbolic link", path)
	case errors.Is(err, security.ErrEmptyPath), errors.Is(err, security.ErrInvalidPath):
		return tool.Errorf(tool.CodeInvalidArguments, "%s: invalid path", path)
	case errors.Is(err, security.ErrParentNotFound):
		return tool.Errorf(CodeFileNotFound, "%s: parent directory does not exist", path)
	case model.IsCode(err, model.CodeNotFound):
		return tool.Errorf(CodeFileNotFound, "%s: file does not exist", path)
	case model.IsCode(err, model.CodeInvalidInput):
		return tool.Errorf(tool.CodeInvalidArguments, "%s: %v", path, err)
	default:
		return tool.Errorf(tool.CodeToolError, "%s: %v", path, err)
	}
}

func truncateRunes(value string, limit int) string {
	if limit <= 0 || utf8.RuneCountInString(value) <= limit {
		return value
	}
	return string([]rune(value)[:limit])
}

func truncateLine(value string, limit int) (string, bool) {
	if limit <= 0 {
		return value, false
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value, false
	}
	return string(runes[:limit]), true
}

func displayPath(path string) string {
	if path == "" {
		return "."
	}
	return filepath.ToSlash(path)
}

func looksBinary(data []byte) bool {
	// A NUL byte is the classic binary marker; invalid UTF-8 is rejected too so
	// tool output never carries replacement characters that hide file contents.
	return bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data)
}

func splitLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) > 1 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func requirePath(ctx context.Context, path string) error {
	if ctx == nil {
		return tool.NewError(tool.CodeInvalidArguments, "context is nil")
	}
	if path == "" {
		return tool.NewError(CodeInvalidPath, "path is required")
	}
	return nil
}
