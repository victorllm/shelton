package security

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"shelton/internal/model"
)

func newGuardAt(t *testing.T, root string, protected []string) *PathGuard {
	t.Helper()
	guard, err := NewPathGuard(root, protected)
	if err != nil {
		t.Fatalf("NewPathGuard: %v", err)
	}
	return guard
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func requireSentinel(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("error = %v, want %v", err, target)
	}
}

func requireSecurityCode(t *testing.T, err error, code model.ErrorCode) {
	t.Helper()
	if !model.IsCode(err, code) {
		t.Fatalf("error = %v, want code %s", err, code)
	}
}

func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symbolic links are unavailable: %v", err)
	}
}

func TestResolveAllowsPathsInsideRoot(t *testing.T) {
	root := t.TempDir()
	guard := newGuardAt(t, root, []string{})
	writeFile(t, filepath.Join(root, "file.txt"), "inside")
	subdir := filepath.Join(root, "sub")
	if err := os.Mkdir(subdir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	writeFile(t, filepath.Join(subdir, "nested.txt"), "nested")
	symlinkOrSkip(t, filepath.Join(root, "file.txt"), filepath.Join(root, "link.txt"))
	symlinkOrSkip(t, subdir, filepath.Join(root, "sub-link"))

	canonicalRoot := guard.Root()
	resolvedFile := filepath.Join(canonicalRoot, "file.txt")
	tests := []struct {
		name string
		path string
		mode PathMode
		want string
	}{
		{name: "relative file", path: "file.txt", mode: ReadPath, want: resolvedFile},
		{name: "absolute file", path: filepath.Join(root, "file.txt"), mode: ReadPath, want: resolvedFile},
		{name: "nested file", path: filepath.Join("sub", "nested.txt"), mode: ReadPath, want: filepath.Join(canonicalRoot, "sub", "nested.txt")},
		{name: "root directory", path: ".", mode: DirPath, want: canonicalRoot},
		{name: "symlink inside root", path: "link.txt", mode: ReadPath, want: resolvedFile},
		{name: "new file", path: "new.txt", mode: WritePath, want: filepath.Join(canonicalRoot, "new.txt")},
		{name: "new file through symlink", path: "sub-link/new.txt", mode: WritePath, want: filepath.Join(canonicalRoot, "sub", "new.txt")},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			got, err := guard.Resolve(testCase.path, testCase.mode)
			if err != nil {
				t.Fatalf("Resolve(%q): %v", testCase.path, err)
			}
			if got != testCase.want {
				t.Fatalf("Resolve(%q) = %q, want %q", testCase.path, got, testCase.want)
			}
		})
	}
}

func TestResolveRejectsEscapes(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "root")
	outside := filepath.Join(parent, "outside")
	outsideDir := filepath.Join(outside, "dir")
	for _, directory := range []string{root, outside, outsideDir} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", directory, err)
		}
	}
	writeFile(t, filepath.Join(root, "inside.txt"), "inside")
	writeFile(t, filepath.Join(outside, "secret.txt"), "secret")
	writeFile(t, filepath.Join(outsideDir, "nested.txt"), "nested")
	guard := newGuardAt(t, root, []string{})

	symlinkOrSkip(t, filepath.Join(outside, "secret.txt"), filepath.Join(root, "link-file"))
	symlinkOrSkip(t, outsideDir, filepath.Join(root, "link-dir"))
	symlinkOrSkip(t, filepath.Join(outside, "missing.txt"), filepath.Join(root, "dangling"))
	symlinkOrSkip(t, filepath.Join(outside, "missing-dir"), filepath.Join(root, "dangling-dir"))

	cases := []struct {
		name string
		path string
		mode PathMode
		want error
	}{
		{name: "relative parent escape", path: filepath.Join("..", "outside", "secret.txt"), mode: ReadPath, want: ErrPathEscape},
		{name: "missing relative parent escape", path: filepath.Join("..", "outside", "missing-read.txt"), mode: ReadPath, want: ErrPathEscape},
		{name: "missing absolute outside", path: filepath.Join(outside, "missing-read.txt"), mode: ReadPath, want: ErrPathEscape},
		{name: "missing write parent escape", path: filepath.Join("..", "outside", "missing-write.txt"), mode: WritePath, want: ErrPathEscape},
		{name: "absolute outside", path: filepath.Join(outside, "secret.txt"), mode: ReadPath, want: ErrPathEscape},
		{name: "symlink file escape", path: "link-file", mode: ReadPath, want: ErrPathEscape},
		{name: "symlink directory escape", path: filepath.Join("link-dir", "nested.txt"), mode: ReadPath, want: ErrPathEscape},
		{name: "missing file through symlink directory", path: filepath.Join("link-dir", "missing.txt"), mode: ReadPath, want: ErrPathEscape},
		{name: "write through symlink directory", path: filepath.Join("link-dir", "new.txt"), mode: WritePath, want: ErrPathEscape},
		{name: "write missing parent through symlink directory", path: filepath.Join("link-dir", "missing", "new.txt"), mode: WritePath, want: ErrPathEscape},
		{name: "write parent escape", path: filepath.Join("..", "outside", "new.txt"), mode: WritePath, want: ErrPathEscape},
		{name: "read dangling symlink", path: "dangling", mode: ReadPath, want: ErrDanglingSymlink},
		{name: "write dangling symlink", path: "dangling", mode: WritePath, want: ErrDanglingSymlink},
		{name: "read through dangling symlink directory", path: filepath.Join("dangling-dir", "file.txt"), mode: ReadPath, want: ErrDanglingSymlink},
		{name: "write through dangling symlink directory", path: filepath.Join("dangling-dir", "file.txt"), mode: WritePath, want: ErrDanglingSymlink},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := guard.Resolve(testCase.path, testCase.mode)
			requireSentinel(t, err, testCase.want)
			requireSecurityCode(t, err, model.CodeSecurity)
		})
	}
}

func TestResolveRejectsProtectedPaths(t *testing.T) {
	root := t.TempDir()
	privateDir := filepath.Join(root, "private")
	if err := os.Mkdir(privateDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	writeFile(t, filepath.Join(root, "private.txt"), "secret")
	writeFile(t, filepath.Join(privateDir, "nested.txt"), "secret")
	symlinkOrSkip(t, filepath.Join(root, "private.txt"), filepath.Join(root, "link-private"))
	guard := newGuardAt(t, root, []string{"private.txt", "private"})

	for _, testCase := range []struct {
		name string
		path string
		mode PathMode
	}{
		{name: "protected file read", path: "private.txt", mode: ReadPath},
		{name: "protected file write", path: "private.txt", mode: WritePath},
		{name: "protected directory file", path: filepath.Join("private", "nested.txt"), mode: ReadPath},
		{name: "protected directory new file", path: filepath.Join("private", "new.txt"), mode: WritePath},
		{name: "missing protected directory file", path: filepath.Join("private", "missing.txt"), mode: ReadPath},
		{name: "protected directory missing parent", path: filepath.Join("private", "missing", "new.txt"), mode: WritePath},
		{name: "symlink to protected file", path: "link-private", mode: ReadPath},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := guard.Resolve(testCase.path, testCase.mode)
			requireSentinel(t, err, ErrProtectedPath)
			requireSecurityCode(t, err, model.CodeSecurity)
		})
	}
}

func TestResolveRejectsNonRegularPaths(t *testing.T) {
	root := t.TempDir()
	filePath := filepath.Join(root, "file.txt")
	writeFile(t, filePath, "data")
	guard := newGuardAt(t, root, []string{})

	if _, err := guard.Resolve("file.txt", DirPath); !errors.Is(err, ErrNotDirectory) {
		t.Fatalf("DirPath(file) error = %v, want ErrNotDirectory", err)
	}
	if _, err := guard.Resolve(".", ReadPath); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("ReadPath(dir) error = %v, want ErrNotRegular", err)
	}
	directoryTarget := filepath.Join(root, "directory")
	if err := os.Mkdir(directoryTarget, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if _, err := guard.Resolve("directory", WritePath); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("WritePath(dir) error = %v, want ErrNotRegular", err)
	}
}

func TestResolveWriteRequiresParent(t *testing.T) {
	root := t.TempDir()
	guard := newGuardAt(t, root, []string{})
	_, err := guard.Resolve(filepath.Join("missing", "file.txt"), WritePath)
	requireSentinel(t, err, ErrParentNotFound)
	if !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("error = %v, want not found", err)
	}
}

func TestResolveRejectsEmptyAndNULPaths(t *testing.T) {
	root := t.TempDir()
	guard := newGuardAt(t, root, []string{})
	if _, err := guard.Resolve("", ReadPath); !errors.Is(err, ErrEmptyPath) || !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("empty path error = %v", err)
	}
	if _, err := guard.Resolve("file\x00name", ReadPath); !errors.Is(err, ErrInvalidPath) || !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("NUL path error = %v", err)
	}
}

func TestProtectedUsesWorkspaceRelativePaths(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "private"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Mkdir(filepath.Join(root, "public"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	guard := newGuardAt(t, root, []string{"private"})
	cases := map[string]bool{
		"private":                           true,
		"private/file.txt":                  true,
		filepath.Join(root, "private"):      true,
		filepath.Join(root, "private", "x"): true,
		"public":                            false,
		filepath.Join(root, "private", "..", "public"): false,
		"": false,
	}
	for path, want := range cases {
		if got := guard.Protected(path); got != want {
			t.Errorf("Protected(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestNewPathGuardValidatesRoot(t *testing.T) {
	if _, err := NewPathGuard("", []string{}); err == nil {
		t.Fatal("NewPathGuard(empty) = nil error")
	}
	if _, err := NewPathGuard(filepath.Join(t.TempDir(), "missing"), []string{}); err == nil {
		t.Fatal("NewPathGuard(missing) = nil error")
	}
	rootFile := filepath.Join(t.TempDir(), "file")
	writeFile(t, rootFile, "data")
	if _, err := NewPathGuard(rootFile, []string{}); err == nil {
		t.Fatal("NewPathGuard(file) = nil error")
	}
}

func TestDefaultProtectedPaths(t *testing.T) {
	home := t.TempDir()
	sheltonHome := filepath.Join(home, "custom-shelton")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SHELTON_HOME", sheltonHome)

	protected := DefaultProtectedPaths()
	required := map[string]bool{
		filepath.Join(home, ".shelton"): false,
		filepath.Join(home, ".ssh"):     false,
		sheltonHome:                     false,
	}
	if runtime.GOOS != "windows" {
		required["/etc"] = false
	}
	for _, entry := range protected {
		if _, ok := required[entry]; ok {
			required[entry] = true
		}
	}
	for entry, found := range required {
		if !found {
			t.Errorf("DefaultProtectedPaths() = %v, missing %q", protected, entry)
		}
	}
}

func TestHomeExpansion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	for raw, want := range map[string]string{
		"~":                     home,
		"~/.ssh":                filepath.Join(home, ".ssh"),
		filepath.Join("~", "x"): filepath.Join(home, "x"),
	} {
		got, err := expandHome(raw)
		if err != nil {
			t.Fatalf("expandHome(%q): %v", raw, err)
		}
		if got != want {
			t.Errorf("expandHome(%q) = %q, want %q", raw, got, want)
		}
	}
	if _, err := expandHome("~someone/.ssh"); err == nil {
		t.Error("expandHome(~someone) = nil error")
	}
}

func TestNilPathGuard(t *testing.T) {
	var guard *PathGuard
	if guard.Root() != "" {
		t.Errorf("nil Root() = %q", guard.Root())
	}
	if guard.Protected("file.txt") {
		t.Error("nil Protected() = true")
	}
	if _, err := guard.Resolve("file.txt", ReadPath); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("nil Resolve() error = %v", err)
	}
}

func TestResolveRejectsUnknownMode(t *testing.T) {
	guard := newGuardAt(t, t.TempDir(), []string{})
	_, err := guard.Resolve("file.txt", PathMode(99))
	requireSentinel(t, err, ErrInvalidPath)
	requireSecurityCode(t, err, model.CodeInvalidInput)
}

func TestResolveProtectedPathVariants(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	outside := t.TempDir()
	danglingLink := filepath.Join(root, "protected-link")
	symlinkOrSkip(t, filepath.Join(outside, "target"), danglingLink)

	guard := newGuardAt(t, root, []string{
		"missing/secret",
		"~/.ssh",
		danglingLink,
	})
	cases := map[string]bool{
		filepath.Join(root, "missing", "secret", "file.txt"): true,
		filepath.Join(home, ".ssh", "id_ed25519"):            true,
		filepath.Join(outside, "target", "file.txt"):         true,
		filepath.Join(root, "missing", "public", "file.txt"): false,
	}
	for path, want := range cases {
		if got := guard.Protected(path); got != want {
			t.Errorf("Protected(%q) = %v, want %v", path, got, want)
		}
	}
	if _, err := NewPathGuard(root, []string{"~someone/.ssh"}); err == nil {
		t.Error("NewPathGuard(~someone) = nil error")
	}
}

func TestNewPathGuardResolvesRootSymlink(t *testing.T) {
	parent := t.TempDir()
	target := filepath.Join(parent, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	link := filepath.Join(parent, "link")
	symlinkOrSkip(t, target, link)
	guard := newGuardAt(t, link, []string{})
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	if guard.Root() != resolved {
		t.Fatalf("Root() = %q, want %q", guard.Root(), resolved)
	}
}
