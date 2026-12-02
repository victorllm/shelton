package checkpoint

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/model"
)

func requireGit(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git executable is not available")
	}
	return path
}

func newTestManager(t *testing.T, workspace string, mutate func(*Options)) *Manager {
	t.Helper()
	gitPath := requireGit(t)
	options := Options{
		Dir:       filepath.Join(t.TempDir(), "checkpoints"),
		Workspace: workspace,
		GitPath:   gitPath,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if mutate != nil {
		mutate(&options)
	}
	manager, err := New(options)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return manager
}

func newWorkspace(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	return dir
}

func writeFile(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func treePaths(t *testing.T, manager *Manager, commit string) []string {
	t.Helper()
	output, err := manager.git.run(context.Background(), "", "ls-tree", "-r", "--name-only", commit)
	if err != nil {
		t.Fatalf("ls-tree: %v", err)
	}
	var paths []string
	for _, line := range strings.Split(output, "\n") {
		if line != "" {
			paths = append(paths, line)
		}
	}
	return paths
}

func TestGitEnvironmentDoesNotInheritSecrets(t *testing.T) {
	t.Setenv("SHELTON_TEST_SECRET", "top-secret")
	workspace := newWorkspace(t)
	manager := newTestManager(t, workspace, nil)
	env := manager.git.environment("")
	var hasPath, hasConfig bool
	for _, entry := range env {
		if strings.HasPrefix(entry, "SHELTON_TEST_SECRET=") {
			t.Fatalf("git environment inherited a secret: %s", entry)
		}
		if strings.HasPrefix(entry, "PATH=") {
			hasPath = true
		}
		if strings.HasPrefix(entry, "GIT_CONFIG_GLOBAL=") {
			hasConfig = true
		}
	}
	if !hasPath || !hasConfig {
		t.Fatalf("git environment is missing the baseline (PATH=%t config=%t)", hasPath, hasConfig)
	}
}

func TestBeginFinishRollbackRestoresFile(t *testing.T) {
	workspace := newWorkspace(t)
	writeFile(t, filepath.Join(workspace, "notes.txt"), "before\n", 0o644)
	manager := newTestManager(t, workspace, nil)
	ctx := context.Background()

	handle, err := manager.Begin(ctx, Meta{SessionID: "sess-1", Tool: "write_file", Reason: "test"})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	writeFile(t, filepath.Join(workspace, "notes.txt"), "after\n", 0o644)
	if err := manager.Finish(ctx, handle, []string{"notes.txt"}); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	snapshot, err := manager.Get(ctx, handle.ID())
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if snapshot.Open {
		t.Fatal("snapshot should be closed")
	}
	if len(snapshot.Paths) != 1 || snapshot.Paths[0] != "notes.txt" {
		t.Fatalf("paths = %v", snapshot.Paths)
	}
	result, err := manager.Rollback(ctx, handle.ID(), nil)
	if err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if len(result.Restored) != 1 || result.Restored[0] != "notes.txt" {
		t.Fatalf("restored = %v", result.Restored)
	}
	if got := readFile(t, filepath.Join(workspace, "notes.txt")); got != "before\n" {
		t.Fatalf("content = %q", got)
	}
}

func TestRollbackRestoresFileLargerThanMetadataOutputLimit(t *testing.T) {
	workspace := newWorkspace(t)
	body := strings.Repeat("0123456789abcdef", (5<<20)/16)
	path := filepath.Join(workspace, "big.dat")
	writeFile(t, path, body, 0o644)
	manager := newTestManager(t, workspace, nil)
	ctx := context.Background()

	handle, err := manager.Begin(ctx, Meta{SessionID: "sess-large"})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	writeFile(t, path, "replaced\n", 0o644)
	if err := manager.Finish(ctx, handle, []string{"big.dat"}); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if _, err := manager.Rollback(ctx, handle.ID(), nil); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(data, []byte(body)) {
		t.Fatalf("restored content differs (%d bytes, want %d)", len(data), len(body))
	}
}

func TestRollbackDeletesFileCreatedAfterCheckpoint(t *testing.T) {
	workspace := newWorkspace(t)
	writeFile(t, filepath.Join(workspace, "keep.txt"), "keep\n", 0o644)
	manager := newTestManager(t, workspace, nil)
	ctx := context.Background()

	handle, err := manager.Begin(ctx, Meta{SessionID: "sess-1", Tool: "write_file"})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	writeFile(t, filepath.Join(workspace, "new.txt"), "new\n", 0o644)
	if err := manager.Finish(ctx, handle, []string{"new.txt"}); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	result, err := manager.Rollback(ctx, handle.ID(), nil)
	if err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if len(result.Deleted) != 1 || result.Deleted[0] != "new.txt" {
		t.Fatalf("deleted = %v", result.Deleted)
	}
	if _, err := os.Lstat(filepath.Join(workspace, "new.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("new.txt still exists: %v", err)
	}
}

func TestSnapshotExcludesSecretsAndLargeFiles(t *testing.T) {
	workspace := newWorkspace(t)
	writeFile(t, filepath.Join(workspace, "app.txt"), "app\n", 0o644)
	writeFile(t, filepath.Join(workspace, ".env"), "SECRET=1\n", 0o600)
	writeFile(t, filepath.Join(workspace, ".env.local"), "SECRET=2\n", 0o600)
	writeFile(t, filepath.Join(workspace, "server.pem"), "key\n", 0o600)
	writeFile(t, filepath.Join(workspace, "large.bin"), strings.Repeat("x", 128), 0o644)
	manager := newTestManager(t, workspace, func(options *Options) {
		options.MaxFileBytes = 64
	})
	handle, err := manager.Begin(context.Background(), Meta{SessionID: "s"})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	paths := treePaths(t, manager, handle.snapshot.Commit)
	if len(paths) != 1 || paths[0] != "app.txt" {
		t.Fatalf("tree paths = %v", paths)
	}
	if _, ok := handle.skipped["large.bin"]; !ok {
		t.Fatalf("large file was not marked as skipped: %v", handle.skipped)
	}
}

func TestFinishDropsSkippedFilesFromKnownPaths(t *testing.T) {
	workspace := newWorkspace(t)
	writeFile(t, filepath.Join(workspace, "large.bin"), strings.Repeat("a", 128), 0o644)
	manager := newTestManager(t, workspace, func(options *Options) { options.MaxFileBytes = 64 })
	ctx := context.Background()
	handle, err := manager.Begin(ctx, Meta{})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	writeFile(t, filepath.Join(workspace, "large.bin"), strings.Repeat("b", 128), 0o644)
	if err := manager.Finish(ctx, handle, []string{"large.bin"}); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	snapshot, err := manager.Get(ctx, handle.ID())
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(snapshot.Paths) != 0 {
		t.Fatalf("large file should not be a rollback target: %v", snapshot.Paths)
	}
}

func TestTerminalFinishDetectsChangesByDiff(t *testing.T) {
	workspace := newWorkspace(t)
	writeFile(t, filepath.Join(workspace, "script.sh"), "one\n", 0o755)
	manager := newTestManager(t, workspace, nil)
	ctx := context.Background()
	handle, err := manager.Begin(ctx, Meta{SessionID: "sess", Tool: "terminal"})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	writeFile(t, filepath.Join(workspace, "script.sh"), "two\n", 0o755)
	writeFile(t, filepath.Join(workspace, "generated.txt"), "gen\n", 0o644)
	if err := manager.Finish(ctx, handle, nil); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	snapshot, err := manager.Get(ctx, handle.ID())
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(snapshot.Paths) != 2 {
		t.Fatalf("paths = %v", snapshot.Paths)
	}
	if _, err := manager.Rollback(ctx, handle.ID(), nil); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if got := readFile(t, filepath.Join(workspace, "script.sh")); got != "one\n" {
		t.Fatalf("script content = %q", got)
	}
	if _, err := os.Lstat(filepath.Join(workspace, "generated.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("generated.txt still exists")
	}
	if info, err := os.Stat(filepath.Join(workspace, "script.sh")); err != nil || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("executable bit not preserved: %v %v", info, err)
	}
}

func TestRollbackRestoresSymlink(t *testing.T) {
	workspace := newWorkspace(t)
	writeFile(t, filepath.Join(workspace, "target.txt"), "target\n", 0o644)
	if err := os.Symlink("target.txt", filepath.Join(workspace, "link.txt")); err != nil {
		t.Skipf("symlinks not supported: %v", err)
	}
	manager := newTestManager(t, workspace, nil)
	ctx := context.Background()
	handle, err := manager.Begin(ctx, Meta{})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if err := os.Remove(filepath.Join(workspace, "link.txt")); err != nil {
		t.Fatalf("remove link: %v", err)
	}
	if err := manager.Finish(ctx, handle, nil); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if _, err := manager.Rollback(ctx, handle.ID(), nil); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	target, err := os.Readlink(filepath.Join(workspace, "link.txt"))
	if err != nil {
		t.Fatalf("readlink: %v", err)
	}
	if target != "target.txt" {
		t.Fatalf("target = %q", target)
	}
}

func TestValidateSymlinkTarget(t *testing.T) {
	type symlinkCase struct {
		name     string
		relative string
		target   string
		wantErr  bool
	}
	tests := []symlinkCase{
		{name: "simple", relative: "link.txt", target: "target.txt"},
		{name: "parent within workspace", relative: "dir/link.txt", target: "../other.txt"},
		{name: "escape root", relative: "link.txt", target: "../outside", wantErr: true},
		{name: "absolute", relative: "link.txt", target: "/etc/passwd", wantErr: true},
		{name: "empty", relative: "link.txt", target: "", wantErr: true},
		{name: "nul", relative: "link.txt", target: "a\x00b", wantErr: true},
	}
	if runtime.GOOS == "windows" {
		tests = append(tests,
			symlinkCase{name: "windows rooted", relative: "link.txt", target: `\outside`, wantErr: true},
			symlinkCase{name: "windows backslash escape", relative: "dir/link.txt", target: `..\..\outside`, wantErr: true},
			symlinkCase{name: "windows drive relative", relative: "link.txt", target: `C:outside`, wantErr: true},
		)
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateSymlinkTarget(test.relative, test.target)
			if test.wantErr && err == nil {
				t.Fatalf("validateSymlinkTarget(%q, %q) = nil, want error", test.relative, test.target)
			}
			if !test.wantErr && err != nil {
				t.Fatalf("validateSymlinkTarget(%q, %q) = %v", test.relative, test.target, err)
			}
		})
	}
}

func TestSessionRollbackRestoresEarliestState(t *testing.T) {
	workspace := newWorkspace(t)
	writeFile(t, filepath.Join(workspace, "a.txt"), "a0\n", 0o644)
	manager := newTestManager(t, workspace, nil)
	ctx := context.Background()

	first, err := manager.Begin(ctx, Meta{SessionID: "sess-1", Tool: "write_file"})
	if err != nil {
		t.Fatalf("Begin first: %v", err)
	}
	writeFile(t, filepath.Join(workspace, "a.txt"), "a1\n", 0o644)
	writeFile(t, filepath.Join(workspace, "b.txt"), "b1\n", 0o644)
	if err := manager.Finish(ctx, first, []string{"a.txt", "b.txt"}); err != nil {
		t.Fatalf("Finish first: %v", err)
	}

	second, err := manager.Begin(ctx, Meta{SessionID: "sess-1", Tool: "write_file"})
	if err != nil {
		t.Fatalf("Begin second: %v", err)
	}
	writeFile(t, filepath.Join(workspace, "a.txt"), "a2\n", 0o644)
	if err := manager.Finish(ctx, second, []string{"a.txt"}); err != nil {
		t.Fatalf("Finish second: %v", err)
	}

	result, err := manager.RollbackSession(ctx, "sess-1", nil)
	if err != nil {
		t.Fatalf("RollbackSession: %v", err)
	}
	if got := readFile(t, filepath.Join(workspace, "a.txt")); got != "a0\n" {
		t.Fatalf("a.txt = %q", got)
	}
	if _, err := os.Lstat(filepath.Join(workspace, "b.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("b.txt should have been deleted")
	}
	if len(result.Restored) != 1 || result.Restored[0] != "a.txt" {
		t.Fatalf("restored = %v", result.Restored)
	}
	if len(result.Deleted) != 1 || result.Deleted[0] != "b.txt" {
		t.Fatalf("deleted = %v", result.Deleted)
	}
}

func TestRollbackRejectsEscapingAndSensitivePaths(t *testing.T) {
	workspace := newWorkspace(t)
	writeFile(t, filepath.Join(workspace, "a.txt"), "a\n", 0o644)
	manager := newTestManager(t, workspace, nil)
	ctx := context.Background()
	handle, err := manager.Begin(ctx, Meta{})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if err := manager.Finish(ctx, handle, []string{"a.txt"}); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	for _, path := range []string{"../outside.txt", "/etc/passwd", ".env"} {
		_, err := manager.Rollback(ctx, handle.ID(), []string{path})
		if err == nil {
			t.Fatalf("path %q was accepted", path)
		}
		modelErr, ok := err.(*model.Error)
		if !ok || (modelErr.Code != model.CodeSecurity && modelErr.Code != model.CodeInvalidInput) {
			t.Fatalf("path %q error = %v", path, err)
		}
	}
}

func TestRollbackRefusesDirectoryReplacement(t *testing.T) {
	workspace := newWorkspace(t)
	writeFile(t, filepath.Join(workspace, "item"), "file\n", 0o644)
	manager := newTestManager(t, workspace, nil)
	ctx := context.Background()
	handle, err := manager.Begin(ctx, Meta{})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if err := os.Remove(filepath.Join(workspace, "item")); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(workspace, "item"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := manager.Finish(ctx, handle, []string{"item"}); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	result, err := manager.Rollback(ctx, handle.ID(), nil)
	if err == nil {
		t.Fatal("expected rollback failure")
	}
	if len(result.Errors) != 1 {
		t.Fatalf("errors = %v", result.Errors)
	}
	if info, statErr := os.Stat(filepath.Join(workspace, "item")); statErr != nil || !info.IsDir() {
		t.Fatalf("directory should remain: %v %v", info, statErr)
	}
}

func TestCheckpointQuotaPrunesOldest(t *testing.T) {
	workspace := newWorkspace(t)
	writeFile(t, filepath.Join(workspace, "file.txt"), "0\n", 0o644)
	manager := newTestManager(t, workspace, func(options *Options) { options.MaxCheckpoints = 2 })
	ctx := context.Background()
	var ids []string
	for index := 0; index < 4; index++ {
		handle, err := manager.Begin(ctx, Meta{SessionID: "quota"})
		if err != nil {
			t.Fatalf("Begin %d: %v", index, err)
		}
		writeFile(t, filepath.Join(workspace, "file.txt"), strings.Repeat("x", index+1), 0o644)
		if err := manager.Finish(ctx, handle, []string{"file.txt"}); err != nil {
			t.Fatalf("Finish %d: %v", index, err)
		}
		ids = append(ids, handle.ID())
	}
	snapshots, err := manager.List(ctx, "", 10)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(snapshots) != 2 {
		t.Fatalf("snapshots = %d", len(snapshots))
	}
	if snapshots[0].ID != ids[3] || snapshots[1].ID != ids[2] {
		t.Fatalf("retained = %s, %s", snapshots[0].ID, snapshots[1].ID)
	}
	if _, err := manager.Get(ctx, ids[0]); err == nil {
		t.Fatal("old checkpoint should have been pruned")
	}
	if _, err := manager.RollbackSession(ctx, "quota", nil); err == nil {
		t.Fatal("session rollback should fail after its history was pruned")
	}
}

func TestBeginFailsWhenGitUnavailable(t *testing.T) {
	workspace := newWorkspace(t)
	manager, err := New(Options{
		Dir:       filepath.Join(t.TempDir(), "checkpoints"),
		Workspace: workspace,
		GitPath:   filepath.Join(t.TempDir(), "missing-git"),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = manager.Begin(context.Background(), Meta{})
	if err == nil {
		t.Fatal("expected error")
	}
	modelErr, ok := err.(*model.Error)
	if !ok || modelErr.Code != model.CodeUnavailable {
		t.Fatalf("error = %v", err)
	}
}

func TestAuditRecordsLifecycle(t *testing.T) {
	workspace := newWorkspace(t)
	writeFile(t, filepath.Join(workspace, "a.txt"), "a\n", 0o644)
	manager := newTestManager(t, workspace, nil)
	ctx := context.Background()
	handle, err := manager.Begin(ctx, Meta{SessionID: "audit-session", Tool: "write_file"})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	writeFile(t, filepath.Join(workspace, "a.txt"), "b\n", 0o644)
	if err := manager.Finish(ctx, handle, []string{"a.txt"}); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if _, err := manager.Rollback(ctx, handle.ID(), nil); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	events, err := manager.Audit(ctx, 10)
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	var names []string
	for _, event := range events {
		names = append(names, event.Event)
	}
	joined := strings.Join(names, ",")
	for _, want := range []string{eventCreated, eventCompleted, eventRolledBack} {
		if !strings.Contains(joined, want) {
			t.Fatalf("audit events %v missing %s", names, want)
		}
	}
}

func TestConcurrentCheckpointsSerialize(t *testing.T) {
	workspace := newWorkspace(t)
	writeFile(t, filepath.Join(workspace, "base.txt"), "base\n", 0o644)
	manager := newTestManager(t, workspace, nil)
	ctx := context.Background()
	const workers = 4
	var wait sync.WaitGroup
	errs := make(chan error, workers)
	for index := 0; index < workers; index++ {
		wait.Add(1)
		go func(worker int) {
			defer wait.Done()
			handle, err := manager.Begin(ctx, Meta{SessionID: "concurrent", Tool: "terminal"})
			if err != nil {
				errs <- err
				return
			}
			name := filepath.Join(workspace, "file-"+string(rune('a'+worker))+".txt")
			if err := os.WriteFile(name, []byte("value\n"), 0o644); err != nil {
				errs <- err
				return
			}
			errs <- manager.Finish(ctx, handle, nil)
		}(index)
	}
	wait.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("worker: %v", err)
		}
	}
	snapshots, err := manager.List(ctx, "", 10)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(snapshots) != workers {
		t.Fatalf("snapshots = %d", len(snapshots))
	}
}

func TestOpenCheckpointRequiresExplicitPaths(t *testing.T) {
	workspace := newWorkspace(t)
	writeFile(t, filepath.Join(workspace, "a.txt"), "a\n", 0o644)
	manager := newTestManager(t, workspace, nil)
	ctx := context.Background()
	handle, err := manager.Begin(ctx, Meta{})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if _, err := manager.Rollback(ctx, handle.ID(), nil); err == nil {
		t.Fatal("expected conflict for open checkpoint")
	}
	if _, err := manager.Rollback(ctx, handle.ID(), []string{"a.txt"}); err != nil {
		t.Fatalf("explicit rollback of open checkpoint: %v", err)
	}
}

func TestListLimitAndSessionFilter(t *testing.T) {
	workspace := newWorkspace(t)
	writeFile(t, filepath.Join(workspace, "a.txt"), "a\n", 0o644)
	manager := newTestManager(t, workspace, nil)
	ctx := context.Background()
	for _, session := range []string{"one", "two", "one"} {
		handle, err := manager.Begin(ctx, Meta{SessionID: session})
		if err != nil {
			t.Fatalf("Begin: %v", err)
		}
		if err := manager.Finish(ctx, handle, []string{}); err != nil {
			t.Fatalf("Finish: %v", err)
		}
	}
	snapshots, err := manager.List(ctx, "one", 10)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(snapshots) != 2 {
		t.Fatalf("snapshots = %d", len(snapshots))
	}
	limited, err := manager.List(ctx, "", 1)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(limited) != 1 {
		t.Fatalf("limited = %d", len(limited))
	}
}

func TestWorkspaceKeyIsCanonical(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "ws")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(workspace, link); err != nil {
		t.Skip("symlinks unavailable")
	}
	if WorkspaceKey(workspace) != WorkspaceKey(link) {
		t.Fatal("workspace keys differ for equivalent paths")
	}
	if WorkspaceKey(workspace) == WorkspaceKey(filepath.Join(root, "other")) {
		t.Fatal("workspace keys should differ")
	}
}

func TestAuditTailAndLimit(t *testing.T) {
	workspace := newWorkspace(t)
	writeFile(t, filepath.Join(workspace, "a.txt"), "a\n", 0o644)
	manager := newTestManager(t, workspace, func(options *Options) {
		options.Clock = func() time.Time { return time.Unix(1700000000, 0) }
	})
	ctx := context.Background()
	for index := 0; index < 5; index++ {
		handle, err := manager.Begin(ctx, Meta{SessionID: "tail"})
		if err != nil {
			t.Fatalf("Begin: %v", err)
		}
		if err := manager.Finish(ctx, handle, []string{}); err != nil {
			t.Fatalf("Finish: %v", err)
		}
	}
	events, err := manager.Audit(ctx, 3)
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("events = %d", len(events))
	}
}
