//go:build !windows

package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"shelton/internal/app/kernel"
	"strings"
	"testing"

	"shelton/internal/model"
)

func fakeDockerInPath(t *testing.T) (logPath string) {
	t.Helper()
	dir := t.TempDir()
	logPath = filepath.Join(dir, "docker.log")
	path := filepath.Join(dir, "docker")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$SHELTON_FAKE_DOCKER_LOG"
case "$1" in
run)
  echo fake-container-id
  ;;
inspect)
  echo true
  ;;
rm)
  ;;
exec)
  shift
  while [ "$#" -gt 0 ]; do
    case "$1" in
      --workdir|--env) shift 2 ;;
      -*) shift ;;
      *) break ;;
    esac
  done
  shift
  [ "${1:-}" = "/bin/sh" ] && shift
  [ "${1:-}" = "-c" ] && shift
  exec /bin/sh -c "$1"
  ;;
esac
`
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake docker: %v", err)
	}
	t.Setenv("SHELTON_FAKE_DOCKER_LOG", logPath)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath
}

func writeDockerChatConfig(t *testing.T, home, baseURL, workspace string) {
	t.Helper()
	content := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: %q
agent:
  workspace: %q
terminal:
  backend: docker
  docker:
    image: debian:bookworm-slim
    read_only_root: true
    network: none
`, baseURL, workspace)
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

func TestRuntimeUsesDockerBackendAndCleansContainer(t *testing.T) {
	logPath := fakeDockerInPath(t)
	home := t.TempDir()
	workspace := t.TempDir()
	writeDockerChatConfig(t, home, "http://127.0.0.1:1", workspace)
	runtime, err := OpenRuntime(context.Background(), kernel.Options{Home: home, Version: "test"})
	if err != nil {
		t.Fatalf("OpenRuntime() error = %v", err)
	}
	calls, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read docker log: %v", err)
	}
	text := string(calls)
	for _, want := range []string{
		"run -d",
		"--read-only",
		"--cap-drop=ALL",
		"--security-opt=no-new-privileges",
		"--pids-limit=256",
		"--network none",
		"--mount type=bind,source=" + workspace + ",target=" + workspace,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("docker run missing %q:\n%s", want, text)
		}
	}
	if err := runtime.Close(); err != nil {
		t.Fatalf("Runtime.Close() error = %v", err)
	}
	calls, err = os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read docker log after close: %v", err)
	}
	if !strings.Contains(string(calls), "rm -f ") {
		t.Fatalf("docker container was not removed:\n%s", calls)
	}
}

func TestCronScriptUsesConfiguredDockerBackend(t *testing.T) {
	logPath := fakeDockerInPath(t)
	home := t.TempDir()
	workspace := t.TempDir()
	writeDockerChatConfig(t, home, "http://127.0.0.1:1", workspace)
	runtime := openTestRuntime(t, home)
	executor := newTestCronExecutor(t, runtime)
	execution, err := executor.Execute(context.Background(), model.CronJob{
		ID:      "job-docker-script",
		Script:  "printf docker-script",
		Workdir: workspace,
	}, "run-1")
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if execution.Output != "docker-script" {
		t.Fatalf("Execute() output = %q", execution.Output)
	}
	// The runtime container is still open here, so any rm must belong to the
	// per-run cron environment.
	calls, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read docker log: %v", err)
	}
	if strings.Count(string(calls), "run -d") != 2 {
		t.Fatalf("docker run count = %d, want runtime + cron:\n%s", strings.Count(string(calls), "run -d"), calls)
	}
	if !strings.Contains(string(calls), "rm -f ") {
		t.Fatalf("cron container was not removed:\n%s", calls)
	}
}
