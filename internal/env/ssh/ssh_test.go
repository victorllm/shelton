//go:build !windows

package ssh

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"shelton/internal/env"
	"shelton/internal/model"
)

const fakeSSHScript = `#!/bin/sh
log="${SHELTON_FAKE_SSH_LOG:-/dev/null}"
printf '%s\n' "$*" >> "$log"
op=""
master=0
no_command=0
socket=""
while [ $# -gt 0 ]; do
  case "$1" in
    -M) master=1; shift ;;
    -N) no_command=1; shift ;;
    -S) socket="$2"; shift 2 ;;
    -O) op="$2"; shift 2 ;;
    -p|-l|-i|-o) shift 2 ;;
    -T|-v) shift ;;
    *) break ;;
  esac
done
dest="$1"
shift
if [ -n "${SHELTON_FAKE_SSH_FAIL:-}" ]; then
  echo "ssh: connect to host test.example.com port 2222: Connection refused" >&2
  exit 255
fi
if [ "$op" = "check" ]; then
  exit 0
fi
if [ "$op" = "exit" ]; then
  if [ -n "$socket" ] && [ -f "$socket.pid" ]; then
    kill "$(cat "$socket.pid")" 2>/dev/null || true
  fi
  exit 0
fi
if [ "$master" = 1 ] || [ "$no_command" = 1 ]; then
  if [ -n "$socket" ]; then printf '%s\n' "$$" > "$socket.pid"; fi
  trap 'exit 0' TERM INT
  while :; do sleep 1; done
fi
if [ -n "${SHELTON_FAKE_SSH_DEAD:-}" ]; then
  echo "Control socket connect($socket): No such file or directory" >&2
  exit 255
fi
if [ -n "${SHELTON_FAKE_SSH_COMMAND_DELAY:-}" ]; then
  sleep "$SHELTON_FAKE_SSH_COMMAND_DELAY"
fi
cmd="$*"
exec sh -c "$cmd"
`

func fakeSSHCLI(t *testing.T) (string, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ssh")
	if err := os.WriteFile(path, []byte(fakeSSHScript), 0o755); err != nil {
		t.Fatalf("write fake ssh: %v", err)
	}
	logPath := filepath.Join(t.TempDir(), "ssh.log")
	t.Setenv("SHELTON_FAKE_SSH_LOG", logPath)
	return path, logPath
}

func newTestSSH(t *testing.T, workspace string) (*SSH, string) {
	t.Helper()
	sshPath, logPath := fakeSSHCLI(t)
	environment, err := New(context.Background(), Options{
		Host:           "test.example.com",
		Port:           2222,
		User:           "tester",
		WorkspaceRoot:  workspace,
		SSHPath:        sshPath,
		StartupTimeout: 5 * time.Second,
		CleanupTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() {
		if err := environment.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})
	return environment, logPath
}

func TestSSHLifecycleAndCommandArgs(t *testing.T) {
	workspace := t.TempDir()
	environment, logPath := newTestSSH(t, workspace)
	log := readFileString(t, logPath)
	for _, want := range []string{
		"-M", "-N", "-S", "-p 2222", "-l tester",
		"-o BatchMode=yes", "-o StrictHostKeyChecking=yes",
		"-o ConnectTimeout=15",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("ssh log is missing %q:\n%s", want, log)
		}
	}
	if err := environment.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	log = readFileString(t, logPath)
	if !strings.Contains(log, "-O exit") {
		t.Errorf("Close() did not ask the master to exit:\n%s", log)
	}
	if _, err := environment.Exec(context.Background(), env.ExecSpec{Command: "true"}); !model.IsCode(err, model.CodeUnavailable) {
		t.Fatalf("Exec() after Close error = %v, want unavailable", err)
	}
}

func TestSSHExecCwdExitTimeoutAndCancel(t *testing.T) {
	workspace := t.TempDir()
	sub := filepath.Join(workspace, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	environment, _ := newTestSSH(t, workspace)

	result, err := environment.Exec(context.Background(), env.ExecSpec{Command: "pwd"})
	if err != nil {
		t.Fatalf("Exec(pwd) error = %v", err)
	}
	if result.ExitCode != 0 || strings.TrimSpace(result.Stdout) != workspace {
		t.Fatalf("Exec(pwd) = %+v, want workspace %q", result, workspace)
	}

	result, err = environment.Exec(context.Background(), env.ExecSpec{Command: "pwd", Cwd: "sub"})
	if err != nil {
		t.Fatalf("Exec(pwd, sub) error = %v", err)
	}
	if strings.TrimSpace(result.Stdout) != sub {
		t.Fatalf("Exec(pwd, sub) stdout = %q, want %q", result.Stdout, sub)
	}

	result, err = environment.Exec(context.Background(), env.ExecSpec{Command: "echo out; echo err >&2; exit 7"})
	if err != nil {
		t.Fatalf("Exec(exit 7) error = %v", err)
	}
	if result.ExitCode != 7 || result.Stdout != "out\n" || result.Stderr != "err\n" {
		t.Fatalf("Exec(exit 7) = %+v", result)
	}

	result, err = environment.Exec(context.Background(), env.ExecSpec{Command: "sleep 5", Timeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatalf("Exec(timeout) error = %v", err)
	}
	if !result.TimedOut {
		t.Fatalf("Exec(timeout) = %+v, want TimedOut", result)
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	_, err = environment.Exec(ctx, env.ExecSpec{Command: "sleep 5"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Exec(cancel) error = %v, want context.Canceled", err)
	}
}

func TestSSHShellQuoting(t *testing.T) {
	workspace := t.TempDir()
	oddDir := filepath.Join(workspace, "odd dir's")
	if err := os.MkdirAll(oddDir, 0o755); err != nil {
		t.Fatal(err)
	}
	environment, _ := newTestSSH(t, workspace)
	result, err := environment.Exec(context.Background(), env.ExecSpec{Command: "pwd", Cwd: "odd dir's"})
	if err != nil || strings.TrimSpace(result.Stdout) != oddDir {
		t.Fatalf("Exec(pwd) = %+v, %v; want %q", result, err, oddDir)
	}
	name := "notes 'quoted'.txt"
	if err := environment.WriteFile(context.Background(), name, []byte("quoted"), 0o600); err != nil {
		t.Fatalf("WriteFile(quoted) error = %v", err)
	}
	data, err := environment.ReadFile(context.Background(), name, 0, 0)
	if err != nil || string(data) != "quoted" {
		t.Fatalf("ReadFile(quoted) = %q, %v", data, err)
	}
}

func TestSSHStartAndKill(t *testing.T) {
	environment, _ := newTestSSH(t, t.TempDir())
	handle, err := environment.Start(context.Background(), env.ExecSpec{Command: "sleep 5"})
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	if handle.PID() <= 0 {
		t.Fatalf("Start() PID = %d", handle.PID())
	}
	if err := handle.Kill(); err != nil {
		t.Fatalf("Kill() error = %v", err)
	}
	select {
	case <-handle.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("process did not exit after Kill")
	}
}

func TestSSHInfrastructureFailure(t *testing.T) {
	workspace := t.TempDir()
	environment, _ := newTestSSH(t, workspace)
	t.Setenv("SHELTON_FAKE_SSH_DEAD", "1")
	_, err := environment.Exec(context.Background(), env.ExecSpec{Command: "true"})
	if !model.IsCode(err, model.CodeUnavailable) {
		t.Fatalf("Exec() error = %v, want unavailable", err)
	}
}

func TestSSHConnectionFailure(t *testing.T) {
	sshPath, _ := fakeSSHCLI(t)
	t.Setenv("SHELTON_FAKE_SSH_FAIL", "1")
	_, err := New(context.Background(), Options{
		Host:           "test.example.com",
		Port:           2222,
		User:           "tester",
		WorkspaceRoot:  t.TempDir(),
		SSHPath:        sshPath,
		StartupTimeout: 2 * time.Second,
	})
	if !model.IsCode(err, model.CodeUnavailable) {
		t.Fatalf("New() error = %v, want unavailable", err)
	}
	if !strings.Contains(err.Error(), "Connection refused") {
		t.Fatalf("New() error = %v, want connection detail", err)
	}
}

func TestSSHNewRejectsUnsafeOptions(t *testing.T) {
	sshPath, _ := fakeSSHCLI(t)
	base := Options{
		Host:          "test.example.com",
		Port:          22,
		User:          "tester",
		WorkspaceRoot: t.TempDir(),
		SSHPath:       sshPath,
	}
	tests := []struct {
		name   string
		mutate func(*Options)
	}{
		{"empty host", func(o *Options) { o.Host = "" }},
		{"option host", func(o *Options) { o.Host = "-oProxyCommand=bad" }},
		{"empty user", func(o *Options) { o.User = "" }},
		{"bad user", func(o *Options) { o.User = "user name" }},
		{"bad port", func(o *Options) { o.Port = 70000 }},
		{"empty workspace", func(o *Options) { o.WorkspaceRoot = "" }},
		{"relative workspace", func(o *Options) { o.WorkspaceRoot = "srv/app" }},
		{"root workspace", func(o *Options) { o.WorkspaceRoot = "/" }},
		{"etc workspace", func(o *Options) { o.WorkspaceRoot = "/etc" }},
		{"var workspace", func(o *Options) { o.WorkspaceRoot = "/var" }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			options := base
			test.mutate(&options)
			_, err := New(context.Background(), options)
			if !model.IsCode(err, model.CodeInvalidInput) {
				t.Fatalf("New() error = %v, want invalid input", err)
			}
		})
	}
}

func TestSSHRejectsResolvedSystemWorkspaceAndProtectedRoots(t *testing.T) {
	sshPath, _ := fakeSSHCLI(t)
	link := filepath.Join(t.TempDir(), "etc-link")
	if err := os.Symlink("/etc", link); err != nil {
		t.Fatal(err)
	}
	_, err := New(context.Background(), Options{
		Host: "test.example.com", Port: 22, User: "tester",
		WorkspaceRoot: link, SSHPath: sshPath, StartupTimeout: 2 * time.Second,
	})
	if !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("New(symlink to /etc) error = %v, want invalid input", err)
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".ssh", "project"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err = New(context.Background(), Options{
		Host: "test.example.com", Port: 22, User: "tester",
		WorkspaceRoot: filepath.Join(home, ".ssh", "project"), SSHPath: sshPath,
		StartupTimeout: 2 * time.Second,
	})
	if !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("New(protected workspace) error = %v, want invalid input", err)
	}
}

func TestSSHFileRoundTripAndLimits(t *testing.T) {
	workspace := t.TempDir()
	environment, _ := newTestSSH(t, workspace)
	ctx := context.Background()
	content := []byte("line one\nline two\n")
	if err := environment.WriteFile(ctx, "notes.txt", content, 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	onDisk, err := os.ReadFile(filepath.Join(workspace, "notes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(onDisk) != string(content) {
		t.Fatalf("host content = %q", onDisk)
	}
	info, err := os.Stat(filepath.Join(workspace, "notes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
	}

	got, err := environment.ReadFile(ctx, "notes.txt", 0, 0)
	if err != nil || string(got) != string(content) {
		t.Fatalf("ReadFile() = %q, %v", got, err)
	}
	got, err = environment.ReadFile(ctx, "notes.txt", 5, 3)
	if err != nil || string(got) != "one" {
		t.Fatalf("ReadFile(offset) = %q, %v", got, err)
	}

	large := make([]byte, 32)
	if err := environment.WriteFile(ctx, "large.bin", large, 0o644); err != nil {
		t.Fatal(err)
	}
	small, _ := newSSHWithLimit(t, workspace, 8)
	_, err = small.ReadFile(ctx, "large.bin", 0, 0)
	if !errors.Is(err, env.ErrFileTooLarge) {
		t.Fatalf("ReadFile(large) error = %v, want ErrFileTooLarge", err)
	}

	stat, err := environment.Stat(ctx, "notes.txt")
	if err != nil {
		t.Fatalf("Stat(file) error = %v", err)
	}
	if stat.Size != int64(len(content)) || stat.IsDir || stat.Mode.Perm() != 0o600 {
		t.Fatalf("Stat(file) = %+v", stat)
	}
	dir, err := environment.Stat(ctx, ".")
	if err != nil || !dir.IsDir {
		t.Fatalf("Stat(dir) = %+v, %v", dir, err)
	}

	leftovers, err := filepath.Glob(filepath.Join(workspace, ".shelton-write-*"))
	if err != nil || len(leftovers) != 0 {
		t.Fatalf("temporary write files left behind: %v, %v", leftovers, err)
	}
}

func TestSSHFileOperationCancellationAndInfrastructureError(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "notes.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	environment, _ := newTestSSH(t, workspace)

	t.Setenv("SHELTON_FAKE_SSH_COMMAND_DELAY", "2")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := environment.ReadFile(ctx, "notes.txt", 0, 0)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ReadFile(cancel) error = %v, want deadline exceeded", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("ReadFile(cancel) took %v; cancellation did not kill the ssh client", elapsed)
	}
	t.Setenv("SHELTON_FAKE_SSH_COMMAND_DELAY", "")

	t.Setenv("SHELTON_FAKE_SSH_FAIL", "1")
	_, err = environment.ReadFile(context.Background(), "notes.txt", 0, 0)
	if !model.IsCode(err, model.CodeUnavailable) {
		t.Fatalf("ReadFile(infrastructure) error = %v, want unavailable", err)
	}
	t.Setenv("SHELTON_FAKE_SSH_FAIL", "")
}

func TestSSHFileConfinementAndProtectedPaths(t *testing.T) {
	workspace := t.TempDir()
	environment, _ := newTestSSH(t, workspace)
	ctx := context.Background()

	if _, err := environment.ReadFile(ctx, "../outside.txt", 0, 0); !model.IsCode(err, model.CodeSecurity) {
		t.Fatalf("ReadFile(escape) error = %v, want security", err)
	}
	if _, err := environment.ReadFile(ctx, "/etc/passwd", 0, 0); !model.IsCode(err, model.CodeSecurity) {
		t.Fatalf("ReadFile(/etc/passwd) error = %v, want security", err)
	}
	if err := environment.WriteFile(ctx, "../outside.txt", []byte("x"), 0o600); !model.IsCode(err, model.CodeSecurity) {
		t.Fatalf("WriteFile(escape) error = %v, want security", err)
	}

	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(workspace, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := environment.ReadFile(ctx, "link.txt", 0, 0); !model.IsCode(err, model.CodeSecurity) {
		t.Fatalf("ReadFile(symlink escape) error = %v, want security", err)
	}
	if err := environment.WriteFile(ctx, "link.txt", []byte("overwrite"), 0o600); !model.IsCode(err, model.CodeSecurity) {
		t.Fatalf("WriteFile(symlink escape) error = %v, want security", err)
	}

	fifo := filepath.Join(workspace, "pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	if _, err := environment.Stat(ctx, "pipe"); !model.IsCode(err, model.CodeTool) {
		t.Fatalf("Stat(fifo) error = %v, want tool error", err)
	}
	if err := environment.WriteFile(ctx, "pipe", []byte("x"), 0o600); !model.IsCode(err, model.CodeTool) {
		t.Fatalf("WriteFile(fifo) error = %v, want tool error", err)
	}

	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ssh", "secret"), []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A remote workspace that contains the protected home still cannot read it.
	homeEnv, _ := newSSHWithHome(t, home, home)
	if _, err := homeEnv.ReadFile(ctx, ".ssh/secret", 0, 0); !model.IsCode(err, model.CodeSecurity) {
		t.Fatalf("ReadFile(.ssh/secret) error = %v, want security", err)
	}
}

func TestSSHGlobAndGrep(t *testing.T) {
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workspace, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"a.txt":              "alpha\nbeta\n",
		"sub/b.go":           "package main\n// beta\n",
		"sub/c.txt":          "gamma\n",
		"node_modules/x.txt": "beta should be excluded\n",
		"binary.txt":         "beta\x00",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(workspace, filepath.FromSlash(name)), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(workspace, "a.txt"), filepath.Join(workspace, "link.txt")); err != nil {
		t.Fatal(err)
	}
	environment, _ := newTestSSH(t, workspace)
	ctx := context.Background()

	globbed, err := environment.Glob(ctx, "*.txt")
	if err != nil {
		t.Fatalf("Glob() error = %v", err)
	}
	wantGlob := []string{"a.txt", "binary.txt", "node_modules/x.txt", "sub/c.txt"}
	if strings.Join(globbed, ",") != strings.Join(wantGlob, ",") {
		t.Fatalf("Glob() = %v, want %v", globbed, wantGlob)
	}
	globbed, err = environment.Glob(ctx, "sub/*.go")
	if err != nil || len(globbed) != 1 || globbed[0] != "sub/b.go" {
		t.Fatalf("Glob(sub/*.go) = %v, %v", globbed, err)
	}

	matches, err := environment.Grep(ctx, "beta", ".", env.GrepOptions{Glob: "*.txt", ExcludeDirs: []string{"node_modules"}})
	if err != nil {
		t.Fatalf("Grep() error = %v", err)
	}
	if len(matches) != 1 || matches[0].Path != "a.txt" || matches[0].Line != 2 || matches[0].Text != "beta" {
		t.Fatalf("Grep() = %+v", matches)
	}
	matches, err = environment.Grep(ctx, "beta", "sub", env.GrepOptions{})
	if err != nil {
		t.Fatalf("Grep(sub) error = %v", err)
	}
	if len(matches) != 1 || matches[0].Path != "sub/b.go" {
		t.Fatalf("Grep(sub) = %+v", matches)
	}
}

func newSSHWithLimit(t *testing.T, workspace string, maxFile int64) (*SSH, string) {
	t.Helper()
	sshPath, logPath := fakeSSHCLI(t)
	environment, err := New(context.Background(), Options{
		Host: "test.example.com", Port: 22, User: "tester",
		WorkspaceRoot: workspace, SSHPath: sshPath,
		MaxFileBytes: maxFile, StartupTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() { _ = environment.Close() })
	return environment, logPath
}

func newSSHWithHome(t *testing.T, workspace, home string) (*SSH, string) {
	t.Helper()
	t.Setenv("HOME", home)
	return newSSHWithLimit(t, workspace, env.DefaultMaxFileBytes)
}

func readFileString(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	return string(data)
}
