// Package terminal provides the terminal tool: a shell command runner backed
// by an env.Environment. Foreground commands are bounded by timeout and output
// limits; background commands return a process id managed by the process
// registry.
package terminal

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"

	"shelton/internal/checkpoint"
	"shelton/internal/env"
	"shelton/internal/model"
	"shelton/internal/policy"
	"shelton/internal/security/shell"
	"shelton/internal/tool"
	"shelton/internal/tool/builtin/process"
)

const (
	defaultCommandTimeout = 120 * time.Second
	maxCommandTimeout     = 600 * time.Second
)

const schema = `{
	"type": "object",
	"properties": {
		"command": {"type": "string", "minLength": 1, "description": "Shell command to run."},
		"timeout": {"type": "number", "minimum": 0.001, "maximum": 600, "description": "Timeout in seconds for a foreground command. Defaults to 120, maximum 600."},
		"background": {"type": "boolean", "description": "Run in the background and return a process_id."},
		"cwd": {"type": "string", "minLength": 1, "description": "Working directory; relative paths resolve against the workspace root."}
	},
	"required": ["command"],
	"additionalProperties": false
}`

// Options configures the terminal tool.
type Options struct {
	Environment    env.Environment
	Processes      *process.Manager
	DefaultTimeout time.Duration
	MaxTimeout     time.Duration
	// ContainerBackend is retained for compatibility with callers built before
	// Policy V2. Isolation is evaluated by PolicyEngine from trusted backend
	// capabilities; the terminal tool never makes the isolation decision.
	ContainerBackend bool
	// Checkpoints, when non-nil, snapshots the workspace before a foreground
	// command. Background commands are not covered.
	Checkpoints *checkpoint.Manager
}

// Tool implements tool.Tool for shell commands.
type Tool struct {
	environment      env.Environment
	processes        *process.Manager
	defaultTimeout   time.Duration
	maxTimeout       time.Duration
	containerBackend bool
	checkpoints      *checkpoint.Manager
}

// New creates a terminal tool. A process manager is optional; without one,
// background execution is unavailable.
func New(options Options) (*Tool, error) {
	if options.Environment == nil {
		return nil, errors.New("terminal: environment is nil")
	}
	maxTimeout := options.MaxTimeout
	if maxTimeout <= 0 {
		maxTimeout = maxCommandTimeout
	}
	if maxTimeout > maxCommandTimeout {
		maxTimeout = maxCommandTimeout
	}
	defaultTimeout := options.DefaultTimeout
	if defaultTimeout <= 0 {
		defaultTimeout = defaultCommandTimeout
	}
	if defaultTimeout > maxTimeout {
		defaultTimeout = maxTimeout
	}
	return &Tool{
		environment:      options.Environment,
		processes:        options.Processes,
		defaultTimeout:   defaultTimeout,
		maxTimeout:       maxTimeout,
		containerBackend: options.ContainerBackend,
		checkpoints:      options.Checkpoints,
	}, nil
}

// Register adds the terminal tool to a registry.
func Register(registry *tool.Registry, options Options) error {
	instance, err := New(options)
	if err != nil {
		return err
	}
	return registry.Register(instance)
}

// Name implements tool.Tool.
func (*Tool) Name() string { return "terminal" }

// Description implements tool.Tool.
func (*Tool) Description() string {
	return "Run a shell command. Foreground commands return exit code, stdout and stderr; background commands return a process id."
}

// Schema implements tool.Tool.
func (*Tool) Schema() json.RawMessage { return json.RawMessage(schema) }

// Toolset implements tool.Tool.
func (*Tool) Toolset() string { return "core" }

// IsAvailable implements tool.Tool.
func (t *Tool) IsAvailable(context.Context) bool { return t.environment != nil }

type arguments struct {
	Command    string   `json:"command"`
	Timeout    *float64 `json:"timeout"`
	Background bool     `json:"background"`
	Cwd        string   `json:"cwd"`
}

type foregroundResult struct {
	ExitCode   int    `json:"exit_code"`
	Stdout     string `json:"stdout,omitempty"`
	Stderr     string `json:"stderr,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	TimedOut   bool   `json:"timed_out,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
}

type backgroundResult struct {
	ProcessID string `json:"process_id"`
	PID       int    `json:"pid"`
	Command   string `json:"command"`
	Running   bool   `json:"running"`
}

// Execute implements tool.Tool for direct callers. Registry-managed calls use
// Prepare and execute the prepared closure only after authorization.
func (t *Tool) Execute(ctx context.Context, call tool.Call) (tool.Result, error) {
	if ctx == nil {
		return tool.Result{}, tool.NewError(tool.CodeInvalidArguments, "context is nil")
	}
	execution, err := t.parseExecution(call)
	if err != nil {
		return tool.Result{}, err
	}
	return t.runExecution(ctx, execution)
}

type preparedExecution struct {
	command    string
	cwd        string
	background bool
	timeout    time.Duration
}

func (t *Tool) parseExecution(call tool.Call) (preparedExecution, error) {
	var args arguments
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return preparedExecution{}, tool.Errorf(tool.CodeInvalidArguments, "invalid terminal arguments")
	}
	command := strings.TrimSpace(args.Command)
	if command == "" {
		return preparedExecution{}, tool.NewError(tool.CodeInvalidArguments, "command is required")
	}
	execution := preparedExecution{command: command, cwd: args.Cwd, background: args.Background}
	if args.Background {
		if args.Timeout != nil {
			return preparedExecution{}, tool.NewError(tool.CodeInvalidArguments, "timeout cannot be used with background")
		}
		if t.processes == nil {
			return preparedExecution{}, tool.NewError(tool.CodeToolError, "background processes are not available")
		}
		return execution, nil
	}
	timeout, err := t.foregroundTimeout(args.Timeout)
	if err != nil {
		return preparedExecution{}, err
	}
	execution.timeout = timeout
	return execution, nil
}

func (t *Tool) runExecution(ctx context.Context, execution preparedExecution) (tool.Result, error) {
	// Defense in depth: a policy decision must already exist, and the hard
	// blacklist is re-checked immediately before execution. Execution can only
	// tighten a policy allow into a block; it can never create an allow.
	if !policy.Evaluated(ctx) {
		return tool.Result{}, tool.NewError(tool.CodeApprovalRequired,
			"terminal commands must be invoked through the policy gate")
	}
	assessment := shell.AssessInDir(execution.command, execution.cwd)
	if assessment.Blocked() {
		return tool.Result{}, tool.NewError(tool.CodeCommandBlocked,
			"command blocked by hard blacklist: "+assessment.Summary())
	}
	if execution.background {
		// A background process outlives this call, so its post-command diff
		// cannot be captured here. It remains outside checkpoint coverage.
		return t.startBackground(ctx, execution.command, execution.cwd)
	}
	handle, err := t.beginCheckpoint(ctx)
	if err != nil {
		return tool.Result{}, err
	}
	result, execErr := t.environment.Exec(ctx, env.ExecSpec{
		Command: execution.command,
		Cwd:     execution.cwd,
		Timeout: execution.timeout,
	})
	finishErr := t.finishCheckpoint(ctx, handle)
	if execErr != nil {
		// The command may have failed after modifying files; the post-state
		// diff above still records them when possible.
		return tool.Result{}, mapEnvironmentError(execErr)
	}
	if finishErr != nil {
		return tool.Result{}, finishErr
	}
	payload, err := model.MarshalStable(foregroundResult{
		ExitCode:   result.ExitCode,
		Stdout:     result.Stdout,
		Stderr:     result.Stderr,
		DurationMS: result.Duration.Milliseconds(),
		TimedOut:   result.TimedOut,
		Truncated:  result.Truncated,
	})
	if err != nil {
		return tool.Result{}, tool.Errorf(tool.CodeToolError, "encode terminal result")
	}
	return tool.Result{Content: string(payload), IsError: result.TimedOut}, nil
}

func (t *Tool) startBackground(ctx context.Context, command, cwd string) (tool.Result, error) {
	if t.processes == nil {
		return tool.Result{}, tool.NewError(tool.CodeToolError, "background processes are not available")
	}
	status, err := t.processes.Start(ctx, t.environment, env.ExecSpec{Command: command, Cwd: cwd})
	if err != nil {
		return tool.Result{}, mapEnvironmentError(err)
	}
	payload, err := model.MarshalStable(backgroundResult{
		ProcessID: status.ID,
		PID:       status.PID,
		Command:   command,
		Running:   status.Running,
	})
	if err != nil {
		return tool.Result{}, tool.Errorf(tool.CodeToolError, "encode background result")
	}
	return tool.Result{Content: string(payload)}, nil
}

func (t *Tool) foregroundTimeout(raw *float64) (time.Duration, error) {
	if raw == nil {
		return t.defaultTimeout, nil
	}
	seconds := *raw
	if seconds <= 0 || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return 0, tool.NewError(tool.CodeInvalidArguments, "timeout must be a positive number of seconds")
	}
	if seconds > t.maxTimeout.Seconds() {
		return 0, tool.Errorf(tool.CodeInvalidArguments, "timeout exceeds the maximum of %.0f seconds", t.maxTimeout.Seconds())
	}
	timeout := time.Duration(seconds * float64(time.Second))
	if timeout <= 0 {
		return 0, tool.NewError(tool.CodeInvalidArguments, "timeout is too small")
	}
	return timeout, nil
}

func mapEnvironmentError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.Is(err, process.ErrLimit):
		return tool.NewError("PROCESS_LIMIT", "too many background processes")
	case errors.Is(err, process.ErrClosed):
		return tool.NewError(tool.CodeToolError, "background processes are shut down")
	case model.IsCode(err, model.CodeInvalidInput):
		return tool.Errorf(tool.CodeInvalidArguments, "%v", err)
	default:
		return tool.Errorf(tool.CodeToolError, "terminal: %v", err)
	}
}
