// Package local implements env.Environment with os/exec. Commands run in their
// own process group so timeout and cancellation can kill descendants too.
package local

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"shelton/internal/env"
	"shelton/internal/model"
	"shelton/internal/security"
)

// DefaultMaxOutputBytes bounds each captured stream per process.
const DefaultMaxOutputBytes = 16 << 10

const waitDelay = 2 * time.Second

// Options configures a local environment. Zero values select defaults.
type Options struct {
	// WorkspaceRoot resolves relative working directories and file paths.
	// Defaults to the current process working directory.
	WorkspaceRoot string
	// EnvWhitelist names host variables passed to commands. A nil slice uses
	// the safe default list; an empty slice passes only PWD.
	EnvWhitelist []string
	// MaxOutputBytes bounds stdout and stderr independently per command.
	MaxOutputBytes int
	// ProtectedPaths lists files and directories file tools must not touch.
	// Relative entries resolve against WorkspaceRoot. A nil slice uses
	// security.DefaultProtectedPaths; an empty slice disables the list.
	ProtectedPaths []string
	// MaxFileBytes bounds one ReadFile call. Search applies the same ceiling
	// per file unless GrepOptions.MaxFileBytes is smaller.
	MaxFileBytes int64
}

// Local executes commands and file operations on the host.
type Local struct {
	workspaceRoot string
	envWhitelist  []string
	maxOutput     int
	maxFileBytes  int64
	guard         *security.PathGuard
	shell         string
	shellArgs     []string
}

// New creates a local environment.
func New(options Options) (*Local, error) {
	root := options.WorkspaceRoot
	if root == "" {
		workingDirectory, err := os.Getwd()
		if err != nil {
			return nil, fmt.Errorf("resolve workspace root: %w", err)
		}
		root = workingDirectory
	}
	guard, err := security.NewPathGuard(root, options.ProtectedPaths)
	if err != nil {
		return nil, err
	}
	maxOutput := options.MaxOutputBytes
	if maxOutput <= 0 {
		maxOutput = DefaultMaxOutputBytes
	}
	maxFileBytes := options.MaxFileBytes
	if maxFileBytes <= 0 {
		maxFileBytes = env.DefaultMaxFileBytes
	}
	if maxFileBytes > env.DefaultMaxFileBytes {
		maxFileBytes = env.DefaultMaxFileBytes
	}
	whitelist := options.EnvWhitelist
	if whitelist == nil {
		whitelist = defaultEnvWhitelist
	}
	shell, shellArgs := platformShell()
	return &Local{
		workspaceRoot: guard.Root(),
		envWhitelist:  append([]string(nil), whitelist...),
		maxOutput:     maxOutput,
		maxFileBytes:  maxFileBytes,
		guard:         guard,
		shell:         shell,
		shellArgs:     shellArgs,
	}, nil
}

// Exec implements env.Environment.
func (l *Local) Exec(ctx context.Context, spec env.ExecSpec) (env.ExecResult, error) {
	if err := validateSpec(ctx, spec); err != nil {
		return env.ExecResult{}, err
	}
	cmd, err := l.command(spec)
	if err != nil {
		return env.ExecResult{}, err
	}
	stdout := newCapture(l.maxOutput)
	stderr := newCapture(l.maxOutput)
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	started := time.Now()
	if err := cmd.Start(); err != nil {
		return env.ExecResult{}, fmt.Errorf("start command: %w", err)
	}
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	timedOut := false
	var waitErr error
	if spec.Timeout > 0 {
		timer := time.NewTimer(spec.Timeout)
		defer timer.Stop()
		select {
		case waitErr = <-done:
		case <-ctx.Done():
			waitErr = stopAndWait(cmd, done)
			return buildResult(cmd, stdout, stderr, started, false), ctx.Err()
		case <-timer.C:
			select {
			case waitErr = <-done:
			default:
				timedOut = true
				waitErr = stopAndWait(cmd, done)
			}
		}
	} else {
		select {
		case waitErr = <-done:
		case <-ctx.Done():
			waitErr = stopAndWait(cmd, done)
			return buildResult(cmd, stdout, stderr, started, false), ctx.Err()
		}
	}

	result := buildResult(cmd, stdout, stderr, started, timedOut)
	if waitErr != nil && !timedOut && !errors.Is(waitErr, exec.ErrWaitDelay) {
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) {
			return result, fmt.Errorf("wait for command: %w", waitErr)
		}
	}
	return result, nil
}

// Start implements env.Environment.
func (l *Local) Start(ctx context.Context, spec env.ExecSpec) (env.ProcessHandle, error) {
	if err := validateSpec(ctx, spec); err != nil {
		return nil, err
	}
	cmd, err := l.command(spec)
	if err != nil {
		return nil, err
	}
	stdout := newCapture(l.maxOutput)
	stderr := newCapture(l.maxOutput)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start command: %w", err)
	}
	handle := &processHandle{
		cmd:    cmd,
		stdout: stdout,
		stderr: stderr,
		done:   make(chan struct{}),
	}
	go handle.wait()
	return handle, nil
}

// Close implements env.Environment. Background processes are owned by the
// process registry, so the local backend has nothing to release.
func (l *Local) Close() error { return nil }

func (l *Local) command(spec env.ExecSpec) (*exec.Cmd, error) {
	cwd, err := l.resolveCwd(spec.Cwd)
	if err != nil {
		return nil, err
	}
	args := make([]string, 0, len(l.shellArgs)+1)
	args = append(args, l.shellArgs...)
	args = append(args, spec.Command)
	cmd := exec.Command(l.shell, args...)
	cmd.Dir = cwd
	cmd.Env = l.environ(cwd)
	cmd.WaitDelay = waitDelay
	configureProcessGroup(cmd)
	return cmd, nil
}

func (l *Local) resolveCwd(cwd string) (string, error) {
	if cwd == "" {
		return l.workspaceRoot, nil
	}
	if !filepath.IsAbs(cwd) {
		cwd = filepath.Join(l.workspaceRoot, cwd)
	}
	cwd = filepath.Clean(cwd)
	info, err := os.Stat(cwd)
	if err != nil {
		return "", model.WrapErrorf(model.CodeInvalidInput, "env.local.cwd", err, "working directory %q is not accessible", cwd)
	}
	if !info.IsDir() {
		return "", model.NewError(model.CodeInvalidInput, "env.local.cwd", fmt.Sprintf("working directory %q is not a directory", cwd))
	}
	return cwd, nil
}

func (l *Local) environ(cwd string) []string {
	environment := make([]string, 0, len(l.envWhitelist)+1)
	seen := make(map[string]bool, len(l.envWhitelist))
	for _, raw := range l.envWhitelist {
		name := strings.TrimSpace(raw)
		if name == "" || seen[name] || strings.EqualFold(name, "PWD") {
			continue
		}
		seen[name] = true
		if value, ok := os.LookupEnv(name); ok {
			environment = append(environment, name+"="+value)
		}
	}
	return append(environment, "PWD="+cwd)
}

func validateSpec(ctx context.Context, spec env.ExecSpec) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "env.local", "context is nil")
	}
	if strings.TrimSpace(spec.Command) == "" {
		return model.NewError(model.CodeInvalidInput, "env.local", "command is empty")
	}
	if spec.Timeout < 0 {
		return model.NewError(model.CodeInvalidInput, "env.local", "timeout must not be negative")
	}
	return ctx.Err()
}

func stopAndWait(cmd *exec.Cmd, done <-chan error) error {
	terminate(cmd)
	return <-done
}

func terminate(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = killProcessGroup(cmd.Process.Pid)
	_ = cmd.Process.Kill()
}

func buildResult(cmd *exec.Cmd, stdout, stderr *capture, started time.Time, timedOut bool) env.ExecResult {
	stdoutText, stdoutTruncated := stdout.Snapshot()
	stderrText, stderrTruncated := stderr.Snapshot()
	exitCode := -1
	if cmd.ProcessState != nil {
		exitCode = cmd.ProcessState.ExitCode()
	}
	return env.ExecResult{
		ExitCode:  exitCode,
		Stdout:    stdoutText,
		Stderr:    stderrText,
		TimedOut:  timedOut,
		Truncated: stdoutTruncated || stderrTruncated,
		Duration:  time.Since(started),
	}
}

type processHandle struct {
	cmd    *exec.Cmd
	stdout *capture
	stderr *capture
	done   chan struct{}
}

func (p *processHandle) wait() {
	_ = p.cmd.Wait()
	close(p.done)
}

func (p *processHandle) PID() int {
	if p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

func (p *processHandle) Done() <-chan struct{} { return p.done }

func (p *processHandle) ExitCode() int {
	select {
	case <-p.done:
	default:
		return -1
	}
	if p.cmd.ProcessState == nil {
		return -1
	}
	return p.cmd.ProcessState.ExitCode()
}

func (p *processHandle) Kill() error {
	select {
	case <-p.done:
		return nil
	default:
	}
	pid := p.PID()
	if pid == 0 {
		return nil
	}
	if err := killProcessGroup(pid); err != nil {
		return err
	}
	if err := p.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	return nil
}

func (p *processHandle) Output() env.ProcessOutput {
	stdout, stdoutTruncated := p.stdout.Snapshot()
	stderr, stderrTruncated := p.stderr.Snapshot()
	return env.ProcessOutput{
		Stdout:    stdout,
		Stderr:    stderr,
		Truncated: stdoutTruncated || stderrTruncated,
	}
}

func platformShell() (string, []string) {
	if runtime.GOOS == "windows" {
		shell := os.Getenv("COMSPEC")
		if shell == "" {
			shell = "cmd.exe"
		}
		return shell, []string{"/C"}
	}
	return "/bin/sh", []string{"-c"}
}

var defaultEnvWhitelist = []string{
	"PATH",
	"HOME",
	"USER",
	"LOGNAME",
	"SHELL",
	"LANG",
	"LC_ALL",
	"LC_CTYPE",
	"TERM",
	"TMPDIR",
	"TZ",
	"COLORTERM",
	"NO_COLOR",
	"SYSTEMROOT",
	"SystemRoot",
	"SystemDrive",
	"COMSPEC",
	"PATHEXT",
	"TEMP",
	"TMP",
	"USERPROFILE",
	"HOMEDRIVE",
	"HOMEPATH",
	"OS",
	"WINDIR",
}
