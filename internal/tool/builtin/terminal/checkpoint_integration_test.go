//go:build !windows

package terminal_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"shelton/internal/checkpoint"
	"shelton/internal/env/local"
	"shelton/internal/policy/policytest"
	"shelton/internal/tool"
	"shelton/internal/tool/builtin/process"
	"shelton/internal/tool/builtin/terminal"
)

func TestTerminalCheckpointRollsBackShellChanges(t *testing.T) {
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git executable is not available")
	}
	workspace := t.TempDir()
	environment, err := local.New(local.Options{WorkspaceRoot: workspace})
	if err != nil {
		t.Fatalf("local.New: %v", err)
	}
	manager, err := checkpoint.New(checkpoint.Options{
		Dir:       filepath.Join(t.TempDir(), "checkpoints"),
		Workspace: workspace,
		GitPath:   gitPath,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("checkpoint.New: %v", err)
	}
	processes := process.NewManager(process.ManagerOptions{MaxProcesses: 4})
	registry := tool.NewRegistry(tool.Options{Policy: policytest.AllowAll()})
	if err := terminal.Register(registry, terminal.Options{
		Environment: environment,
		Processes:   processes,
		Checkpoints: manager,
	}); err != nil {
		t.Fatalf("terminal.Register: %v", err)
	}
	set, err := registry.Freeze(context.Background(), "core")
	if err != nil {
		t.Fatalf("Freeze: %v", err)
	}
	t.Cleanup(func() {
		_ = processes.Close(context.Background())
		_ = environment.Close()
	})

	path := filepath.Join(workspace, "notes.txt")
	if err := os.WriteFile(path, []byte("before\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	ctx := tool.WithSession(context.Background(), "session-terminal")
	result, err := set.Execute(ctx, tool.Call{
		ID:        "call-terminal",
		Name:      "terminal",
		Arguments: json.RawMessage(`{"command":"printf 'after\n' > notes.txt"}`),
	})
	if err != nil {
		t.Fatalf("terminal: %v", err)
	}
	if result.IsError {
		t.Fatalf("terminal failed: %s", result.Content)
	}
	snapshots, err := manager.List(context.Background(), "session-terminal", 10)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(snapshots) != 1 {
		t.Fatalf("snapshots = %d", len(snapshots))
	}
	if snapshots[0].Tool != "terminal" {
		t.Fatalf("tool = %q", snapshots[0].Tool)
	}
	if len(snapshots[0].Paths) != 1 || snapshots[0].Paths[0] != "notes.txt" {
		t.Fatalf("paths = %v", snapshots[0].Paths)
	}
	if _, err := manager.Rollback(context.Background(), snapshots[0].ID, nil); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "before\n" {
		t.Fatalf("content = %q, %v", data, err)
	}
}
