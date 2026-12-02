package checkpoint

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"shelton/internal/model"
	"shelton/internal/security"
)

type workspaceGuard struct {
	root string
}

type fileEntry struct {
	Path          string
	Size          int64
	Executable    bool
	Symlink       bool
	SymlinkTarget string
}

var excludedDirs = map[string]bool{
	".git": true, ".hg": true, ".svn": true,
	".shelton": true,
	".ssh":     true, ".gnupg": true,
	"node_modules": true, "vendor": true, "dist": true, "build": true,
	"target": true, ".venv": true, "__pycache__": true, ".cache": true,
	".pytest_cache": true, ".mypy_cache": true, ".tox": true,
	"secrets": true, "credentials": true,
}

var sensitiveNames = map[string]bool{
	".env": true, ".envrc": true, ".netrc": true, ".npmrc": true,
	".pypirc": true, ".pgpass": true, ".git-credentials": true,
	"credentials": true, "secrets": true, "known_hosts": true,
	"authorized_keys": true, "id_rsa": true, "id_dsa": true,
	"id_ecdsa": true, "id_ed25519": true, "id_ed448": true,
}

var sensitiveSuffixes = []string{
	".pem", ".key", ".p12", ".pfx", ".jks", ".keystore", ".kdbx", ".ovpn",
}

func newWorkspaceGuard(root string) (*workspaceGuard, error) {
	guard, err := security.NewPathGuard(root, []string{})
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "checkpoint.workspace", err)
	}
	return &workspaceGuard{root: guard.Root()}, nil
}

// scanWorkspace returns candidate files and the set of regular files omitted
// for exceeding maxFileBytes. Directories, devices and other non-regular files
// are never candidates.
func (m *Manager) scanWorkspace(ctx context.Context) ([]fileEntry, map[string]bool, error) {
	entries := make([]fileEntry, 0, 256)
	skipped := make(map[string]bool)
	var total int64
	err := filepath.WalkDir(m.workspace, func(abs string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return model.WrapErrorf(model.CodeTool, "checkpoint.scan", walkErr, "walk %s", abs)
		}
		if err := ctxErr(ctx); err != nil {
			return err
		}
		if abs == m.workspace {
			return nil
		}
		if withinPath(m.repoDir, abs) || withinPath(m.dir, abs) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		relative, err := filepath.Rel(m.workspace, abs)
		if err != nil {
			return model.WrapError(model.CodeTool, "checkpoint.scan", err)
		}
		relative = filepath.ToSlash(relative)
		if entry.IsDir() {
			if m.excluded(relative, true) {
				return filepath.SkipDir
			}
			return nil
		}
		if m.excluded(relative, false) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return model.WrapErrorf(model.CodeTool, "checkpoint.scan", err, "stat %s", relative)
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(abs)
			if err != nil {
				return model.WrapErrorf(model.CodeTool, "checkpoint.scan", err, "read link %s", relative)
			}
			entries = append(entries, fileEntry{
				Path: relative, Size: int64(len(target)), Symlink: true, SymlinkTarget: target,
			})
			total += int64(len(target))
		case info.Mode().IsRegular():
			if info.Size() > m.maxFileBytes {
				skipped[relative] = true
				return nil
			}
			entries = append(entries, fileEntry{
				Path: relative, Size: info.Size(), Executable: info.Mode().Perm()&0o111 != 0,
			})
			total += info.Size()
		default:
			return nil
		}
		if len(entries) > maxWorkspaceFiles {
			return model.NewError(model.CodeTool, "checkpoint.scan",
				fmt.Sprintf("workspace has more than %d files; reduce it or exclude more paths", maxWorkspaceFiles))
		}
		if total > m.maxRepoBytes {
			return model.NewError(model.CodeTool, "checkpoint.scan",
				fmt.Sprintf("snapshot candidates exceed checkpoint.max_repo_bytes (%d bytes)", m.maxRepoBytes))
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	return entries, skipped, nil
}

func (m *Manager) excluded(relative string, directory bool) bool {
	slashed := filepath.ToSlash(relative)
	base := path.Base(slashed)
	for _, component := range strings.Split(slashed, "/") {
		if excludedDirs[component] {
			return true
		}
	}
	if directory {
		// A directory itself may match a user pattern such as "tmp/".
		return m.matchesUserExclude(slashed, true)
	}
	if strings.HasPrefix(base, ".shelton-") {
		// Atomic-write temporaries from an interrupted operation.
		return true
	}
	if sensitiveName(base) {
		return true
	}
	return m.matchesUserExclude(slashed, false)
}

func (m *Manager) matchesUserExclude(relative string, directory bool) bool {
	base := path.Base(relative)
	for _, pattern := range m.excludes {
		dirOnly := strings.HasSuffix(pattern, "/")
		trimmed := strings.TrimSuffix(pattern, "/")
		if dirOnly && !directory {
			continue
		}
		if strings.Contains(trimmed, "/") {
			if matched, _ := path.Match(trimmed, relative); matched {
				return true
			}
			// Directory patterns also exclude everything below them.
			if strings.HasPrefix(relative, trimmed+"/") {
				return true
			}
			continue
		}
		if matched, _ := path.Match(trimmed, base); matched {
			return true
		}
		if directory && strings.HasPrefix(relative, trimmed+"/") {
			return true
		}
	}
	return false
}

func sensitiveName(base string) bool {
	if sensitiveNames[base] {
		return true
	}
	if strings.HasPrefix(base, ".env") {
		return base == ".env" || strings.HasPrefix(base, ".env.")
	}
	for _, prefix := range []string{"id_rsa", "id_dsa", "id_ecdsa", "id_ed25519"} {
		if strings.HasPrefix(base, prefix) {
			return true
		}
	}
	for _, suffix := range sensitiveSuffixes {
		if strings.HasSuffix(strings.ToLower(base), suffix) {
			return true
		}
	}
	return false
}

func (m *Manager) restorePath(ctx context.Context, relative string, entry treeEntry) error {
	abs, err := m.preparePath(relative, true)
	if err != nil {
		return err
	}
	data, err := m.git.readBlob(ctx, entry)
	if err != nil {
		return err
	}
	switch entry.Mode {
	case "120000":
		target := string(data)
		if err := validateSymlinkTarget(relative, target); err != nil {
			return err
		}
		if info, err := os.Lstat(abs); err == nil {
			if info.IsDir() {
				return model.NewError(model.CodeSecurity, "checkpoint.restore", "refusing to replace a directory")
			}
			if err := os.Remove(abs); err != nil {
				return model.WrapError(model.CodeTool, "checkpoint.restore", err)
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return model.WrapError(model.CodeTool, "checkpoint.restore", err)
		}
		if err := os.Symlink(target, abs); err != nil {
			return model.WrapError(model.CodeTool, "checkpoint.restore", err)
		}
		return nil
	case "100644", "100755":
		mode := fs.FileMode(0o644)
		if entry.Mode == "100755" {
			mode = 0o755
		}
		if info, err := os.Lstat(abs); err == nil && info.Mode().IsRegular() && info.Mode().Perm() != 0 {
			// Preserve the permission bits git does not track (0600 private
			// files, for example).
			mode = info.Mode().Perm()
			if entry.Mode == "100755" {
				mode |= 0o111
			}
		}
		return writeFileAtomic(abs, data, mode)
	default:
		return model.NewError(model.CodeTool, "checkpoint.restore",
			fmt.Sprintf("unsupported snapshot mode %s", entry.Mode))
	}
}

func (m *Manager) deletePath(relative string) (bool, error) {
	abs, err := m.preparePath(relative, false)
	if err != nil {
		return false, err
	}
	info, err := os.Lstat(abs)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, model.WrapError(model.CodeTool, "checkpoint.restore", err)
	}
	if info.IsDir() {
		return false, model.NewError(model.CodeSecurity, "checkpoint.restore",
			"refusing to remove a directory")
	}
	if !info.Mode().IsRegular() && info.Mode()&fs.ModeSymlink == 0 {
		return false, model.NewError(model.CodeSecurity, "checkpoint.restore",
			"refusing to remove a non-regular file")
	}
	if err := os.Remove(abs); err != nil {
		return false, model.WrapError(model.CodeTool, "checkpoint.restore", err)
	}
	return true, nil
}

// preparePath validates relative and returns its absolute path, creating
// missing parent directories when createParents is true. Symbolic links along
// the way are resolved and must remain inside the workspace.
func (m *Manager) preparePath(relative string, createParents bool) (string, error) {
	cleaned, err := normalizeRelativePath(relative)
	if err != nil {
		return "", err
	}
	if m.excluded(cleaned, false) {
		return "", model.NewError(model.CodeSecurity, "checkpoint.restore",
			fmt.Sprintf("refusing to restore excluded path %q", cleaned))
	}
	abs := filepath.Join(m.workspace, filepath.FromSlash(cleaned))
	if !withinPath(m.workspace, abs) {
		return "", model.NewError(model.CodeSecurity, "checkpoint.restore", "path escapes the workspace")
	}
	parts := strings.Split(filepath.FromSlash(cleaned), string(filepath.Separator))
	current := m.workspace
	for index, component := range parts {
		next := filepath.Join(current, component)
		info, err := os.Lstat(next)
		final := index == len(parts)-1
		switch {
		case err == nil:
			if info.Mode()&fs.ModeSymlink != 0 {
				resolved, resolveErr := filepath.EvalSymlinks(next)
				if resolveErr != nil {
					if final && errors.Is(resolveErr, fs.ErrNotExist) {
						// A dangling final symlink is replaced or removed.
						if !withinPath(m.workspace, next) {
							return "", model.NewError(model.CodeSecurity, "checkpoint.restore", "path escapes the workspace")
						}
						return next, nil
					}
					return "", model.WrapError(model.CodeSecurity, "checkpoint.restore", resolveErr)
				}
				if !withinPath(m.workspace, resolved) {
					return "", model.NewError(model.CodeSecurity, "checkpoint.restore", "symbolic link escapes the workspace")
				}
				if final {
					if info, statErr := os.Stat(resolved); statErr == nil && info.IsDir() {
						return "", model.NewError(model.CodeSecurity, "checkpoint.restore", "refusing to replace a directory")
					}
					return next, nil
				}
				info, err = os.Stat(resolved)
				if err != nil {
					return "", model.WrapError(model.CodeSecurity, "checkpoint.restore", err)
				}
				if !info.IsDir() {
					return "", model.NewError(model.CodeSecurity, "checkpoint.restore", "path traverses a non-directory")
				}
				current = resolved
				continue
			}
			if !final {
				if !info.IsDir() {
					return "", model.NewError(model.CodeSecurity, "checkpoint.restore", "path traverses a non-directory")
				}
				current = next
				continue
			}
			if info.IsDir() {
				return "", model.NewError(model.CodeSecurity, "checkpoint.restore", "refusing to replace a directory")
			}
			return next, nil
		case errors.Is(err, fs.ErrNotExist):
			if !final && !createParents {
				// The target cannot exist when its parent does not; return a
				// best-effort path so the caller can report it as skipped.
				remaining := filepath.Join(parts[index:]...)
				return filepath.Join(current, remaining), nil
			}
			if !final {
				if mkdirErr := os.Mkdir(next, 0o755); mkdirErr != nil && !errors.Is(mkdirErr, fs.ErrExist) {
					return "", model.WrapError(model.CodeTool, "checkpoint.restore", mkdirErr)
				}
				current = next
				continue
			}
			if !withinPath(m.workspace, next) {
				return "", model.NewError(model.CodeSecurity, "checkpoint.restore", "path escapes the workspace")
			}
			return next, nil
		default:
			return "", model.WrapError(model.CodeTool, "checkpoint.restore", err)
		}
	}
	return "", model.NewError(model.CodeTool, "checkpoint.restore", "path has no components")
}

func validateSymlinkTarget(relative, target string) error {
	if target == "" || strings.ContainsRune(target, 0) {
		return model.NewError(model.CodeSecurity, "checkpoint.restore", "invalid symbolic link target")
	}
	if filepath.IsAbs(target) || filepath.VolumeName(target) != "" {
		return model.NewError(model.CodeSecurity, "checkpoint.restore",
			"refusing to restore an absolute symbolic link")
	}
	if runtime.GOOS == "windows" && (strings.HasPrefix(target, `\`) || strings.HasPrefix(target, "/")) {
		// Go's filepath.IsAbs reports false for a rooted-but-volume-less Windows
		// path, but the OS resolves it against the current drive root.
		return model.NewError(model.CodeSecurity, "checkpoint.restore",
			"refusing to restore an absolute symbolic link")
	}
	resolved := path.Clean(path.Join(path.Dir(filepath.ToSlash(relative)), filepath.ToSlash(target)))
	if resolved == ".." || strings.HasPrefix(resolved, "../") {
		return model.NewError(model.CodeSecurity, "checkpoint.restore",
			"refusing to restore a symbolic link that escapes the workspace")
	}
	return nil
}

func writeFileAtomic(path string, data []byte, mode fs.FileMode) (err error) {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".shelton-restore-*")
	if err != nil {
		return model.WrapError(model.CodeTool, "checkpoint.restore", err)
	}
	tempName := temp.Name()
	closed := false
	defer func() {
		if !closed {
			_ = temp.Close()
		}
		if err != nil {
			_ = os.Remove(tempName)
		}
	}()
	if _, err = temp.Write(data); err != nil {
		return model.WrapError(model.CodeTool, "checkpoint.restore", err)
	}
	if err = temp.Chmod(mode); err != nil {
		return model.WrapError(model.CodeTool, "checkpoint.restore", err)
	}
	if err = temp.Sync(); err != nil {
		return model.WrapError(model.CodeTool, "checkpoint.restore", err)
	}
	closeErr := temp.Close()
	closed = true
	if closeErr != nil {
		return model.WrapError(model.CodeTool, "checkpoint.restore", closeErr)
	}
	if err = os.Rename(tempName, path); err != nil {
		return model.WrapError(model.CodeTool, "checkpoint.restore", err)
	}
	return nil
}

func withinPath(root, candidate string) bool {
	relative, err := filepath.Rel(root, candidate)
	if err != nil || filepath.IsAbs(relative) {
		return false
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}
