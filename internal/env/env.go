// Package env defines the execution environment contract shared by shell,
// file and code tools. Implementations may run locally, in a container or over
// SSH; tools must not depend on the concrete backend.
package env

import (
	"context"
	"errors"
	"io/fs"
	"time"
)

const (
	// DefaultMaxFileBytes bounds one ReadFile call. File tools may impose a
	// smaller limit based on their own configuration.
	DefaultMaxFileBytes int64 = 8 << 20
	// DefaultSearchFileBytes bounds each file considered by Grep.
	DefaultSearchFileBytes int64 = 1 << 20
)

// ErrFileTooLarge reports that a file exceeds the backend's read limit.
var ErrFileTooLarge = errors.New("file exceeds the size limit")

// Environment runs commands and owns their processes, and provides the file
// operations used by file tools. File paths resolve against the environment's
// workspace root and are validated by the backend, not by callers.
type Environment interface {
	// Exec runs a command to completion. A non-zero exit status is reported in
	// ExecResult, not as an error. Cancellation returns ctx.Err().
	Exec(ctx context.Context, spec ExecSpec) (ExecResult, error)
	// Start launches a background process. The process is not tied to ctx once
	// started; callers use the returned handle to wait for or kill it.
	Start(ctx context.Context, spec ExecSpec) (ProcessHandle, error)
	// ReadFile reads from an existing regular file. Offset is a zero-based byte
	// offset; limit is a byte count and zero means "to the end". The backend
	// reads the file within its size limit, returning ErrFileTooLarge when the
	// file is larger, then applies offset and limit to the bounded content.
	ReadFile(ctx context.Context, path string, offset, limit int64) ([]byte, error)
	// WriteFile atomically replaces path with data. The parent directory must
	// exist. mode is the permission bits for the new file; zero selects 0644.
	WriteFile(ctx context.Context, path string, data []byte, mode fs.FileMode) error
	// Stat returns metadata for an existing path. Symbolic links are resolved.
	Stat(ctx context.Context, path string) (FileInfo, error)
	// Glob returns workspace-relative paths matching pattern. Patterns use
	// slash-separated glob syntax; a pattern without a slash matches a file's
	// base name.
	Glob(ctx context.Context, pattern string) ([]string, error)
	// Grep searches files under path for pattern, a Go regular expression.
	// Returned paths are workspace-relative.
	Grep(ctx context.Context, pattern, path string, options GrepOptions) ([]Match, error)
	// Close releases backend resources. It does not kill processes started by
	// Start; the process registry owns their lifecycle.
	Close() error
}

// FileInfo is metadata about one path.
type FileInfo struct {
	Path    string
	Size    int64
	Mode    fs.FileMode
	ModTime time.Time
	IsDir   bool
}

// GrepOptions controls a Grep call.
type GrepOptions struct {
	// Glob filters workspace-relative paths; empty matches every file.
	Glob string
	// MaxResults bounds the number of returned matches. Zero selects the
	// backend default.
	MaxResults int
	// MaxFileBytes bounds each file considered. Zero selects
	// DefaultSearchFileBytes.
	MaxFileBytes int64
	// ExcludeDirs names directory basenames to skip entirely.
	ExcludeDirs []string
}

// Match is one matching line from Grep.
type Match struct {
	Path string
	Line int
	Text string
}

// ExecSpec describes one command execution.
type ExecSpec struct {
	// Command is passed to the platform shell.
	Command string
	// Cwd is the working directory. Relative paths resolve against the
	// environment's workspace root.
	Cwd string
	// Timeout bounds foreground execution. Zero means no environment-imposed
	// limit; the caller's context still applies. Start ignores Timeout.
	Timeout time.Duration
}

// ExecResult is the outcome of a foreground command.
type ExecResult struct {
	ExitCode  int
	Stdout    string
	Stderr    string
	TimedOut  bool
	Truncated bool
	Duration  time.Duration
}

// ProcessOutput is a bounded snapshot of a background process's output.
type ProcessOutput struct {
	Stdout    string
	Stderr    string
	Truncated bool
}

// ProcessHandle controls one background process. Implementations must make
// all methods safe for concurrent use.
type ProcessHandle interface {
	// PID returns the process identifier, or 0 if it never started.
	PID() int
	// Done is closed when the process exits.
	Done() <-chan struct{}
	// ExitCode is valid after Done is closed; it returns -1 while running.
	ExitCode() int
	// Kill terminates the whole process group. It is idempotent.
	Kill() error
	// Output returns the bounded output captured so far.
	Output() ProcessOutput
}
