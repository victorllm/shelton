package file_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"shelton/internal/tool/builtin/file"
)

type writePayload struct {
	Path         string `json:"path"`
	BytesWritten int    `json:"bytes_written"`
	Created      bool   `json:"created"`
}

func TestWriteFileCreatesAndPreservesPermissions(t *testing.T) {
	h := newHarness(t, nil)
	result := h.call(t, "write_file", map[string]any{"path": "notes.txt", "content": "hello"})
	requireSuccess(t, result, "write_file")
	payload := decode[writePayload](t, result)
	if payload.Path != "notes.txt" || payload.BytesWritten != 5 || !payload.Created {
		t.Fatalf("payload = %+v", payload)
	}
	if content := h.read(t, "notes.txt"); content != "hello" {
		t.Fatalf("content = %q", content)
	}
	info, err := os.Stat(filepath.Join(h.workspace, "notes.txt"))
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o644 {
		t.Fatalf("new file mode = %o, want 0644", info.Mode().Perm())
	}

	if runtime.GOOS != "windows" {
		if err := os.Chmod(filepath.Join(h.workspace, "notes.txt"), 0o600); err != nil {
			t.Fatalf("chmod: %v", err)
		}
	}
	result = h.call(t, "write_file", map[string]any{"path": "notes.txt", "content": "goodbye"})
	requireSuccess(t, result, "overwrite")
	payload = decode[writePayload](t, result)
	if payload.Created || payload.BytesWritten != 7 {
		t.Fatalf("overwrite payload = %+v", payload)
	}
	if runtime.GOOS != "windows" {
		info, err = os.Stat(filepath.Join(h.workspace, "notes.txt"))
		if err != nil {
			t.Fatalf("stat after overwrite: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("mode after overwrite = %o, want 0600", info.Mode().Perm())
		}
	}

	result = h.call(t, "write_file", map[string]any{"path": "empty.txt", "content": ""})
	requireSuccess(t, result, "write empty")
	payload = decode[writePayload](t, result)
	if !payload.Created || payload.BytesWritten != 0 || h.read(t, "empty.txt") != "" {
		t.Fatalf("empty payload = %+v", payload)
	}
}

func TestWriteFileRejectsUnsafeTargets(t *testing.T) {
	h := newHarness(t, nil)
	h.write(t, "protected.txt", "secret")
	h.write(t, "existing.txt", "old")
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "outside.txt")
	if err := os.WriteFile(outsideFile, []byte("outside"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	if err := os.Mkdir(filepath.Join(h.workspace, "directory"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	requireCode(t, h.call(t, "write_file", map[string]any{"path": "../escape.txt", "content": "x"}), string(file.CodeSecurityViolation))
	requireCode(t, h.call(t, "write_file", map[string]any{"path": "protected.txt", "content": "x"}), string(file.CodeSecurityViolation))
	requireCode(t, h.call(t, "write_file", map[string]any{"path": "directory", "content": "x"}), string(file.CodeInvalidPath))
	requireCode(t, h.call(t, "write_file", map[string]any{"path": "missing/child.txt", "content": "x"}), string(file.CodeFileNotFound))

	link := filepath.Join(h.workspace, "link.txt")
	symlinkOrSkip(t, outsideFile, link)
	requireCode(t, h.call(t, "write_file", map[string]any{"path": "link.txt", "content": "x"}), string(file.CodeSecurityViolation))
	if content, err := os.ReadFile(outsideFile); err != nil || string(content) != "outside" {
		t.Fatalf("outside file changed: %q, err = %v", content, err)
	}

	requireCode(t, h.call(t, "write_file", `{"path":"existing.txt"}`), "INVALID_ARGUMENTS")
}
