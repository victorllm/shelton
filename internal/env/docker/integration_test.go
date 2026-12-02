//go:build !windows

package docker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shelton/internal/env"
	"shelton/internal/model"
)

// TestDockerEnvironmentIntegration exercises a real Docker daemon. It skips
// cleanly when Docker is unavailable or the test image has not been pulled,
// so make check remains offline and CI does not need Docker.
func TestDockerEnvironmentIntegration(t *testing.T) {
	dockerPath, err := exec.LookPath("docker")
	if err != nil {
		t.Skip("docker CLI is not installed")
	}
	infoCtx, infoCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer infoCancel()
	if err := exec.CommandContext(infoCtx, dockerPath, "info").Run(); err != nil {
		t.Skipf("docker daemon is unavailable: %v", err)
	}
	image := strings.TrimSpace(os.Getenv("SHELTON_DOCKER_TEST_IMAGE"))
	if image == "" {
		image = "debian:bookworm-slim"
	}
	if err := exec.Command(dockerPath, "image", "inspect", image).Run(); err != nil {
		t.Skipf("test image %q is not available; pull it or set SHELTON_DOCKER_TEST_IMAGE", image)
	}

	workspace := t.TempDir()
	environment, err := New(context.Background(), Options{
		WorkspaceRoot:  workspace,
		Image:          image,
		DockerPath:     dockerPath,
		ContainerName:  "shelton-integration-" + strings.ReplaceAll(filepath.Base(workspace), "_", "-"),
		StartupTimeout: 2 * time.Minute,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() {
		if err := environment.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	result, err := environment.Exec(ctx, env.ExecSpec{Command: "pwd"})
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("pwd = %+v, %v", result, err)
	}
	if strings.TrimSpace(result.Stdout) != workspace {
		t.Fatalf("pwd = %q, want workspace %q", result.Stdout, workspace)
	}

	if err := environment.WriteFile(ctx, "from-tool.txt", []byte("tool data\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	result, err = environment.Exec(ctx, env.ExecSpec{Command: "cat from-tool.txt"})
	if err != nil || result.Stdout != "tool data\n" {
		t.Fatalf("container cat = %+v, %v", result, err)
	}
	result, err = environment.Exec(ctx, env.ExecSpec{Command: "echo container data > from-container.txt"})
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("container write = %+v, %v", result, err)
	}
	hostData, err := os.ReadFile(filepath.Join(workspace, "from-container.txt"))
	if err != nil || string(hostData) != "container data\n" {
		t.Fatalf("host read after container write = %q, %v", hostData, err)
	}
	data, err := environment.ReadFile(ctx, "from-container.txt", 0, 0)
	if err != nil || string(data) != "container data\n" {
		t.Fatalf("ReadFile() = %q, %v", data, err)
	}
	if _, err := environment.Stat(ctx, "from-tool.txt"); err != nil {
		t.Fatalf("Stat() error = %v", err)
	}
	files, err := environment.Glob(ctx, "*.txt")
	if err != nil || len(files) != 2 {
		t.Fatalf("Glob() = %v, %v", files, err)
	}
	matches, err := environment.Grep(ctx, "data", ".", env.GrepOptions{})
	if err != nil || len(matches) < 2 {
		t.Fatalf("Grep() = %+v, %v", matches, err)
	}

	if _, err := environment.ReadFile(ctx, filepath.Join(workspace, "from-tool.txt"), 0, 0); err != nil {
		t.Fatalf("absolute ReadFile() error = %v", err)
	}
	if err := environment.WriteFile(ctx, "../escape.txt", []byte("x"), 0o600); !model.IsCode(err, model.CodeSecurity) {
		t.Fatalf("escape WriteFile() error = %v, want security", err)
	}

	// The root filesystem is read-only, but /tmp and the workspace remain
	// writable. Commands run as a non-root UID when the host is non-root.
	if result, err := environment.Exec(ctx, env.ExecSpec{Command: "mkdir /shelton-root-test"}); err == nil && result.ExitCode == 0 {
		t.Fatal("root filesystem is writable")
	}
	if result, err := environment.Exec(ctx, env.ExecSpec{Command: "echo ok > /tmp/shelton-test"}); err != nil || result.ExitCode != 0 {
		t.Fatalf("/tmp write = %+v, %v", result, err)
	}
	result, err = environment.Exec(ctx, env.ExecSpec{Command: "grep '^NoNewPrivs:' /proc/self/status"})
	if err != nil || !strings.Contains(result.Stdout, "1") {
		t.Fatalf("NoNewPrivs = %+v, %v", result, err)
	}
	result, err = environment.Exec(ctx, env.ExecSpec{Command: "ls /sys/class/net"})
	if err != nil {
		t.Fatalf("list network interfaces: %+v, %v", result, err)
	}
	if strings.Contains(result.Stdout, "eth0") {
		t.Fatalf("network is not disabled: %q", result.Stdout)
	}

	handle, err := environment.Start(ctx, env.ExecSpec{Command: "sleep 30"})
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	if err := handle.Kill(); err != nil {
		t.Fatalf("Kill() error = %v", err)
	}
	select {
	case <-handle.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("background process did not exit after Kill")
	}

	name := environment.ContainerName()
	if err := environment.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	checkCtx, checkCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer checkCancel()
	if err := exec.CommandContext(checkCtx, dockerPath, "inspect", name).Run(); err == nil {
		t.Fatalf("container %q still exists after Close()", name)
	}
	if _, err := os.Stat(filepath.Join(workspace, "from-container.txt")); err != nil {
		t.Fatalf("workspace data was not preserved: %v", err)
	}
}
