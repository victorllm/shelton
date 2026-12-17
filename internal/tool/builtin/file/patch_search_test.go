package file_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"shelton/internal/tool/builtin/file"
)

type patchPayload struct {
	Path         string `json:"path"`
	Replacements int    `json:"replacements"`
	Changed      bool   `json:"changed"`
	SizeBytes    int    `json:"size_bytes"`
}

func TestPatchExactReplacement(t *testing.T) {
	h := newHarness(t, nil)
	h.write(t, "file.txt", "foo foo\nbar\n")

	result := h.call(t, "patch", map[string]any{
		"path": "file.txt", "old_string": "foo", "new_string": "qux",
	})
	requireCode(t, result, string(file.CodePatchConflict))

	result = h.call(t, "patch", map[string]any{
		"path": "file.txt", "old_string": "foo\nbar", "new_string": "baz",
	})
	requireSuccess(t, result, "patch")
	payload := decode[patchPayload](t, result)
	if !payload.Changed || payload.Replacements != 1 || payload.SizeBytes != len("foo baz\n") {
		t.Fatalf("payload = %+v", payload)
	}
	if content := h.read(t, "file.txt"); content != "foo baz\n" {
		t.Fatalf("content = %q", content)
	}

	result = h.call(t, "patch", map[string]any{
		"path": "file.txt", "old_string": "nope", "new_string": "x",
	})
	requireCode(t, result, string(file.CodePatchConflict))

	result = h.call(t, "patch", map[string]any{
		"path": "file.txt", "old_string": "baz", "new_string": "baz",
	})
	requireSuccess(t, result, "no-op patch")
	payload = decode[patchPayload](t, result)
	if payload.Changed || payload.Replacements != 1 {
		t.Fatalf("no-op payload = %+v", payload)
	}
}

func TestPatchReplaceAllAndModePreservation(t *testing.T) {
	h := newHarness(t, nil)
	h.write(t, "file.txt", "foo foo\nbar\n")
	if runtime.GOOS != "windows" {
		if err := os.Chmod(filepath.Join(h.workspace, "file.txt"), 0o600); err != nil {
			t.Fatalf("chmod: %v", err)
		}
	}

	result := h.call(t, "patch", map[string]any{
		"path": "file.txt", "old_string": "foo", "new_string": "qux", "replace_all": true,
	})
	requireSuccess(t, result, "patch all")
	payload := decode[patchPayload](t, result)
	if payload.Replacements != 2 || !payload.Changed {
		t.Fatalf("payload = %+v", payload)
	}
	if content := h.read(t, "file.txt"); content != "qux qux\nbar\n" {
		t.Fatalf("content = %q", content)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(h.workspace, "file.txt"))
		if err != nil {
			t.Fatalf("stat: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %o, want 0600", info.Mode().Perm())
		}
	}
}

func TestPatchRejectsBinaryProtectedAndLargeFiles(t *testing.T) {
	h := newHarness(t, nil)
	h.write(t, "binary.bin", "foo\x00bar")
	h.write(t, "protected.txt", "foo")
	requireCode(t, h.call(t, "patch", map[string]any{
		"path": "binary.bin", "old_string": "foo", "new_string": "x",
	}), string(file.CodeBinaryFile))
	requireCode(t, h.call(t, "patch", map[string]any{
		"path": "protected.txt", "old_string": "foo", "new_string": "x",
	}), string(file.CodeSecurityViolation))

	small := newHarness(t, func(options *file.Options) { options.MaxReadBytes = 4 })
	small.write(t, "large.txt", "0123456789")
	requireCode(t, small.call(t, "patch", map[string]any{
		"path": "large.txt", "old_string": "0", "new_string": "x",
	}), string(file.CodeFileTooLarge))
}

type searchPayload struct {
	Pattern string `json:"pattern"`
	Path    string `json:"path"`
	Matches []struct {
		Path string `json:"path"`
		Line int    `json:"line"`
		Text string `json:"text"`
	} `json:"matches"`
	Truncated bool `json:"truncated"`
}

func (p searchPayload) matchPairs() []string {
	pairs := make([]string, 0, len(p.Matches))
	for _, match := range p.Matches {
		pairs = append(pairs, match.Path+":"+strconv.Itoa(match.Line)+":"+match.Text)
	}
	return pairs
}

func TestSearchFiles(t *testing.T) {
	h := newHarness(t, nil)
	h.write(t, "a.txt", "alpha\nbeta\n")
	h.write(t, "sub/b.go", "package b\n// beta\n")
	h.write(t, "binary.bin", "beta\x00\n")
	h.write(t, "invalid-utf8.txt", string([]byte{0xff, 0xfe, 'b', 'e', 't', 'a'}))
	h.write(t, "protected.txt", "beta secret")
	h.write(t, ".git/c.go", "beta git\n")

	payload := decode[searchPayload](t, h.call(t, "search_files", map[string]any{"pattern": "beta"}))
	if payload.Pattern != "beta" || payload.Path != "." || payload.Truncated {
		t.Fatalf("payload = %+v", payload)
	}
	want := []string{"a.txt:2:beta", "sub/b.go:2:// beta"}
	if strings.Join(payload.matchPairs(), "|") != strings.Join(want, "|") {
		t.Fatalf("matches = %v, want %v", payload.matchPairs(), want)
	}

	payload = decode[searchPayload](t, h.call(t, "search_files", map[string]any{
		"pattern": "beta", "path": "sub", "glob": "*.go",
	}))
	if payload.Path != "sub" || len(payload.Matches) != 1 || payload.Matches[0].Path != "sub/b.go" {
		t.Fatalf("subtree payload = %+v", payload)
	}

	payload = decode[searchPayload](t, h.call(t, "search_files", map[string]any{
		"pattern": "beta", "max_results": 1,
	}))
	if !payload.Truncated || len(payload.Matches) != 1 {
		t.Fatalf("limited payload = %+v", payload)
	}

	requireCode(t, h.call(t, "search_files", map[string]any{"pattern": "["}), "INVALID_ARGUMENTS")
	requireCode(t, h.call(t, "search_files", map[string]any{"pattern": "beta", "path": ".."}), string(file.CodeSecurityViolation))
	requireCode(t, h.call(t, "search_files", map[string]any{"pattern": "beta", "path": "protected.txt"}), string(file.CodeSecurityViolation))
	requireCode(t, h.call(t, "search_files", map[string]any{"pattern": "beta", "path": "missing"}), string(file.CodeFileNotFound))
	requireCode(t, h.call(t, "search_files", `{"pattern":"beta","max_results":0}`), "INVALID_ARGUMENTS")
}

func TestSearchFilesDoesNotFollowSymlinks(t *testing.T) {
	h := newHarness(t, nil)
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "outside.txt")
	if err := os.WriteFile(outsideFile, []byte("beta outside"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	symlinkOrSkip(t, outsideFile, filepath.Join(h.workspace, "link.txt"))

	payload := decode[searchPayload](t, h.call(t, "search_files", map[string]any{"pattern": "beta"}))
	if len(payload.Matches) != 0 {
		t.Fatalf("symlink was followed: %+v", payload.Matches)
	}
}
