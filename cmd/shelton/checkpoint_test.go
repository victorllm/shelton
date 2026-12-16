package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"shelton/internal/app/agentops"
	"strings"
	"testing"

	"shelton/internal/checkpoint"
)

func runCheckpointForTest(t *testing.T, home string, args ...string) (int, string, string) {
	t.Helper()
	full := []string{args[0], "--home", home}
	full = append(full, args[1:]...)
	var out, errOut bytes.Buffer
	code := runCheckpoint(full, &out, &errOut)
	return code, out.String(), errOut.String()
}

func checkpointProfile(t *testing.T, enabled bool) (string, string) {
	t.Helper()
	home := t.TempDir()
	workspace := t.TempDir()
	configText := fmt.Sprintf("config_version: 1\nagent:\n  workspace: %q\ncheckpoint:\n  enabled: %t\n",
		filepath.ToSlash(workspace), enabled)
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(configText), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return home, workspace
}

func TestCheckpointCLIListAndRollback(t *testing.T) {
	home, workspace := checkpointProfile(t, true)
	manager, err := agentops.OpenCheckpointCLI(agentops.CheckpointCLIOptions{Home: home})
	if err != nil {
		t.Fatalf("agentops.OpenCheckpointCLI: %v", err)
	}
	path := filepath.Join(workspace, "notes.txt")
	if err := os.WriteFile(path, []byte("before\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	ctx := context.Background()
	handle, err := manager.Begin(ctx, checkpoint.Meta{SessionID: "cli-session", Tool: "write_file"})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if err := os.WriteFile(path, []byte("after\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := manager.Finish(ctx, handle, []string{"notes.txt"}); err != nil {
		t.Fatalf("Finish: %v", err)
	}

	code, out, errOut := runCheckpointForTest(t, home, "list")
	if code != 0 {
		t.Fatalf("list exit = %d, stderr = %s", code, errOut)
	}
	if !strings.Contains(out, "cli-session") || !strings.Contains(out, "write_file") || !strings.Contains(out, "closed") {
		t.Fatalf("list output = %s", out)
	}

	code, out, errOut = runCheckpointForTest(t, home, "list", "--json")
	if code != 0 {
		t.Fatalf("list --json exit = %d, stderr = %s", code, errOut)
	}
	var snapshots []checkpoint.Snapshot
	if err := json.Unmarshal([]byte(out), &snapshots); err != nil {
		t.Fatalf("decode list: %v\n%s", err, out)
	}
	if len(snapshots) != 1 || snapshots[0].ID != handle.ID() {
		t.Fatalf("snapshots = %+v", snapshots)
	}

	code, out, errOut = runCheckpointForTest(t, home, "rollback", handle.ID())
	if code != 0 {
		t.Fatalf("rollback exit = %d, out = %s, stderr = %s", code, out, errOut)
	}
	if !strings.Contains(out, "restored notes.txt") {
		t.Fatalf("rollback output = %s", out)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "before\n" {
		t.Fatalf("content = %q, %v", data, err)
	}

	code, out, errOut = runCheckpointForTest(t, home, "audit", "--json")
	if code != 0 {
		t.Fatalf("audit exit = %d, stderr = %s", code, errOut)
	}
	var events []checkpoint.AuditEvent
	if err := json.Unmarshal([]byte(out), &events); err != nil {
		t.Fatalf("decode audit: %v\n%s", err, out)
	}
	var rollbackSeen bool
	for _, event := range events {
		if event.Event == "checkpoint.rolled_back" {
			rollbackSeen = true
		}
	}
	if !rollbackSeen {
		t.Fatalf("audit events = %+v", events)
	}
}

func TestCheckpointCLIRollbackSessionWithPath(t *testing.T) {
	home, workspace := checkpointProfile(t, true)
	manager, err := agentops.OpenCheckpointCLI(agentops.CheckpointCLIOptions{Home: home})
	if err != nil {
		t.Fatalf("agentops.OpenCheckpointCLI: %v", err)
	}
	pathA := filepath.Join(workspace, "a.txt")
	pathB := filepath.Join(workspace, "b.txt")
	if err := os.WriteFile(pathA, []byte("a0\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	ctx := context.Background()
	handle, err := manager.Begin(ctx, checkpoint.Meta{SessionID: "session-cli"})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if err := os.WriteFile(pathA, []byte("a1\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.WriteFile(pathB, []byte("b1\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := manager.Finish(ctx, handle, []string{"a.txt", "b.txt"}); err != nil {
		t.Fatalf("Finish: %v", err)
	}

	code, out, errOut := runCheckpointForTest(t, home, "rollback-session", "--path", "a.txt", "session-cli")
	if code != 0 {
		t.Fatalf("rollback-session exit = %d, out = %s, stderr = %s", code, out, errOut)
	}
	data, err := os.ReadFile(pathA)
	if err != nil || string(data) != "a0\n" {
		t.Fatalf("a.txt = %q, %v", data, err)
	}
	if _, err := os.Stat(pathB); err != nil {
		t.Fatalf("b.txt should have been kept: %v", err)
	}
}

func TestCheckpointCLIRequiresEnabled(t *testing.T) {
	home, _ := checkpointProfile(t, false)
	code, _, errOut := runCheckpointForTest(t, home, "list")
	if code != 1 {
		t.Fatalf("exit = %d", code)
	}
	if !strings.Contains(errOut, "checkpoint.enabled is false") {
		t.Fatalf("stderr = %s", errOut)
	}
}

func TestCheckpointCLIRejectsUnknownSubcommand(t *testing.T) {
	var out, errOut bytes.Buffer
	code := runCheckpoint([]string{"nope"}, &out, &errOut)
	if code != 2 {
		t.Fatalf("exit = %d", code)
	}
	if !strings.Contains(errOut.String(), "unknown checkpoint command") {
		t.Fatalf("stderr = %s", errOut.String())
	}
}
