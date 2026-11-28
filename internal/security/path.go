// Package security contains the safety checks shared by tools: path
// containment, protected paths, and (in later milestones) injection scanning,
// SSRF protections and secret redaction.
package security

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"shelton/internal/model"
)

const pathComponent = "security.path"

var (
	// ErrEmptyPath means the caller supplied no path.
	ErrEmptyPath = errors.New("path is empty")
	// ErrInvalidPath means the path cannot be interpreted safely.
	ErrInvalidPath = errors.New("path is invalid")
	// ErrPathEscape means the resolved path is outside the workspace root.
	ErrPathEscape = errors.New("path escapes the workspace root")
	// ErrProtectedPath means the resolved path is on the protected list.
	ErrProtectedPath = errors.New("path is protected")
	// ErrNotRegular means the path is not a regular file when one is required.
	ErrNotRegular = errors.New("path is not a regular file")
	// ErrNotDirectory means a directory was required.
	ErrNotDirectory = errors.New("path is not a directory")
	// ErrParentNotFound means a write target's parent directory is missing.
	ErrParentNotFound = errors.New("parent directory does not exist")
	// ErrDanglingSymlink means the path names a symbolic link whose target
	// does not exist.
	ErrDanglingSymlink = errors.New("path is a dangling symbolic link")
)

// PathMode selects the safety checks applied while resolving a path.
type PathMode int

const (
	// ReadPath requires an existing regular file inside the workspace root.
	ReadPath PathMode = iota
	// WritePath allows a missing final component, but requires an existing
	// directory parent inside the workspace root.
	WritePath
	// DirPath requires an existing directory inside the workspace root.
	DirPath
	// StatPath requires an existing path of any type. It is used for metadata
	// queries; callers that read contents still use ReadPath or DirPath.
	StatPath
)

// PathGuard resolves tool-supplied paths against a workspace root and rejects
// paths that escape the root or touch protected locations.
//
// Relative paths resolve against the workspace root. Every symlink component
// is resolved before the containment check, so a link inside the workspace
// cannot be used to read or write outside it. A nil protected slice selects
// DefaultProtectedPaths; an empty slice disables protected paths.
type PathGuard struct {
	root      string
	protected []string
}

// NewPathGuard creates a guard rooted at root. The root must exist and be a
// directory; its symbolic links are resolved so containment compares canonical
// paths.
func NewPathGuard(root string, protected []string) (*PathGuard, error) {
	if strings.TrimSpace(root) == "" {
		return nil, model.NewError(model.CodeInvalidInput, pathComponent, "workspace root is empty")
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, model.WrapErrorf(model.CodeInvalidInput, pathComponent, err, "resolve workspace root %q", root)
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, model.WrapErrorf(model.CodeInvalidInput, pathComponent, err, "resolve workspace root %q", root)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return nil, model.WrapErrorf(model.CodeInvalidInput, pathComponent, err, "stat workspace root %q", root)
	}
	if !info.IsDir() {
		return nil, model.NewError(model.CodeInvalidInput, pathComponent,
			fmt.Sprintf("workspace root %q is not a directory", root))
	}

	if protected == nil {
		protected = DefaultProtectedPaths()
	}
	entries := make([]string, 0, len(protected))
	seen := make(map[string]bool, len(protected))
	for _, raw := range protected {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		entry, err := resolveProtected(resolved, raw)
		if err != nil {
			return nil, err
		}
		entry = filepath.Clean(entry)
		if seen[entry] {
			continue
		}
		seen[entry] = true
		entries = append(entries, entry)
	}
	return &PathGuard{root: filepath.Clean(resolved), protected: entries}, nil
}

// DefaultProtectedPaths returns locations file tools must never read or write.
// It covers Shelton's own home (configuration, state and memory), SSH material
// and the system configuration tree. Relative entries configured by the caller
// are interpreted against the workspace root instead.
func DefaultProtectedPaths() []string {
	var paths []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		paths = append(paths, filepath.Join(home, ".shelton"))
		paths = append(paths, filepath.Join(home, ".ssh"))
	}
	if home := strings.TrimSpace(os.Getenv("SHELTON_HOME")); home != "" {
		paths = append(paths, home)
	}
	if runtime.GOOS != "windows" {
		paths = append(paths, "/etc")
	}
	return paths
}

// Root returns the canonical workspace root.
func (g *PathGuard) Root() string {
	if g == nil {
		return ""
	}
	return g.root
}

// Resolve validates path for the requested mode and returns its canonical
// absolute form.
func (g *PathGuard) Resolve(path string, mode PathMode) (string, error) {
	if g == nil {
		return "", model.NewError(model.CodeInvalidInput, pathComponent, "path guard is nil")
	}
	if path == "" {
		return "", model.WrapErrorf(model.CodeInvalidInput, pathComponent, ErrEmptyPath, "path is empty")
	}
	if strings.ContainsRune(path, 0) {
		return "", model.WrapErrorf(model.CodeInvalidInput, pathComponent, ErrInvalidPath, "path contains a NUL byte")
	}

	candidate := path
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(g.root, candidate)
	}
	candidate = filepath.Clean(candidate)

	switch mode {
	case ReadPath, DirPath, StatPath:
		return g.resolveExisting(candidate, path, mode)
	case WritePath:
		return g.resolveWrite(candidate, path)
	default:
		return "", model.WrapErrorf(model.CodeInvalidInput, pathComponent, ErrInvalidPath,
			"unsupported path mode %d", mode)
	}
}

// Protected reports whether path is inside a protected location. It is used by
// directory walks to prune protected subtrees. Symbolic links should be skipped
// by callers; Resolve performs the authoritative check on their targets.
func (g *PathGuard) Protected(path string) bool {
	if g == nil || path == "" || strings.ContainsRune(path, 0) {
		return false
	}
	candidate := path
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(g.root, candidate)
	}
	return g.isProtected(filepath.Clean(candidate))
}

func (g *PathGuard) resolveExisting(candidate, display string, mode PathMode) (string, error) {
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			// Canonicalize the nearest existing ancestor before reporting
			// not-found. This keeps a missing path outside the root (including
			// one reached through an enclosing symlink) indistinguishable from
			// an existing path: both fail the containment check first.
			missing, missingErr := resolveMissing(candidate)
			if missingErr != nil {
				return "", missingErr
			}
			if !g.within(missing) {
				return "", model.WrapErrorf(model.CodeSecurity, pathComponent, ErrPathEscape,
					"path %q escapes the workspace root", display)
			}
			if g.isProtected(missing) {
				return "", model.WrapErrorf(model.CodeSecurity, pathComponent, ErrProtectedPath,
					"path %q is protected", display)
			}
			return "", model.WrapErrorf(model.CodeNotFound, pathComponent, err, "path %q does not exist", display)
		}
		return "", model.WrapErrorf(model.CodeTool, pathComponent, err, "resolve path %q", display)
	}
	if !g.within(resolved) {
		return "", model.WrapErrorf(model.CodeSecurity, pathComponent, ErrPathEscape,
			"path %q escapes the workspace root", display)
	}
	if g.isProtected(resolved) {
		return "", model.WrapErrorf(model.CodeSecurity, pathComponent, ErrProtectedPath,
			"path %q is protected", display)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", model.WrapErrorf(model.CodeNotFound, pathComponent, err, "path %q does not exist", display)
		}
		return "", model.WrapErrorf(model.CodeTool, pathComponent, err, "stat path %q", display)
	}
	switch mode {
	case ReadPath:
		if !info.Mode().IsRegular() {
			return "", model.WrapErrorf(model.CodeSecurity, pathComponent, ErrNotRegular,
				"path %q is not a regular file", display)
		}
	case DirPath:
		if !info.IsDir() {
			return "", model.WrapErrorf(model.CodeSecurity, pathComponent, ErrNotDirectory,
				"path %q is not a directory", display)
		}
	}
	return resolved, nil
}

func (g *PathGuard) resolveWrite(candidate, display string) (string, error) {
	resolved, err := filepath.EvalSymlinks(candidate)
	if err == nil {
		if !g.within(resolved) {
			return "", model.WrapErrorf(model.CodeSecurity, pathComponent, ErrPathEscape,
				"path %q escapes the workspace root", display)
		}
		if g.isProtected(resolved) {
			return "", model.WrapErrorf(model.CodeSecurity, pathComponent, ErrProtectedPath,
				"path %q is protected", display)
		}
		info, statErr := os.Stat(resolved)
		if statErr != nil {
			if errors.Is(statErr, fs.ErrNotExist) {
				return "", model.WrapErrorf(model.CodeNotFound, pathComponent, statErr,
					"path %q does not exist", display)
			}
			return "", model.WrapErrorf(model.CodeTool, pathComponent, statErr, "stat path %q", display)
		}
		if !info.Mode().IsRegular() {
			return "", model.WrapErrorf(model.CodeSecurity, pathComponent, ErrNotRegular,
				"path %q is not a regular file", display)
		}
		return resolved, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", model.WrapErrorf(model.CodeTool, pathComponent, err, "resolve path %q", display)
	}
	// EvalSymlinks fails for a dangling link and for a missing path. The
	// distinction matters: writing through a dangling link is ambiguous.
	if info, linkErr := os.Lstat(candidate); linkErr == nil {
		if info.Mode()&fs.ModeSymlink != 0 {
			return "", model.WrapErrorf(model.CodeSecurity, pathComponent, ErrDanglingSymlink,
				"path %q is a dangling symbolic link", display)
		}
		return "", model.WrapErrorf(model.CodeTool, pathComponent, err, "resolve path %q", display)
	} else if !errors.Is(linkErr, fs.ErrNotExist) {
		return "", model.WrapErrorf(model.CodeTool, pathComponent, linkErr, "stat path %q", display)
	}

	parent := filepath.Dir(candidate)
	resolvedParent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		missingParent, missingErr := resolveMissing(parent)
		if missingErr != nil {
			return "", missingErr
		}
		if !g.within(missingParent) {
			return "", model.WrapErrorf(model.CodeSecurity, pathComponent, ErrPathEscape,
				"path %q escapes the workspace root", display)
		}
		if g.isProtected(candidate) || g.isProtected(missingParent) {
			return "", model.WrapErrorf(model.CodeSecurity, pathComponent, ErrProtectedPath,
				"path %q is protected", display)
		}
		if errors.Is(err, fs.ErrNotExist) {
			return "", model.WrapErrorf(model.CodeNotFound, pathComponent, ErrParentNotFound,
				"parent directory for %q does not exist", display)
		}
		return "", model.WrapErrorf(model.CodeTool, pathComponent, err,
			"resolve parent directory for %q", display)
	}
	parentInfo, err := os.Stat(resolvedParent)
	if err != nil {
		return "", model.WrapErrorf(model.CodeTool, pathComponent, err,
			"stat parent directory for %q", display)
	}
	if !parentInfo.IsDir() {
		return "", model.WrapErrorf(model.CodeSecurity, pathComponent, ErrNotDirectory,
			"parent of %q is not a directory", display)
	}
	resolved = filepath.Join(resolvedParent, filepath.Base(candidate))
	if !g.within(resolved) {
		return "", model.WrapErrorf(model.CodeSecurity, pathComponent, ErrPathEscape,
			"path %q escapes the workspace root", display)
	}
	if g.isProtected(resolved) {
		return "", model.WrapErrorf(model.CodeSecurity, pathComponent, ErrProtectedPath,
			"path %q is protected", display)
	}
	return resolved, nil
}

// resolveMissing canonicalizes a path whose final component (or several
// trailing components) may not exist. It finds the nearest existing ancestor,
// resolves its symbolic links, and appends the missing components. The result
// is not guaranteed to exist, but it has no symbolic links left in its
// existing prefix, so containment and protected-path checks are meaningful.
func resolveMissing(candidate string) (string, error) {
	current := candidate
	var suffix []string
	for {
		if _, err := os.Lstat(current); err == nil {
			resolved, err := filepath.EvalSymlinks(current)
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return "", model.WrapErrorf(model.CodeSecurity, pathComponent, ErrDanglingSymlink,
						"path contains a dangling symbolic link")
				}
				return "", model.WrapErrorf(model.CodeTool, pathComponent, err, "resolve path")
			}
			if len(suffix) > 0 {
				info, err := os.Stat(resolved)
				if err != nil {
					return "", model.WrapErrorf(model.CodeTool, pathComponent, err, "stat path")
				}
				if !info.IsDir() {
					return "", model.WrapErrorf(model.CodeSecurity, pathComponent, ErrNotDirectory,
						"path traverses a non-directory")
				}
			}
			for index := len(suffix) - 1; index >= 0; index-- {
				resolved = filepath.Join(resolved, suffix[index])
			}
			return resolved, nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", model.WrapErrorf(model.CodeTool, pathComponent, err, "stat path")
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", model.WrapErrorf(model.CodeNotFound, pathComponent, fs.ErrNotExist, "path does not exist")
		}
		suffix = append(suffix, filepath.Base(current))
		current = parent
	}
}

func (g *PathGuard) within(path string) bool {
	return pathWithin(g.root, path)
}

func (g *PathGuard) isProtected(path string) bool {
	for _, entry := range g.protected {
		if pathWithin(entry, path) {
			return true
		}
	}
	return false
}

func pathWithin(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	if relative == "." {
		return true
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func resolveProtected(root, raw string) (string, error) {
	expanded, err := expandHome(raw)
	if err != nil {
		return "", err
	}
	target := expanded
	if !filepath.IsAbs(target) {
		target = filepath.Join(root, target)
	}
	target = filepath.Clean(target)

	resolved, err := filepath.EvalSymlinks(target)
	if err == nil {
		return resolved, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", model.WrapErrorf(model.CodeInvalidInput, pathComponent, err,
			"resolve protected path %q", raw)
	}
	// A protected path may not exist yet. Resolve a dangling symlink to its
	// lexical target so the entry still protects the intended location.
	if info, linkErr := os.Lstat(target); linkErr == nil && info.Mode()&fs.ModeSymlink != 0 {
		if link, readErr := os.Readlink(target); readErr == nil {
			if !filepath.IsAbs(link) {
				link = filepath.Join(filepath.Dir(target), link)
			}
			return filepath.Clean(link), nil
		}
	}
	parent := filepath.Dir(target)
	if resolvedParent, parentErr := filepath.EvalSymlinks(parent); parentErr == nil {
		return filepath.Join(resolvedParent, filepath.Base(target)), nil
	}
	return target, nil
}

func expandHome(raw string) (string, error) {
	if raw != "~" && !strings.HasPrefix(raw, "~/") && !strings.HasPrefix(raw, "~"+string(filepath.Separator)) {
		if strings.HasPrefix(raw, "~") {
			return "", model.NewError(model.CodeInvalidInput, pathComponent,
				fmt.Sprintf("unsupported home expansion in path %q", raw))
		}
		return raw, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", model.WrapErrorf(model.CodeInvalidInput, pathComponent, err,
			"resolve home directory for protected path %q", raw)
	}
	if raw == "~" {
		return home, nil
	}
	return filepath.Join(home, raw[2:]), nil
}
