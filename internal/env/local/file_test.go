package local

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"shelton/internal/env"
	"shelton/internal/model"
	"shelton/internal/security"
)

func newFileLocal(t *testing.T, options Options) *Local {
	t.Helper()
	if options.WorkspaceRoot == "" {
		options.WorkspaceRoot = t.TempDir()
	}
	if options.ProtectedPaths == nil {
		options.ProtectedPaths = []string{}
	}
	environment, err := New(options)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() {
		if err := environment.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return environment
}

func writeTestFile(t *testing.T, root, relative, content string) string {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", relative, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", relative, err)
	}
	return path
}

func TestReadFileOffsetAndLimit(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, "notes.txt", "one\ntwo\nthree\n")
	environment := newFileLocal(t, Options{WorkspaceRoot: root})
	ctx := context.Background()

	data, err := environment.ReadFile(ctx, "notes.txt", 0, 0)
	if err != nil {
		t.Fatalf("ReadFile(all): %v", err)
	}
	if string(data) != "one\ntwo\nthree\n" {
		t.Fatalf("content = %q", data)
	}
	data, err = environment.ReadFile(ctx, "notes.txt", 4, 3)
	if err != nil {
		t.Fatalf("ReadFile(slice): %v", err)
	}
	if string(data) != "two" {
		t.Fatalf("slice = %q, want two", data)
	}
	data, err = environment.ReadFile(ctx, "notes.txt", 100, 10)
	if err != nil {
		t.Fatalf("ReadFile(past end): %v", err)
	}
	if len(data) != 0 {
		t.Fatalf("past-end data = %q, want empty", data)
	}
}

func TestReadFileBoundsAndRejects(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, "notes.txt", "0123456789")
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	symlink := filepath.Join(root, "link.txt")
	if err := os.Symlink(outsideFile, symlink); err != nil {
		t.Logf("skipping symlink assertions: %v", err)
	}
	environment := newFileLocal(t, Options{
		WorkspaceRoot:  root,
		ProtectedPaths: []string{"protected.txt"},
		MaxFileBytes:   8,
	})
	writeTestFile(t, root, "protected.txt", "secret")
	ctx := context.Background()

	_, err := environment.ReadFile(ctx, "notes.txt", 0, 0)
	if !errors.Is(err, env.ErrFileTooLarge) || !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("oversized read error = %v", err)
	}
	if _, err := environment.ReadFile(ctx, "notes.txt", -1, 0); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("negative offset error = %v", err)
	}
	if _, err := environment.ReadFile(ctx, "notes.txt", 0, -1); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("negative limit error = %v", err)
	}
	if _, err := environment.ReadFile(ctx, "missing.txt", 0, 0); !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("missing read error = %v", err)
	}
	if _, err := environment.ReadFile(ctx, ".", 0, 0); !errors.Is(err, security.ErrNotRegular) {
		t.Fatalf("directory read error = %v", err)
	}
	if _, err := environment.ReadFile(ctx, "protected.txt", 0, 0); !errors.Is(err, security.ErrProtectedPath) {
		t.Fatalf("protected read error = %v", err)
	}
	if symlinkAvailable(symlink) {
		if _, err := environment.ReadFile(ctx, "link.txt", 0, 0); !errors.Is(err, security.ErrPathEscape) {
			t.Fatalf("symlink read error = %v", err)
		}
	}
	if _, err := environment.ReadFile(nil, "notes.txt", 0, 0); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("nil context error = %v", err)
	}
}

func symlinkAvailable(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func TestStatAndGlob(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, "a.txt", "alpha")
	writeTestFile(t, root, "sub/b.txt", "beta")
	writeTestFile(t, root, "sub/c.go", "package c")
	writeTestFile(t, root, ".git/hidden.txt", "hidden")
	writeTestFile(t, root, "secret.txt", "secret")
	outsideDir := t.TempDir()
	writeTestFile(t, outsideDir, "outside.txt", "outside")
	symlinkOrSkip(t, filepath.Join(outsideDir, "outside.txt"), filepath.Join(root, "link.txt"))
	environment := newFileLocal(t, Options{
		WorkspaceRoot:  root,
		ProtectedPaths: []string{"secret.txt"},
	})
	ctx := context.Background()

	info, err := environment.Stat(ctx, "a.txt")
	if err != nil {
		t.Fatalf("Stat(file): %v", err)
	}
	if info.Size != 5 || info.IsDir || !info.Mode.IsRegular() {
		t.Fatalf("file info = %+v", info)
	}
	dirInfo, err := environment.Stat(ctx, "sub")
	if err != nil {
		t.Fatalf("Stat(dir): %v", err)
	}
	if !dirInfo.IsDir {
		t.Fatalf("directory info = %+v", dirInfo)
	}
	if _, err := environment.Stat(ctx, "missing"); !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("Stat(missing) error = %v", err)
	}
	if _, err := environment.Stat(ctx, "secret.txt"); !errors.Is(err, security.ErrProtectedPath) {
		t.Fatalf("Stat(protected) error = %v", err)
	}

	globbed, err := environment.Glob(ctx, "*.txt")
	if err != nil {
		t.Fatalf("Glob: %v", err)
	}
	want := []string{".git/hidden.txt", "a.txt", "sub/b.txt"}
	if strings.Join(globbed, ",") != strings.Join(want, ",") {
		t.Fatalf("Glob(*.txt) = %v, want %v", globbed, want)
	}
	globbed, err = environment.Glob(ctx, "sub/*.go")
	if err != nil {
		t.Fatalf("Glob(sub): %v", err)
	}
	if len(globbed) != 1 || globbed[0] != "sub/c.go" {
		t.Fatalf("Glob(sub/*.go) = %v", globbed)
	}
	globbed, err = environment.Glob(ctx, "./*.txt")
	if err != nil {
		t.Fatalf("Glob(dot): %v", err)
	}
	if strings.Join(globbed, ",") != strings.Join(want, ",") {
		t.Fatalf("Glob(./*.txt) = %v, want %v", globbed, want)
	}
	for _, pattern := range []string{"", "../*.txt", filepath.Join(root, "*.txt")} {
		if _, err := environment.Glob(ctx, pattern); !model.IsCode(err, model.CodeInvalidInput) {
			t.Fatalf("Glob(%q) error = %v, want invalid input", pattern, err)
		}
	}
	if _, err := environment.Glob(nil, "*.txt"); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("Glob(nil) error = %v", err)
	}

	protectedRoot := t.TempDir()
	writeTestFile(t, protectedRoot, "file.txt", "data")
	guarded := newFileLocal(t, Options{WorkspaceRoot: protectedRoot, ProtectedPaths: []string{protectedRoot}})
	if _, err := guarded.Glob(ctx, "*.txt"); !errors.Is(err, security.ErrProtectedPath) {
		t.Fatalf("Glob(protected root) error = %v", err)
	}
}

func TestWriteFileAtomicAndPreservesMode(t *testing.T) {
	root := t.TempDir()
	environment := newFileLocal(t, Options{WorkspaceRoot: root})
	ctx := context.Background()
	target := "new.txt"

	if err := environment.WriteFile(ctx, target, []byte("hello"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(root, target))
	if err != nil || string(data) != "hello" {
		t.Fatalf("content = %q, err = %v", data, err)
	}
	info, err := os.Stat(filepath.Join(root, target))
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 0600", info.Mode().Perm())
	}

	if err := environment.WriteFile(ctx, target, []byte("replaced"), 0o600); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	data, err = os.ReadFile(filepath.Join(root, target))
	if err != nil || string(data) != "replaced" {
		t.Fatalf("overwritten content = %q, err = %v", data, err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		infoAfter, statErr := os.Stat(filepath.Join(root, target))
		if statErr != nil {
			t.Fatalf("stat after overwrite: %v", statErr)
		}
		if infoAfter.Mode().Perm() != 0o600 {
			t.Fatalf("mode after overwrite = %o, want 0600", infoAfter.Mode().Perm())
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != target {
		t.Fatalf("temporary files were left behind: %v", entries)
	}

	if err := environment.WriteFile(ctx, "default.txt", []byte("x"), 0); err != nil {
		t.Fatalf("WriteFile(default mode): %v", err)
	}
	if runtime.GOOS != "windows" {
		defaultInfo, statErr := os.Stat(filepath.Join(root, "default.txt"))
		if statErr != nil {
			t.Fatalf("stat default: %v", statErr)
		}
		if defaultInfo.Mode().Perm() != 0o644 {
			t.Fatalf("default mode = %o, want 0644", defaultInfo.Mode().Perm())
		}
	}
}

func TestWriteFileRejectsUnsafeTargets(t *testing.T) {
	root := t.TempDir()
	environment := newFileLocal(t, Options{
		WorkspaceRoot:  root,
		ProtectedPaths: []string{"protected.txt"},
	})
	ctx := context.Background()
	writeTestFile(t, root, "protected.txt", "secret")
	writeTestFile(t, root, "exists.txt", "old")
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "outside.txt")
	if err := os.WriteFile(outsideFile, []byte("outside"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	symlinkOrSkip(t, outsideFile, filepath.Join(root, "link.txt"))
	dangling := filepath.Join(root, "dangling.txt")
	symlinkOrSkip(t, filepath.Join(outside, "missing.txt"), dangling)

	cases := []struct {
		name string
		path string
		want error
	}{
		{name: "parent missing", path: filepath.Join("missing", "file.txt"), want: security.ErrParentNotFound},
		{name: "relative escape", path: filepath.Join("..", "outside.txt"), want: security.ErrPathEscape},
		{name: "symlink escape", path: "link.txt", want: security.ErrPathEscape},
		{name: "dangling symlink", path: "dangling.txt", want: security.ErrDanglingSymlink},
		{name: "protected", path: "protected.txt", want: security.ErrProtectedPath},
		{name: "directory", path: "nested", want: security.ErrNotRegular},
	}
	if err := os.Mkdir(filepath.Join(root, "nested"), 0o755); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			err := environment.WriteFile(ctx, testCase.path, []byte("new"), 0o600)
			if !errors.Is(err, testCase.want) {
				t.Fatalf("error = %v, want %v", err, testCase.want)
			}
		})
	}

	ctxCanceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := environment.WriteFile(ctxCanceled, "canceled.txt", []byte("x"), 0o600); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled write error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "canceled.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("canceled write created a file: %v", err)
	}
	if err := environment.WriteFile(nil, "nil.txt", []byte("x"), 0o600); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("nil context error = %v", err)
	}
}

func TestWriteFileIsAtomicForReaders(t *testing.T) {
	root := t.TempDir()
	environment := newFileLocal(t, Options{WorkspaceRoot: root})
	ctx := context.Background()
	path := filepath.Join(root, "data.txt")
	first := strings.Repeat("A", 32<<10)
	second := strings.Repeat("B", 32<<10)
	if err := environment.WriteFile(ctx, "data.txt", []byte(first), 0o644); err != nil {
		t.Fatalf("initial write: %v", err)
	}

	stop := make(chan struct{})
	failures := make(chan error, 1)
	var readers sync.WaitGroup
	readers.Add(1)
	go func() {
		defer readers.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			data, err := os.ReadFile(path)
			if err != nil {
				select {
				case failures <- fmt.Errorf("reader: %w", err):
				default:
				}
				return
			}
			if string(data) != first && string(data) != second {
				select {
				case failures <- fmt.Errorf("reader observed partial content of %d bytes", len(data)):
				default:
				}
				return
			}
		}
	}()

	for index := 0; index < 50; index++ {
		content := first
		if index%2 == 1 {
			content = second
		}
		if err := environment.WriteFile(ctx, "data.txt", []byte(content), 0o644); err != nil {
			close(stop)
			readers.Wait()
			t.Fatalf("write %d: %v", index, err)
		}
	}
	close(stop)
	readers.Wait()
	select {
	case err := <-failures:
		t.Fatal(err)
	default:
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("final read: %v", err)
	}
	if string(data) != second {
		t.Fatalf("final content is not a complete write: %d bytes", len(data))
	}
}

func TestGrepSearchesTextFiles(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, "a.txt", "alpha\nbeta\nALPHA\n")
	writeTestFile(t, root, "sub/b.txt", "beta\n")
	writeTestFile(t, root, "binary.bin", "beta\x00\n")
	writeTestFile(t, root, "secret.txt", "beta secret\n")
	writeTestFile(t, root, "large.txt", strings.Repeat("x", 100)+"\nbeta\n")
	writeTestFile(t, root, ".git/c.txt", "beta git\n")
	outsideDir := t.TempDir()
	writeTestFile(t, outsideDir, "outside.txt", "beta outside\n")
	symlinkOrSkip(t, filepath.Join(outsideDir, "outside.txt"), filepath.Join(root, "link.txt"))
	environment := newFileLocal(t, Options{
		WorkspaceRoot:  root,
		ProtectedPaths: []string{"secret.txt"},
	})
	ctx := context.Background()
	options := env.GrepOptions{
		MaxResults:   10,
		MaxFileBytes: 64,
		ExcludeDirs:  []string{".git"},
	}

	matches, err := environment.Grep(ctx, "beta", ".", options)
	if err != nil {
		t.Fatalf("Grep: %v", err)
	}
	if len(matches) != 2 {
		t.Fatalf("matches = %+v, want 2", matches)
	}
	if matches[0].Path != "a.txt" || matches[0].Line != 2 || matches[0].Text != "beta" {
		t.Fatalf("first match = %+v", matches[0])
	}
	if matches[1].Path != "sub/b.txt" || matches[1].Line != 1 {
		t.Fatalf("second match = %+v", matches[1])
	}

	limited, err := environment.Grep(ctx, "beta", ".", env.GrepOptions{
		MaxResults:   1,
		MaxFileBytes: 64,
		ExcludeDirs:  []string{".git"},
	})
	if err != nil {
		t.Fatalf("Grep limited: %v", err)
	}
	if len(limited) != 1 || limited[0].Path != "a.txt" {
		t.Fatalf("limited matches = %+v", limited)
	}

	globbed, err := environment.Grep(ctx, "beta", ".", env.GrepOptions{
		Glob:         "sub/*.txt",
		MaxResults:   10,
		MaxFileBytes: 64,
	})
	if err != nil {
		t.Fatalf("Grep glob: %v", err)
	}
	if len(globbed) != 1 || globbed[0].Path != "sub/b.txt" {
		t.Fatalf("glob matches = %+v", globbed)
	}

	if _, err := environment.Grep(ctx, "[", ".", options); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("invalid regex error = %v", err)
	}
	if _, err := environment.Grep(ctx, "beta", "a.txt", options); !errors.Is(err, security.ErrNotDirectory) {
		t.Fatalf("file search root error = %v", err)
	}
	if _, err := environment.Grep(ctx, "beta", "secret.txt", options); !errors.Is(err, security.ErrProtectedPath) {
		t.Fatalf("protected search error = %v", err)
	}
	if _, err := environment.Grep(ctx, "beta", "..", options); !errors.Is(err, security.ErrPathEscape) {
		t.Fatalf("escape search error = %v", err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := environment.Grep(canceled, "beta", ".", options); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled search error = %v", err)
	}
	if _, err := environment.Grep(nil, "beta", ".", options); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("nil context error = %v", err)
	}
}

func TestGrepTruncatesMatchText(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, "long.txt", strings.Repeat("z", 600)+"beta\n")
	environment := newFileLocal(t, Options{WorkspaceRoot: root})
	matches, err := environment.Grep(context.Background(), "beta", ".", env.GrepOptions{MaxFileBytes: 1 << 10})
	if err != nil {
		t.Fatalf("Grep: %v", err)
	}
	if len(matches) != 1 {
		t.Fatalf("matches = %+v", matches)
	}
	if runeCount(matches[0].Text) != maxMatchTextRunes {
		t.Fatalf("text length = %d runes, want %d", runeCount(matches[0].Text), maxMatchTextRunes)
	}
}

func runeCount(value string) int {
	return len([]rune(value))
}

func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symbolic links are unavailable: %v", err)
	}
}
