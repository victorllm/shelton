//go:build !windows

package docker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shelton/internal/env"
	"shelton/internal/model"
)

func fakeDockerCLI(t *testing.T) (dockerPath, logPath string) {
	t.Helper()
	dir := t.TempDir()
	logPath = filepath.Join(dir, "calls.log")
	path := filepath.Join(dir, "docker")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$SHELTON_FAKE_DOCKER_LOG"
case "$1" in
run)
  if [ -n "${SHELTON_FAKE_RUN_FAIL:-}" ]; then
    printf '%s\n' "$SHELTON_FAKE_RUN_FAIL" >&2
    exit 1
  fi
  echo fake-container-id
  exit 0
  ;;
inspect)
  if [ -n "${SHELTON_FAKE_NOT_RUNNING:-}" ]; then
    echo false
  else
    echo true
  fi
  exit 0
  ;;
rm)
  exit 0
  ;;
exec)
  shift
  while [ "$#" -gt 0 ]; do
    case "$1" in
      --workdir)
        shift 2
        ;;
      --env)
        # Mimic docker exec: "NAME=value" sets a value, bare "NAME" copies the
        # client environment.
        export "$2"
        shift 2
        ;;
      --)
        shift
        break
        ;;
      -*)
        shift
        ;;
      *)
        break
        ;;
    esac
  done
  # Container name, /bin/sh, -c, command.
  shift
  if [ "${1:-}" = "/bin/sh" ]; then shift; fi
  if [ "${1:-}" = "-c" ]; then shift; fi
  if [ "${1:-}" = "infra-fail" ]; then
    echo "Error response from daemon: injected failure" >&2
    exit 125
  fi
  if [ "${1:-}" = "daemon-code" ]; then
    exit 125
  fi
  if [ "${1:-}" = "container-dead" ]; then
    echo "Error response from daemon: container is not running" >&2
    exit 1
  fi
  exec /bin/sh -c "$1"
  ;;
*)
  exit 0
  ;;
esac
`
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake docker: %v", err)
	}
	t.Setenv("SHELTON_FAKE_DOCKER_LOG", logPath)
	return path, logPath
}

func readLog(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fake docker log: %v", err)
	}
	return string(data)
}

func newTestDocker(t *testing.T, workspace string) (*Docker, string) {
	t.Helper()
	dockerPath, logPath := fakeDockerCLI(t)
	environment, err := New(context.Background(), Options{
		WorkspaceRoot:  workspace,
		Image:          "debian:bookworm-slim",
		DockerPath:     dockerPath,
		ContainerName:  "shelton-test",
		StartupTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() { _ = environment.Close() })
	return environment, logPath
}

func TestDockerLifecycleAndHardeningFlags(t *testing.T) {
	workspace := t.TempDir()
	environment, logPath := newTestDocker(t, workspace)
	if environment.ContainerName() != "shelton-test" {
		t.Fatalf("ContainerName() = %q", environment.ContainerName())
	}
	calls := readLog(t, logPath)
	for _, want := range []string{
		"run -d",
		"--name shelton-test",
		"--init",
		"--cap-drop=ALL",
		"--security-opt=no-new-privileges",
		"--pids-limit=256",
		"--read-only",
		"--network none",
		"--tmpfs /tmp:rw,noexec,nosuid,size=64m,mode=1777",
		"--mount type=bind,source=" + workspace + ",target=" + workspace,
		"--entrypoint /bin/sh",
		"debian:bookworm-slim",
	} {
		if !strings.Contains(calls, want) {
			t.Errorf("docker run args missing %q:\n%s", want, calls)
		}
	}
	if strings.Contains(calls, "--privileged") {
		t.Errorf("docker run unexpectedly uses --privileged:\n%s", calls)
	}
	if err := environment.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if err := environment.Close(); err != nil {
		t.Fatalf("second Close() error = %v", err)
	}
	calls = readLog(t, logPath)
	if got := strings.Count(calls, "rm -f shelton-test"); got != 1 {
		t.Fatalf("docker rm calls = %d, want 1:\n%s", got, calls)
	}
	if _, err := environment.Exec(context.Background(), env.ExecSpec{Command: "true"}); err == nil {
		t.Fatal("Exec() after Close() succeeded")
	}
}

func TestDockerExecUsesWorkdirAndContainerEnvironment(t *testing.T) {
	workspace := t.TempDir()
	dockerPath, logPath := fakeDockerCLI(t)
	t.Setenv("SHELTON_DOCKER_TEST_VAR", "visible")
	environment, err := New(context.Background(), Options{
		WorkspaceRoot: workspace,
		Image:         "debian:bookworm-slim",
		DockerPath:    dockerPath,
		ContainerName: "shelton-test",
		EnvWhitelist:  []string{"SHELTON_DOCKER_TEST_VAR", "PWD", "HOME"},
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer environment.Close()

	result, err := environment.Exec(context.Background(), env.ExecSpec{
		Command: `printf 'hello:%s' "$SHELTON_DOCKER_TEST_VAR"`,
		Cwd:     "sub",
	})
	if err != nil {
		t.Fatalf("Exec() error = %v", err)
	}
	if result.ExitCode != 0 || result.Stdout != "hello:visible" {
		t.Fatalf("Exec() result = %+v", result)
	}
	calls := readLog(t, logPath)
	execLine := ""
	for _, line := range strings.Split(calls, "\n") {
		if strings.HasPrefix(line, "exec ") {
			execLine = line
			break
		}
	}
	if execLine == "" {
		t.Fatalf("no exec call logged:\n%s", calls)
	}
	for _, want := range []string{
		"--workdir " + filepath.Join(workspace, "sub"),
		"--env SHELTON_DOCKER_TEST_VAR",
		"--env PWD=" + filepath.Join(workspace, "sub"),
	} {
		if !strings.Contains(execLine, want) {
			t.Errorf("exec args missing %q: %s", want, execLine)
		}
	}
	if strings.Contains(execLine, "SHELTON_DOCKER_TEST_VAR=visible") {
		t.Errorf("exec args leak the environment value: %s", execLine)
	}
	if strings.Contains(execLine, "--env HOME=") {
		t.Errorf("exec args must not copy host HOME: %s", execLine)
	}
}

func TestDockerExecExitTimeoutCancellationAndInfrastructureError(t *testing.T) {
	workspace := t.TempDir()
	environment, _ := newTestDocker(t, workspace)

	result, err := environment.Exec(context.Background(), env.ExecSpec{Command: "exit 7"})
	if err != nil {
		t.Fatalf("Exec(exit 7) error = %v", err)
	}
	if result.ExitCode != 7 {
		t.Fatalf("Exec(exit 7) exit = %d", result.ExitCode)
	}

	started := time.Now()
	result, err = environment.Exec(context.Background(), env.ExecSpec{Command: "sleep 5", Timeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatalf("Exec(timeout) error = %v", err)
	}
	if !result.TimedOut {
		t.Fatalf("Exec(timeout) result = %+v, want TimedOut", result)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("Exec(timeout) took %s", elapsed)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	result, err = environment.Exec(ctx, env.ExecSpec{Command: "sleep 5"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Exec(canceled) error = %v, result = %+v", err, result)
	}

	_, err = environment.Exec(context.Background(), env.ExecSpec{Command: "infra-fail"})
	if !model.IsCode(err, model.CodeUnavailable) {
		t.Fatalf("Exec(infra-fail) error = %v, want unavailable", err)
	}
	_, err = environment.Exec(context.Background(), env.ExecSpec{Command: "daemon-code"})
	if !model.IsCode(err, model.CodeUnavailable) {
		t.Fatalf("Exec(daemon-code) error = %v, want unavailable", err)
	}
	_, err = environment.Exec(context.Background(), env.ExecSpec{Command: "container-dead"})
	if !model.IsCode(err, model.CodeUnavailable) {
		t.Fatalf("Exec(container-dead) error = %v, want unavailable", err)
	}
}

func TestDockerBackgroundProcessKill(t *testing.T) {
	workspace := t.TempDir()
	environment, _ := newTestDocker(t, workspace)
	handle, err := environment.Start(context.Background(), env.ExecSpec{Command: "sleep 30"})
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	if handle.PID() <= 0 {
		t.Fatalf("PID() = %d", handle.PID())
	}
	if err := handle.Kill(); err != nil {
		t.Fatalf("Kill() error = %v", err)
	}
	select {
	case <-handle.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("process did not exit after Kill")
	}
	if handle.ExitCode() == 0 {
		t.Fatalf("ExitCode() = %d, want non-zero after kill", handle.ExitCode())
	}
}

func TestDockerFileOperationsShareWorkspaceGuard(t *testing.T) {
	workspace := t.TempDir()
	environment, _ := newTestDocker(t, workspace)
	ctx := context.Background()

	if err := environment.WriteFile(ctx, "notes.txt", []byte("hello from docker\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	host, err := os.ReadFile(filepath.Join(workspace, "notes.txt"))
	if err != nil {
		t.Fatalf("read host file: %v", err)
	}
	if string(host) != "hello from docker\n" {
		t.Fatalf("host file = %q", host)
	}
	data, err := environment.ReadFile(ctx, "notes.txt", 0, 5)
	if err != nil || string(data) != "hello" {
		t.Fatalf("ReadFile() = %q, %v", data, err)
	}
	info, err := environment.Stat(ctx, "notes.txt")
	if err != nil || info.Size != int64(len(host)) || info.IsDir {
		t.Fatalf("Stat() = %+v, %v", info, err)
	}
	matches, err := environment.Glob(ctx, "*.txt")
	if err != nil || len(matches) != 1 || matches[0] != "notes.txt" {
		t.Fatalf("Glob() = %v, %v", matches, err)
	}
	found, err := environment.Grep(ctx, "hello", ".", env.GrepOptions{})
	if err != nil || len(found) != 1 || found[0].Path != "notes.txt" {
		t.Fatalf("Grep() = %+v, %v", found, err)
	}
	// Absolute tool paths use the same host workspace path as the container
	// mount, so a model echoing pwd can feed the path back to a file tool.
	if _, err := environment.ReadFile(ctx, filepath.Join(workspace, "notes.txt"), 0, 0); err != nil {
		t.Fatalf("ReadFile(absolute) error = %v", err)
	}

	if err := environment.WriteFile(ctx, "../escape.txt", []byte("x"), 0o600); !model.IsCode(err, model.CodeSecurity) {
		t.Fatalf("WriteFile(escape) error = %v, want security", err)
	}
	if _, err := environment.ReadFile(ctx, "/etc/passwd", 0, 0); !model.IsCode(err, model.CodeSecurity) {
		t.Fatalf("ReadFile(/etc/passwd) error = %v, want security", err)
	}
}

func TestDockerNewRejectsUnsafeOptionsAndCleansUp(t *testing.T) {
	dockerPath, _ := fakeDockerCLI(t)
	base := Options{
		WorkspaceRoot: t.TempDir(),
		Image:         "debian:bookworm-slim",
		DockerPath:    dockerPath,
	}
	tests := []struct {
		name   string
		mutate func(*Options)
		want   model.ErrorCode
	}{
		{"empty image", func(o *Options) { o.Image = "" }, model.CodeInvalidInput},
		{"option image", func(o *Options) { o.Image = "--privileged" }, model.CodeInvalidInput},
		{"bad network", func(o *Options) { o.Network = "bridge;rm" }, model.CodeInvalidInput},
		{"bad name", func(o *Options) { o.ContainerName = "-shelton" }, model.CodeInvalidInput},
		{"bad user", func(o *Options) { o.RunAsUser = strp("--root") }, model.CodeInvalidInput},
		{"root workspace", func(o *Options) { o.WorkspaceRoot = "/" }, model.CodeInvalidInput},
		{"proc workspace", func(o *Options) { o.WorkspaceRoot = "/proc" }, model.CodeInvalidInput},
		{"etc workspace", func(o *Options) { o.WorkspaceRoot = "/etc" }, model.CodeInvalidInput},
		{"var workspace", func(o *Options) { o.WorkspaceRoot = "/var" }, model.CodeInvalidInput},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			options := base
			test.mutate(&options)
			_, err := New(context.Background(), options)
			if !model.IsCode(err, test.want) {
				t.Fatalf("New() error = %v, want %s", err, test.want)
			}
		})
	}
}

func TestWorkspaceDenialPatterns(t *testing.T) {
	tests := []struct {
		path   string
		denied bool
	}{
		{"/", true},
		{"/proc", true},
		{"/proc/1/root", true},
		{"/etc", true},
		{"/private/etc", true},
		{"/private/etc/hosts", true},
		{"/private/etcetera", false},
		{"/private/var", true},
		{"/private/var/folders/ab/T/project", false},
		{"/private/tmp", true},
		{"/private/tmp/project", false},
		{"/usr", true},
		{"/usr/local/src/app", true},
		{"/bin/sh", true},
		{"/var", true},
		{"/var/www/app", false},
		{"/tmp", true},
		{"/tmp/project", false},
		{"/home/alice/project", false},
		{"/Users/alice/project", false},
	}
	for _, test := range tests {
		if got := workspaceDenial(test.path) != ""; got != test.denied {
			t.Errorf("workspaceDenial(%q) denied = %v, want %v", test.path, got, test.denied)
		}
	}
}

func TestDockerNewRejectsSymlinkToSystemDirectory(t *testing.T) {
	dockerPath, _ := fakeDockerCLI(t)
	link := filepath.Join(t.TempDir(), "etc-link")
	if err := os.Symlink("/etc", link); err != nil {
		t.Fatalf("create symlink: %v", err)
	}
	_, err := New(context.Background(), Options{
		WorkspaceRoot: link,
		Image:         "debian:bookworm-slim",
		DockerPath:    dockerPath,
	})
	if !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("New() error = %v, want invalid input", err)
	}
}

func TestDockerStartupFailureCleansContainer(t *testing.T) {
	dockerPath, logPath := fakeDockerCLI(t)
	t.Setenv("SHELTON_FAKE_RUN_FAIL", "injected run failure")
	_, err := New(context.Background(), Options{
		WorkspaceRoot: t.TempDir(),
		Image:         "debian:bookworm-slim",
		DockerPath:    dockerPath,
		ContainerName: "shelton-test",
	})
	if !model.IsCode(err, model.CodeUnavailable) {
		t.Fatalf("New() error = %v, want unavailable", err)
	}
	if !strings.Contains(readLog(t, logPath), "rm -f shelton-test") {
		t.Fatalf("startup failure did not clean up container:\n%s", readLog(t, logPath))
	}
}

func TestDockerContainerExitImmediatelyFails(t *testing.T) {
	dockerPath, _ := fakeDockerCLI(t)
	t.Setenv("SHELTON_FAKE_NOT_RUNNING", "1")
	_, err := New(context.Background(), Options{
		WorkspaceRoot: t.TempDir(),
		Image:         "debian:bookworm-slim",
		DockerPath:    dockerPath,
		ContainerName: "shelton-test",
	})
	if !model.IsCode(err, model.CodeUnavailable) {
		t.Fatalf("New() error = %v, want unavailable", err)
	}
}

func strp(value string) *string { return &value }
