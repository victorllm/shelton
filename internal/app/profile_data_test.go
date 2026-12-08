package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestProfileExportAndEraseKeepConfigAndSecrets(t *testing.T) {
	home, paths := sessionAdminHome(t)
	if err := os.MkdirAll(paths.MemoriesDir(), 0o700); err != nil {
		t.Fatalf("mkdir memories: %v", err)
	}
	if err := os.WriteFile(paths.MemoryFile(), []byte("- export marker\n"), 0o600); err != nil {
		t.Fatalf("write memory: %v", err)
	}
	if err := os.WriteFile(paths.EnvFile(), []byte("SECRET=keep-me\n"), 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}
	out := filepath.Join(t.TempDir(), "export")
	exported, err := ProfileExportCLI(context.Background(), ProfileExportOptions{
		Home: home, Version: "test", Out: out,
	})
	if err != nil {
		t.Fatalf("ProfileExportCLI: %v", err)
	}
	if exported.SchemaVersion == 0 || len(exported.Files) == 0 {
		t.Fatalf("export result = %+v", exported)
	}
	for _, name := range []string{"state.db", "config.yaml", "memories", "manifest.json"} {
		if _, err := os.Stat(filepath.Join(out, name)); err != nil {
			t.Fatalf("export missing %s: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(out, ".env")); !os.IsNotExist(err) {
		t.Fatalf("export contains .env: %v", err)
	}

	dry, err := ProfileEraseCLI(context.Background(), ProfileEraseOptions{
		Home: home, Version: "test", DryRun: true,
	})
	if err != nil || !dry.DryRun || len(dry.Removed) == 0 {
		t.Fatalf("dry erase = %+v err=%v", dry, err)
	}
	backup := filepath.Join(t.TempDir(), "pre-erase.tar.gz")
	erased, err := ProfileEraseCLI(context.Background(), ProfileEraseOptions{
		Home: home, Version: "test", Backup: backup, Yes: true, Confirm: "erase",
	})
	if err != nil {
		t.Fatalf("ProfileEraseCLI: %v", err)
	}
	if erased.DryRun || erased.Backup != backup {
		t.Fatalf("erase result = %+v", erased)
	}
	if _, err := os.Stat(paths.MemoryFile()); !os.IsNotExist(err) {
		t.Fatalf("memory survived erase: %v", err)
	}
	if _, err := os.Stat(paths.ConfigFile()); err != nil {
		t.Fatalf("config was removed: %v", err)
	}
	if _, err := os.Stat(paths.EnvFile()); err != nil {
		t.Fatalf(".env was removed: %v", err)
	}
	if _, err := os.Stat(backup); err != nil {
		t.Fatalf("backup missing: %v", err)
	}
}
