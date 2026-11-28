//go:build !windows

package local

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shelton/internal/env"
	"shelton/internal/model"
)

func newTestLocal(t *testing.T, options Options) *Local {
	t.Helper()
	if options.WorkspaceRoot == "" {
		options.WorkspaceRoot = t.TempDir()
	}
	environment, err := New(options)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() {
		if err := environment.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return environment
}

func TestExecSuccess(t *testing.T) {
	environment := newTestLocal(t, Options{})
	result, err := environment.Exec(context.Background(), env.ExecSpec{Command: "printf hello"})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if result.ExitCode != 0 {
		t.Fatalf("exit code = %d, want 0", result.ExitCode)
	}
	if result.Stdout != "hello" {
		t.Fatalf("stdout = %q", result.Stdout)
	}
	if result.Stderr != "" {
		t.Fatalf("stderr = %q", result.Stderr)
	}
	if result.TimedOut || result.Truncated {
		t.Fatalf("unexpected flags: timed out=%v truncated=%v", result.TimedOut, result.Truncated)
	}
	if result.Duration <= 0 {
		t.Fatalf("duration = %v, want positive", result.Duration)
	}
}

func TestExecNonZeroExitIsNotAnError(t *testing.T) {
	environment := newTestLocal(t, Options{})
	result, err := environment.Exec(context.Background(), env.ExecSpec{
		Command: "printf oops >&2; exit 7",
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if result.ExitCode != 7 {
		t.Fatalf("exit code = %d, want 7", result.ExitCode)
	}
	if result.Stderr != "oops" {
		t.Fatalf("stderr = %q", result.Stderr)
	}
}

func TestExecWorkingDirectory(t *testing.T) {
	root := t.TempDir()
	subdirectory := filepath.Join(root, "sub")
	if err := os.Mkdir(subdirectory, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	marker := filepath.Join(subdirectory, "marker.txt")
	if err := os.WriteFile(marker, []byte("from-sub"), 0o600); err != nil {
		t.Fatalf("write marker: %v", err)
	}
	environment := newTestLocal(t, Options{WorkspaceRoot: root})

	for _, cwd := range []string{"sub", subdirectory} {
		t.Run(cwd, func(t *testing.T) {
			result, err := environment.Exec(context.Background(), env.ExecSpec{
				Command: "cat marker.txt",
				Cwd:     cwd,
			})
			if err != nil {
				t.Fatalf("Exec: %v", err)
			}
			if result.ExitCode != 0 {
				t.Fatalf("exit code = %d, stderr = %q", result.ExitCode, result.Stderr)
			}
			if result.Stdout != "from-sub" {
				t.Fatalf("stdout = %q", result.Stdout)
			}
		})
	}
}

func TestExecInvalidWorkingDirectory(t *testing.T) {
	environment := newTestLocal(t, Options{})
	_, err := environment.Exec(context.Background(), env.ExecSpec{
		Command: "true",
		Cwd:     filepath.Join(t.TempDir(), "missing"),
	})
	if err == nil {
		t.Fatal("expected an error")
	}
	if !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("error = %v, want invalid input", err)
	}
}

func TestExecEnvironmentWhitelist(t *testing.T) {
	t.Setenv("SHELTON_TEST_ALLOWED", "yes")
	t.Setenv("SHELTON_TEST_SECRET", "leak")
	environment := newTestLocal(t, Options{
		EnvWhitelist: []string{"SHELTON_TEST_ALLOWED"},
	})
	result, err := environment.Exec(context.Background(), env.ExecSpec{
		Command: `printf '%s|%s|%s' "$SHELTON_TEST_ALLOWED" "${SHELTON_TEST_SECRET-unset}" "$PWD"`,
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	parts := strings.Split(result.Stdout, "|")
	if len(parts) != 3 {
		t.Fatalf("stdout = %q", result.Stdout)
	}
	if parts[0] != "yes" {
		t.Fatalf("whitelisted var = %q, want yes", parts[0])
	}
	if parts[1] != "unset" {
		t.Fatalf("non-whitelisted var leaked: %q", parts[1])
	}
	resolvedRoot, resolveErr := filepath.EvalSymlinks(environment.workspaceRoot)
	if parts[2] != environment.workspaceRoot && (resolveErr != nil || parts[2] != resolvedRoot) {
		t.Fatalf("PWD = %q, want %q or %q", parts[2], environment.workspaceRoot, resolvedRoot)
	}
}

func TestExecEmptyWhitelistPassesOnlyPWD(t *testing.T) {
	t.Setenv("SHELTON_TEST_ALLOWED", "yes")
	environment := newTestLocal(t, Options{EnvWhitelist: []string{}})
	result, err := environment.Exec(context.Background(), env.ExecSpec{
		Command: `printf '%s' "${SHELTON_TEST_ALLOWED-unset}"`,
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if result.Stdout != "unset" {
		t.Fatalf("stdout = %q, want unset", result.Stdout)
	}
}

func TestExecDefaultEnvWhitelistExcludesUnknownVariables(t *testing.T) {
	t.Setenv("SHELTON_TEST_SECRET", "leak")
	environment := newTestLocal(t, Options{})
	result, err := environment.Exec(context.Background(), env.ExecSpec{
		Command: `printf '%s' "${SHELTON_TEST_SECRET-unset}"`,
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if result.Stdout != "unset" {
		t.Fatalf("stdout = %q, want unset", result.Stdout)
	}
}

func TestExecTimeoutKillsProcessGroup(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "survived")
	environment := newTestLocal(t, Options{})
	command := fmt.Sprintf("(sleep 0.5; printf alive > %q) & wait", marker)
	result, err := environment.Exec(context.Background(), env.ExecSpec{
		Command: command,
		Timeout: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if !result.TimedOut {
		t.Fatal("result should report a timeout")
	}
	time.Sleep(700 * time.Millisecond)
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("descendant survived the timeout (stat error: %v)", err)
	}
}

func TestExecCancellationKillsProcessGroup(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "survived")
	environment := newTestLocal(t, Options{})
	command := fmt.Sprintf("(sleep 0.5; printf alive > %q) & wait", marker)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := environment.Exec(ctx, env.ExecSpec{Command: command})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Exec error = %v, want deadline exceeded", err)
	}
	time.Sleep(700 * time.Millisecond)
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("descendant survived cancellation (stat error: %v)", err)
	}
}

func TestExecOutputIsBounded(t *testing.T) {
	environment := newTestLocal(t, Options{MaxOutputBytes: 64})
	result, err := environment.Exec(context.Background(), env.ExecSpec{
		Command: `i=0; while [ "$i" -lt 500 ]; do printf a; printf b >&2; i=$((i+1)); done; printf END; printf TAIL >&2`,
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if !result.Truncated {
		t.Fatal("result should report truncation")
	}
	const marker = "\n...[truncated]...\n"
	if len(result.Stdout) > 64+len(marker) {
		t.Fatalf("stdout grew beyond its budget: %d bytes", len(result.Stdout))
	}
	if !strings.HasSuffix(result.Stdout, "END") {
		t.Fatalf("stdout lost its tail: %q", result.Stdout)
	}
	if !strings.Contains(result.Stdout, marker) {
		t.Fatalf("stdout is missing the truncation marker: %q", result.Stdout)
	}
	if len(result.Stderr) > 64+len(marker) {
		t.Fatalf("stderr grew beyond its budget: %d bytes", len(result.Stderr))
	}
	if !strings.HasSuffix(result.Stderr, "TAIL") {
		t.Fatalf("stderr lost its tail: %q", result.Stderr)
	}
}

func TestExecRejectsInvalidSpecs(t *testing.T) {
	environment := newTestLocal(t, Options{})
	if _, err := environment.Exec(nil, env.ExecSpec{Command: "true"}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("nil context error = %v", err)
	}
	if _, err := environment.Exec(context.Background(), env.ExecSpec{Command: "   "}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("empty command error = %v", err)
	}
	if _, err := environment.Exec(context.Background(), env.ExecSpec{Command: "true", Timeout: -time.Second}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("negative timeout error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := environment.Exec(ctx, env.ExecSpec{Command: "true"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context error = %v", err)
	}
}

func TestStartCapturesOutput(t *testing.T) {
	environment := newTestLocal(t, Options{})
	handle, err := environment.Start(context.Background(), env.ExecSpec{
		Command: "printf hello; printf err >&2",
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if handle.PID() <= 0 {
		t.Fatalf("PID = %d", handle.PID())
	}
	waitForDone(t, handle)
	if exitCode := handle.ExitCode(); exitCode != 0 {
		t.Fatalf("exit code = %d, want 0", exitCode)
	}
	output := handle.Output()
	if output.Stdout != "hello" {
		t.Fatalf("stdout = %q", output.Stdout)
	}
	if output.Stderr != "err" {
		t.Fatalf("stderr = %q", output.Stderr)
	}
	if err := handle.Kill(); err != nil {
		t.Fatalf("Kill after exit: %v", err)
	}
}

func TestStartKillKillsProcessGroup(t *testing.T) {
	directory := t.TempDir()
	marker := filepath.Join(directory, "survived")
	pidfile := filepath.Join(directory, "child.pid")
	environment := newTestLocal(t, Options{})
	command := fmt.Sprintf("(sleep 0.8; printf alive > %q) & printf '%%s' $! > %q; wait", marker, pidfile)
	handle, err := environment.Start(context.Background(), env.ExecSpec{Command: command})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForNonEmptyFile(t, pidfile)
	if err := handle.Kill(); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	waitForDone(t, handle)
	if err := handle.Kill(); err != nil {
		t.Fatalf("second Kill: %v", err)
	}
	time.Sleep(900 * time.Millisecond)
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("descendant survived Kill (stat error: %v)", err)
	}
}

func waitForNonEmptyFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil && len(data) > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("file %s was not written", path)
}

func TestStartContextDoesNotOwnProcess(t *testing.T) {
	environment := newTestLocal(t, Options{})
	ctx, cancel := context.WithCancel(context.Background())
	handle, err := environment.Start(ctx, env.ExecSpec{Command: "sleep 0.2; printf done"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	cancel()
	waitForDone(t, handle)
	if output := handle.Output(); output.Stdout != "done" {
		t.Fatalf("stdout = %q, want done", output.Stdout)
	}
}

func waitForDone(t *testing.T, handle env.ProcessHandle) {
	t.Helper()
	select {
	case <-handle.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("process did not exit")
	}
}
