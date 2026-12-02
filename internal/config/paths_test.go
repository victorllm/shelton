package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestResolvePathsDefault(t *testing.T) {
	base := t.TempDir()
	paths, err := ResolvePaths(PathOptions{Home: base, Environ: map[string]string{}})
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	if paths.Home() != base {
		t.Fatalf("Home() = %q, want %q", paths.Home(), base)
	}
	if paths.Profile != "default" {
		t.Fatalf("Profile = %q, want default", paths.Profile)
	}
	if !paths.IsDefaultProfile() {
		t.Fatal("IsDefaultProfile() = false, want true")
	}

	checks := map[string]string{
		"ConfigFile":      filepath.Join(base, "config.yaml"),
		"EnvFile":         filepath.Join(base, ".env"),
		"StateDB":         filepath.Join(base, "state.db"),
		"MemoriesDir":     filepath.Join(base, "memories"),
		"MemoryFile":      filepath.Join(base, "memories", "MEMORY.md"),
		"UserFile":        filepath.Join(base, "memories", "USER.md"),
		"SkillsDir":       filepath.Join(base, "skills"),
		"SkillBundlesDir": filepath.Join(base, "skill-bundles"),
		"CuratorDir":      filepath.Join(base, "curator"),
		"ArtifactsDir":    filepath.Join(base, "artifacts"),
		"GatewayDir":      filepath.Join(base, "gateway"),
		"PairingFile":     filepath.Join(base, "gateway", "pairings.json"),
		"CacheDir":        filepath.Join(base, "cache"),
		"LogsDir":         filepath.Join(base, "logs"),
		"RunDir":          filepath.Join(base, "run"),
		"SocketFile":      filepath.Join(base, "run", "shelton.sock"),
		"LockFile":        filepath.Join(base, "run", "runtime.lock"),
		"PIDFile":         filepath.Join(base, "run", "shelton.pid"),
	}
	got := map[string]string{
		"ConfigFile":      paths.ConfigFile(),
		"EnvFile":         paths.EnvFile(),
		"StateDB":         paths.StateDB(),
		"MemoriesDir":     paths.MemoriesDir(),
		"MemoryFile":      paths.MemoryFile(),
		"UserFile":        paths.UserFile(),
		"SkillsDir":       paths.SkillsDir(),
		"SkillBundlesDir": paths.SkillBundlesDir(),
		"CuratorDir":      paths.CuratorDir(),
		"ArtifactsDir":    paths.ArtifactsDir(),
		"GatewayDir":      paths.GatewayDir(),
		"PairingFile":     paths.PairingFile(),
		"CacheDir":        paths.CacheDir(),
		"LogsDir":         paths.LogsDir(),
		"RunDir":          paths.RunDir(),
		"SocketFile":      paths.SocketFile(),
		"LockFile":        paths.LockFile(),
		"PIDFile":         paths.PIDFile(),
	}
	for name, want := range checks {
		if got[name] != want {
			t.Errorf("%s = %q, want %q", name, got[name], want)
		}
	}
}

func TestResolvePathsNamedProfile(t *testing.T) {
	base := t.TempDir()
	paths, err := ResolvePaths(PathOptions{Home: base, Profile: "coder", Environ: map[string]string{}})
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	want := filepath.Join(base, "profiles", "coder")
	if paths.Home() != want {
		t.Fatalf("Home() = %q, want %q", paths.Home(), want)
	}
	if paths.Profile != "coder" || paths.IsDefaultProfile() {
		t.Fatalf("profile state = %q/%v, want coder/false", paths.Profile, paths.IsDefaultProfile())
	}
	if paths.StateDB() != filepath.Join(want, "state.db") {
		t.Fatalf("StateDB() = %q", paths.StateDB())
	}
}

func TestResolvePathsDefaultProfileName(t *testing.T) {
	base := t.TempDir()
	paths, err := ResolvePaths(PathOptions{Home: base, Profile: "default", Environ: map[string]string{}})
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	if paths.Home() != base {
		t.Fatalf("Home() = %q, want base %q", paths.Home(), base)
	}
}

func TestResolvePathsFromEnvironment(t *testing.T) {
	base := t.TempDir()
	paths, err := ResolvePaths(PathOptions{Environ: map[string]string{"SHELTON_HOME": base}})
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	if paths.Home() != base {
		t.Fatalf("Home() = %q, want %q", paths.Home(), base)
	}
}

func TestResolvePathsUsesHomeEnvironment(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows uses LOCALAPPDATA")
	}
	home := t.TempDir()
	paths, err := ResolvePaths(PathOptions{Environ: map[string]string{"HOME": home}})
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	if want := filepath.Join(home, ".shelton"); paths.Home() != want {
		t.Fatalf("Home() = %q, want %q", paths.Home(), want)
	}
}

func TestResolvePathsRelativeHomeBecomesAbsolute(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	paths, err := ResolvePaths(PathOptions{Home: ".", Environ: map[string]string{}})
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	if !filepath.IsAbs(paths.Home()) {
		t.Fatalf("Home() = %q, want absolute", paths.Home())
	}
	if paths.Home() != filepath.Clean(wd) {
		t.Fatalf("Home() = %q, want %q", paths.Home(), filepath.Clean(wd))
	}
}

func TestResolvePathsInvalidProfiles(t *testing.T) {
	base := t.TempDir()
	for _, name := range []string{"../evil", "a/b", `a\b`, "..", ".", "trailing.", "-leading", "has space"} {
		t.Run(name, func(t *testing.T) {
			_, err := ResolvePaths(PathOptions{Home: base, Profile: name, Environ: map[string]string{}})
			if err == nil {
				t.Fatalf("ResolvePaths(profile=%q) succeeded, want error", name)
			}
			if !strings.Contains(err.Error(), "profile") {
				t.Fatalf("error %q does not mention profile", err)
			}
		})
	}
}

func TestExpandPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("HOME semantics differ on Windows")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	got, err := ExpandPath("~/code")
	if err != nil {
		t.Fatalf("ExpandPath: %v", err)
	}
	if want := filepath.Join(home, "code"); got != want {
		t.Fatalf("ExpandPath = %q, want %q", got, want)
	}
	if got, err := ExpandPath("/absolute/path"); err != nil || got != "/absolute/path" {
		t.Fatalf("ExpandPath absolute = %q, %v", got, err)
	}
}

func TestEnsureDirs(t *testing.T) {
	base := t.TempDir()
	paths, err := ResolvePaths(PathOptions{Home: base, Profile: "worker", Environ: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}
	dirs := []string{
		paths.Home(),
		paths.MemoriesDir(),
		paths.SkillsDir(),
		paths.SkillBundlesDir(),
		paths.CuratorDir(),
		paths.CheckpointDir(),
		paths.ArtifactsDir(),
		paths.CacheDir(),
		paths.LogsDir(),
		paths.RunDir(),
	}
	for _, dir := range dirs {
		info, err := os.Stat(dir)
		if err != nil {
			t.Errorf("Stat(%s): %v", dir, err)
			continue
		}
		if !info.IsDir() {
			t.Errorf("%s is not a directory", dir)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s permissions = %04o, want no group/other access", dir, info.Mode().Perm())
		}
	}
}
