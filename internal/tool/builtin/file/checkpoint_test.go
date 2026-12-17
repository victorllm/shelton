package file_test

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
	"shelton/internal/tool/builtin/file"
)

type checkpointHarness struct {
	workspace   string
	set         *tool.Set
	checkpoints *checkpoint.Manager
}

func newCheckpointHarness(t *testing.T, mutate func(*checkpoint.Options)) *checkpointHarness {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git executable is not available")
	}
	workspace := t.TempDir()
	environment, err := local.New(local.Options{WorkspaceRoot: workspace})
	if err != nil {
		t.Fatalf("local.New: %v", err)
	}
	options := checkpoint.Options{
		Dir:       filepath.Join(t.TempDir(), "checkpoints"),
		Workspace: workspace,
		GitPath:   gitPath,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if mutate != nil {
		mutate(&options)
	}
	manager, err := checkpoint.New(options)
	if err != nil {
		t.Fatalf("checkpoint.New: %v", err)
	}
	registry := tool.NewRegistry(tool.Options{Policy: policytest.AllowAll()})
	if err := file.Register(registry, file.Options{
		Environment: environment,
		Checkpoints: manager,
	}); err != nil {
		t.Fatalf("file.Register: %v", err)
	}
	set, err := registry.Freeze(context.Background(), "core")
	if err != nil {
		t.Fatalf("Freeze: %v", err)
	}
	t.Cleanup(func() {
		if err := environment.Close(); err != nil {
			t.Errorf("environment.Close: %v", err)
		}
	})
	return &checkpointHarness{workspace: workspace, set: set, checkpoints: manager}
}

func (h *checkpointHarness) execute(t *testing.T, name, arguments string) tool.Result {
	t.Helper()
	ctx := tool.WithSession(context.Background(), "session-file")
	result, err := h.set.Execute(ctx, tool.Call{
		ID:        "call-" + name,
		Name:      name,
		Arguments: json.RawMessage(arguments),
	})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return result
}

func TestWriteFileCreatesRollbackCheckpoint(t *testing.T) {
	harness := newCheckpointHarness(t, nil)
	path := filepath.Join(harness.workspace, "notes.txt")
	if err := os.WriteFile(path, []byte("before\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	result := harness.execute(t, "write_file", `{"path":"notes.txt","content":"after\n"}`)
	if result.IsError {
		t.Fatalf("write_file failed: %s", result.Content)
	}
	snapshots, err := harness.checkpoints.List(context.Background(), "session-file", 10)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(snapshots) != 1 {
		t.Fatalf("snapshots = %d", len(snapshots))
	}
	if snapshots[0].Tool != "write_file" {
		t.Fatalf("tool = %q", snapshots[0].Tool)
	}
	if len(snapshots[0].Paths) != 1 || snapshots[0].Paths[0] != "notes.txt" {
		t.Fatalf("paths = %v", snapshots[0].Paths)
	}
	if _, err := harness.checkpoints.Rollback(context.Background(), snapshots[0].ID, nil); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(data) != "before\n" {
		t.Fatalf("content = %q", data)
	}
}

func TestPatchCreatesRollbackCheckpointOnlyWhenChanged(t *testing.T) {
	harness := newCheckpointHarness(t, nil)
	path := filepath.Join(harness.workspace, "notes.txt")
	if err := os.WriteFile(path, []byte("alpha beta\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	result := harness.execute(t, "patch", `{"path":"notes.txt","old_string":"alpha","new_string":"gamma"}`)
	if result.IsError {
		t.Fatalf("patch failed: %s", result.Content)
	}
	snapshots, err := harness.checkpoints.List(context.Background(), "", 10)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(snapshots) != 1 {
		t.Fatalf("snapshots after change = %d", len(snapshots))
	}
	if _, err := harness.checkpoints.Rollback(context.Background(), snapshots[0].ID, nil); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "alpha beta\n" {
		t.Fatalf("content = %q, %v", data, err)
	}

	result = harness.execute(t, "patch", `{"path":"notes.txt","old_string":"missing","new_string":"x"}`)
	if !result.IsError {
		t.Fatal("patch should fail for missing text")
	}
	snapshots, err = harness.checkpoints.List(context.Background(), "", 10)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(snapshots) != 1 {
		t.Fatalf("failed patch created a checkpoint: %d", len(snapshots))
	}
}

func TestWriteFileFailsClosedWhenCheckpointUnavailable(t *testing.T) {
	harness := newCheckpointHarness(t, func(options *checkpoint.Options) {
		options.GitPath = filepath.Join(t.TempDir(), "missing-git")
	})
	path := filepath.Join(harness.workspace, "notes.txt")
	if err := os.WriteFile(path, []byte("before\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	result := harness.execute(t, "write_file", `{"path":"notes.txt","content":"after\n"}`)
	if !result.IsError {
		t.Fatal("write_file should fail when checkpointing is impossible")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "before\n" {
		t.Fatalf("file was modified: %q, %v", data, err)
	}
}
