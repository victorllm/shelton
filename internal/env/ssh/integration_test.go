//go:build !windows

package ssh

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"shelton/internal/env"
	"shelton/internal/model"
)

// TestSSHEnvironmentIntegration is opt-in because it needs a real remote
// host. Configure:
//
//	SHELTON_SSH_TEST_HOST=example.com
//	SHELTON_SSH_TEST_USER=shelton
//	SHELTON_SSH_TEST_WORKSPACE=/srv/shelton-test
//	SHELTON_SSH_TEST_PORT=22
//	SHELTON_SSH_TEST_KEY=~/.ssh/id_ed25519
//	SHELTON_SSH_TEST_KNOWN_HOSTS=~/.ssh/known_hosts
func TestSSHEnvironmentIntegration(t *testing.T) {
	host := os.Getenv("SHELTON_SSH_TEST_HOST")
	user := os.Getenv("SHELTON_SSH_TEST_USER")
	workspace := os.Getenv("SHELTON_SSH_TEST_WORKSPACE")
	if host == "" || user == "" || workspace == "" {
		t.Skip("SHELTON_SSH_TEST_HOST, SHELTON_SSH_TEST_USER and SHELTON_SSH_TEST_WORKSPACE are not set")
	}
	port := 22
	if raw := os.Getenv("SHELTON_SSH_TEST_PORT"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil {
			t.Fatalf("SHELTON_SSH_TEST_PORT: %v", err)
		}
		port = parsed
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	environment, err := New(ctx, Options{
		Host:           host,
		Port:           port,
		User:           user,
		KeyFile:        os.Getenv("SHELTON_SSH_TEST_KEY"),
		KnownHostsFile: os.Getenv("SHELTON_SSH_TEST_KNOWN_HOSTS"),
		WorkspaceRoot:  workspace,
		StartupTimeout: 20 * time.Second,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() {
		if err := environment.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	}()

	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	dir := "shelton-test-" + hex.EncodeToString(suffix[:])
	cleanup := func() {
		_, _ = environment.Exec(context.Background(), env.ExecSpec{Command: "rm -f -- " + shellQuote(dir+"/notes.txt") + " " + shellQuote(dir+"/nested.txt")})
		_, _ = environment.Exec(context.Background(), env.ExecSpec{Command: "rmdir -- " + shellQuote(dir) + " 2>/dev/null || true"})
	}
	if _, err := environment.Exec(ctx, env.ExecSpec{Command: "mkdir -- " + shellQuote(dir)}); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	defer cleanup()

	result, err := environment.Exec(ctx, env.ExecSpec{Command: "pwd"})
	if err != nil || strings.TrimSpace(result.Stdout) != workspace {
		t.Fatalf("pwd = %q, %v; want %q", result.Stdout, err, workspace)
	}
	if err := environment.WriteFile(ctx, dir+"/notes.txt", []byte("alpha\nbeta\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	content, err := environment.ReadFile(ctx, dir+"/notes.txt", 0, 0)
	if err != nil || string(content) != "alpha\nbeta\n" {
		t.Fatalf("ReadFile = %q, %v", content, err)
	}
	info, err := environment.Stat(ctx, dir+"/notes.txt")
	if err != nil || info.Size != int64(len("alpha\nbeta\n")) || info.IsDir {
		t.Fatalf("Stat = %+v, %v", info, err)
	}
	globbed, err := environment.Glob(ctx, dir+"/*.txt")
	if err != nil || len(globbed) != 1 || globbed[0] != dir+"/notes.txt" {
		t.Fatalf("Glob = %v, %v", globbed, err)
	}
	matches, err := environment.Grep(ctx, "beta", dir, env.GrepOptions{})
	if err != nil || len(matches) != 1 || matches[0].Path != dir+"/notes.txt" {
		t.Fatalf("Grep = %+v, %v", matches, err)
	}
	if _, err := environment.ReadFile(ctx, "../outside.txt", 0, 0); !model.IsCode(err, model.CodeSecurity) {
		t.Fatalf("ReadFile(escape) error = %v, want security", err)
	}
}
