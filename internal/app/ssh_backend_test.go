//go:build !windows

package app

import (
	"context"
	"os"
	"path/filepath"
	"shelton/internal/app/agentops"
	"strings"
	"testing"

	"shelton/internal/config"
	"shelton/internal/env"
)

const fakeAppSSHScript = `#!/bin/sh
printf '%s\n' "$*" >> "${SHELTON_FAKE_SSH_LOG:-/dev/null}"
op=""
master=0
socket=""
while [ $# -gt 0 ]; do
  case "$1" in
    -M) master=1; shift ;;
    -N) shift ;;
    -S) socket="$2"; shift 2 ;;
    -O) op="$2"; shift 2 ;;
    -p|-l|-i|-o) shift 2 ;;
    -T|-v) shift ;;
    *) break ;;
  esac
done
dest="$1"
shift
[ "$op" = "check" ] && exit 0
if [ "$op" = "exit" ]; then
  [ -f "$socket.pid" ] && kill "$(cat "$socket.pid")" 2>/dev/null
  exit 0
fi
if [ "$master" = 1 ]; then
  printf '%s\n' "$$" > "$socket.pid"
  trap 'exit 0' TERM INT
  while :; do sleep 1; done
fi
cmd="$*"
exec sh -c "$cmd"
`

func TestNewExecutionEnvironmentSSH(t *testing.T) {
	binDir := t.TempDir()
	sshPath := filepath.Join(binDir, "ssh")
	if err := os.WriteFile(sshPath, []byte(fakeAppSSHScript), 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "ssh.log")
	t.Setenv("SHELTON_FAKE_SSH_LOG", logPath)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	workspace := t.TempDir()
	cfg := &config.Config{Terminal: config.TerminalConfig{
		Backend:        "ssh",
		MaxOutputChars: 50000,
		SSH: config.SSHConfig{
			Host:      "test.example.com",
			Port:      2222,
			User:      "tester",
			Workspace: workspace,
		},
	}}
	environment, containerBackend, err := agentops.NewExecutionEnvironment(context.Background(), cfg, config.Paths{}, workspace)
	if err != nil {
		t.Fatalf("agentops.NewExecutionEnvironment() error = %v", err)
	}
	if containerBackend {
		t.Fatal("SSH backend reported containerBackend=true")
	}
	defer func() {
		if err := environment.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	}()

	result, err := environment.Exec(context.Background(), env.ExecSpec{Command: "pwd"})
	if err != nil || strings.TrimSpace(result.Stdout) != workspace {
		t.Fatalf("Exec(pwd) = %+v, %v; want %q", result, err, workspace)
	}
	if err := environment.WriteFile(context.Background(), "app.txt", []byte("hello"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	data, err := os.ReadFile(filepath.Join(workspace, "app.txt"))
	if err != nil || string(data) != "hello" {
		t.Fatalf("host file = %q, %v", data, err)
	}
}
