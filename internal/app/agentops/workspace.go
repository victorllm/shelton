package agentops

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"shelton/internal/config"
	"shelton/internal/model"
)

// workspacePolicy resolves the working directory a session runs in. Sessions
// are rooted at a canonical absolute directory that must be inside one of the
// configured workspace roots; the default agent.workspace is always allowed.
// This is the security boundary that keeps an editor-supplied cwd from
// escaping the operator's configured filesystem scope.
type WorkspacePolicy struct {
	defaultWorkspace string
	roots            []string
}

// newWorkspacePolicy canonicalizes agent.workspace and agent.workspace_roots.
// Missing paths are tolerated at startup (the execution environment reports
// the failure when the workspace is actually used), but symlinks that do
// resolve are collapsed so containment checks compare real paths.
func NewWorkspacePolicy(cfg *config.Config) (*WorkspacePolicy, error) {
	if cfg == nil {
		return nil, model.NewError(model.CodeInvalidInput, "app.workspace", "configuration is nil")
	}
	defaultWorkspace, err := CanonicalLenient(cfg.Agent.Workspace)
	if err != nil {
		return nil, model.WrapErrorf(model.CodeInvalidInput, "app.workspace", err,
			"agent.workspace %q", cfg.Agent.Workspace)
	}
	policy := &WorkspacePolicy{defaultWorkspace: defaultWorkspace}
	seen := map[string]bool{PathKey(defaultWorkspace): true}
	policy.roots = append(policy.roots, defaultWorkspace)
	for _, raw := range cfg.Agent.WorkspaceRoots {
		root, err := CanonicalLenient(raw)
		if err != nil {
			return nil, model.WrapErrorf(model.CodeInvalidInput, "app.workspace", err,
				"agent.workspace_roots entry %q", raw)
		}
		key := PathKey(root)
		if seen[key] {
			continue
		}
		seen[key] = true
		policy.roots = append(policy.roots, root)
	}
	return policy, nil
}

// Default returns the canonical default workspace.
func (p *WorkspacePolicy) Default() string {
	if p == nil {
		return ""
	}
	return p.defaultWorkspace
}

// Resolve canonicalizes requested and checks it against the allowlist. An
// empty request selects the default workspace. The requested directory must
// exist and be a directory; subdirectories of an allowed root are allowed.
func (p *WorkspacePolicy) Resolve(requested string) (string, error) {
	if p == nil {
		return "", model.NewError(model.CodeInvalidInput, "app.workspace", "workspace policy is not configured")
	}
	requested = strings.TrimSpace(requested)
	if requested == "" {
		return p.defaultWorkspace, nil
	}
	resolved, err := CanonicalExistingDir(requested)
	if err != nil {
		return "", model.NewError(model.CodeInvalidInput, "app.workspace",
			fmt.Sprintf("workspace %q is not an existing absolute directory", requested))
	}
	for _, root := range p.roots {
		if PathWithin(root, resolved) {
			return resolved, nil
		}
	}
	return "", model.NewError(model.CodeInvalidInput, "app.workspace",
		fmt.Sprintf("workspace %q is outside agent.workspace and agent.workspace_roots", resolved))
}

// canonicalExistingDir resolves symlinks and verifies the target is a
// directory. Relative paths are rejected: a session cwd must be absolute so
// it can be persisted and reopened from a different process cwd.
func CanonicalExistingDir(value string) (string, error) {
	cleaned := filepath.Clean(strings.TrimSpace(value))
	if !filepath.IsAbs(cleaned) {
		return "", errors.New("path is not absolute")
	}
	resolved, err := filepath.EvalSymlinks(cleaned)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("path is not a directory")
	}
	absolute, err := filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	return filepath.Clean(absolute), nil
}

// canonicalLenient resolves symlinks when possible and falls back to a clean
// absolute path, so policy construction does not fail before the workspace is
// first used.
func CanonicalLenient(value string) (string, error) {
	cleaned := filepath.Clean(strings.TrimSpace(value))
	if cleaned == "" || cleaned == "." {
		cleaned = "."
	}
	if !filepath.IsAbs(cleaned) {
		absolute, err := filepath.Abs(cleaned)
		if err != nil {
			return "", err
		}
		cleaned = absolute
	}
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		cleaned = resolved
	}
	absolute, err := filepath.Abs(cleaned)
	if err != nil {
		return "", err
	}
	return filepath.Clean(absolute), nil
}

// pathWithin reports whether target is root or nested inside it.
func PathWithin(root, target string) bool {
	if PathKey(root) == PathKey(target) {
		return true
	}
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == ".." || filepath.IsAbs(rel) ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

// sameWorkspace compares two canonical workspace paths using the same rules as
// containment checks.
func SameWorkspace(a, b string) bool {
	return PathKey(filepath.Clean(strings.TrimSpace(a))) == PathKey(filepath.Clean(strings.TrimSpace(b)))
}

// pathKey normalizes a canonical path for comparisons. Windows filesystems are
// case-insensitive, so containment and equality fold case there.
func PathKey(value string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(value)
	}
	return value
}
