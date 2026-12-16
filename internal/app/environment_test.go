package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"shelton/internal/app/agentops"
	"testing"

	"shelton/internal/config"
	"shelton/internal/security"
)

func TestExecutionEnvironmentEnforcesConfiguredProtectedPaths(t *testing.T) {
	workspace := t.TempDir()
	writeEnvironmentTestFile(t, workspace, "secrets.txt", "secret")
	cfg := &config.Config{Terminal: config.TerminalConfig{Backend: "local"}}
	cfg.Security.ProtectedPaths = []string{"secrets.txt"}

	environment, containerBackend, err := agentops.NewExecutionEnvironment(context.Background(), cfg,
		config.Paths{HomeDir: t.TempDir()}, workspace)
	if err != nil {
		t.Fatalf("agentops.NewExecutionEnvironment(): %v", err)
	}
	if containerBackend {
		t.Fatal("local backend reported containerBackend=true")
	}
	t.Cleanup(func() { _ = environment.Close() })
	ctx := context.Background()

	if _, err := environment.ReadFile(ctx, "secrets.txt", 0, 0); !errors.Is(err, security.ErrProtectedPath) {
		t.Fatalf("ReadFile(configured protected) error = %v, want ErrProtectedPath", err)
	}
	if err := environment.WriteFile(ctx, "secrets.txt", []byte("changed"), 0o600); !errors.Is(err, security.ErrProtectedPath) {
		t.Fatalf("WriteFile(configured protected) error = %v, want ErrProtectedPath", err)
	}
}

func TestExecutionEnvironmentProtectsResolvedProfileHome(t *testing.T) {
	// The home is inside the workspace so the protected-path check, rather
	// than workspace containment, is what rejects the read. SHELTON_HOME is
	// empty to prove the resolved --home is protected independently of the
	// process environment.
	t.Setenv("SHELTON_HOME", "")
	workspace := t.TempDir()
	home := filepath.Join(workspace, ".shelton")
	writeEnvironmentTestFile(t, home, "state.db", "private")
	cfg := &config.Config{Terminal: config.TerminalConfig{Backend: "local"}}

	environment, _, err := agentops.NewExecutionEnvironment(context.Background(), cfg,
		config.Paths{BaseHome: home, HomeDir: home}, workspace)
	if err != nil {
		t.Fatalf("agentops.NewExecutionEnvironment(): %v", err)
	}
	t.Cleanup(func() { _ = environment.Close() })

	relative := filepath.Join(".shelton", "state.db")
	if _, err := environment.ReadFile(context.Background(), relative, 0, 0); !errors.Is(err, security.ErrProtectedPath) {
		t.Fatalf("ReadFile(profile home) error = %v, want ErrProtectedPath", err)
	}
}

func TestEffectiveProtectedPathsAreAdditive(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "profiles", "work")
	cfg := &config.Config{Security: config.SecurityConfig{
		ProtectedPaths: []string{"custom-secret"},
	}}
	protected := agentops.EffectiveProtectedPaths(cfg, config.Paths{BaseHome: base, HomeDir: home})

	want := append([]string{home, base, "custom-secret"}, security.DefaultProtectedPaths()...)
	for _, entry := range want {
		if !containsPath(protected, entry) {
			t.Errorf("agentops.EffectiveProtectedPaths() = %v, missing %q", protected, entry)
		}
	}
}

func writeEnvironmentTestFile(t *testing.T, root, relative, content string) string {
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

func containsPath(paths []string, target string) bool {
	for _, path := range paths {
		if path == target {
			return true
		}
	}
	return false
}
