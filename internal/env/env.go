// Package env defines the execution environment contract shared by shell,
// file and code tools. Implementations may run locally, in a container or over
// SSH; tools must not depend on the concrete backend.
package env

import (
	"context"
	"time"
)

// Environment runs commands and owns their processes. File operations will be
// added with the file tools milestone; M1-03 only needs command execution.
type Environment interface {
	// Exec runs a command to completion. A non-zero exit status is reported in
	// ExecResult, not as an error. Cancellation returns ctx.Err().
	Exec(ctx context.Context, spec ExecSpec) (ExecResult, error)
	// Start launches a background process. The process is not tied to ctx once
	// started; callers use the returned handle to wait for or kill it.
	Start(ctx context.Context, spec ExecSpec) (ProcessHandle, error)
	// Close releases backend resources. It does not kill processes started by
	// Start; the process registry owns their lifecycle.
	Close() error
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
