package file_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"shelton/internal/env"
	"shelton/internal/env/local"
	"shelton/internal/policy"
	"shelton/internal/security"
	"shelton/internal/tool"
	"shelton/internal/tool/builtin/file"
)

// swapSymlinkEnv swaps a benign missing path into a symlink pointing outside
// the workspace immediately before the execution layer resolves it. This
// simulates a TOCTOU change between policy authorization and PathGuard.
type swapSymlinkEnv struct {
	env.Environment
	link    string
	outside string
	swapped bool
}

func (e *swapSymlinkEnv) WriteFile(ctx context.Context, path string, data []byte, mode os.FileMode) error {
	if !e.swapped {
		e.swapped = true
		_ = os.Remove(e.link)
		if err := os.Symlink(e.outside, e.link); err != nil {
			return err
		}
	}
	return e.Environment.WriteFile(ctx, path, data, mode)
}

func TestWriteFileTOCTOUSymlinkIsSecurityViolation(t *testing.T) {
	workspace := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "victim.txt")
	if err := os.WriteFile(outsideFile, []byte("original"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	base, err := local.New(local.Options{WorkspaceRoot: workspace})
	if err != nil {
		t.Fatalf("local.New: %v", err)
	}
	raceEnv := &swapSymlinkEnv{
		Environment: base,
		link:        filepath.Join(workspace, "link.txt"),
		outside:     outsideFile,
	}
	guard, err := security.NewPathGuard(workspace, []string{})
	if err != nil {
		t.Fatalf("NewPathGuard: %v", err)
	}
	resolver := func(raw, operation string) (string, error) {
		mode := security.ReadPath
		if operation == "write" {
			mode = security.WritePath
		}
		resolved, err := guard.Resolve(raw, mode)
		if err != nil {
			if errors.Is(err, security.ErrParentNotFound) || errors.Is(err, os.ErrNotExist) {
				return filepath.Join(workspace, raw), nil
			}
			return "", err
		}
		return resolved, nil
	}
	engine := policy.NewEngine(policy.EngineConfig{Evaluators: []policy.RuleEvaluator{
		policy.PathEvaluator{Workspace: workspace, Resolver: resolver},
	}})
	registry := tool.NewRegistry(tool.Options{
		Policy: engine, Backend: policy.HostBackend(), Workspace: workspace,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err := file.Register(registry, file.Options{Environment: raceEnv}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	set, err := registry.Freeze(context.Background(), "core")
	if err != nil {
		t.Fatalf("Freeze: %v", err)
	}
	result, err := set.Execute(context.Background(), tool.Call{
		ID: "call-toctou", Name: "write_file",
		Arguments: []byte(`{"path":"link.txt","content":"attacker"}`),
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	requireCode(t, result, string(file.CodeSecurityViolation))
	data, err := os.ReadFile(outsideFile)
	if err != nil || string(data) != "original" {
		t.Fatalf("outside file modified: %q err=%v", data, err)
	}
}
