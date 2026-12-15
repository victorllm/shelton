package backup

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

const profileExportFormatVersion = 1

// ProfileExportOptions configures a readable, secret-free profile export.
type ProfileExportOptions struct {
	Home       string
	Profile    string
	ConfigFile string
	Version    string
	Out        string
	Force      bool
}

// ProfileExportResult describes one readable export.
type ProfileExportResult struct {
	Path          string   `json:"path"`
	SchemaVersion int      `json:"schema_version"`
	Files         []string `json:"files"`
}

// ProfileEraseOptions configures a profile data erase. DryRun is the default
// in the CLI. A backup is mandatory before real deletion.
type ProfileEraseOptions struct {
	Home       string
	Profile    string
	ConfigFile string
	Version    string
	Backup     string
	Yes        bool
	Confirm    string
	DryRun     bool
}

// ProfileEraseResult lists the data removed (or that would be removed).
type ProfileEraseResult struct {
	DryRun     bool     `json:"dry_run"`
	Backup     string   `json:"backup,omitempty"`
	Removed    []string `json:"removed"`
	KeptConfig bool     `json:"kept_config"`
}

var profileExportPaths = []string{
	"state.db", "config.yaml", "SOUL.md", "memories", "attachments", "skills", "skill-bundles",
}

var profileErasePaths = []string{
	"state.db", "state.db-wal", "state.db-shm", "SOUL.md", "memories", "attachments",
	"skills", "skill-bundles", "curator", "checkpoints", "artifacts", "gateway", "logs",
}

// ProfileExportCLI writes a readable profile export excluding .env, runtime
// tokens, logs and checkpoint/gateway state.
func ProfileExportCLI(ctx context.Context, options ProfileExportOptions) (ProfileExportResult, error) {
	if ctx == nil {
		return ProfileExportResult{}, model.NewError(model.CodeInvalidInput, "app.profile.export", "context is nil")
	}
	if strings.TrimSpace(options.Out) == "" {
		return ProfileExportResult{}, model.NewError(model.CodeInvalidInput, "app.profile.export", "--out is required")
	}
	res, err := config.Load(config.Options{Home: options.Home, Profile: options.Profile, ConfigFile: options.ConfigFile})
	if err != nil {
		return ProfileExportResult{}, err
	}
	paths := res.Paths
	if err := paths.EnsureDirs(); err != nil {
		return ProfileExportResult{}, model.WrapError(model.CodeInternal, "app.profile.export", err)
	}
	out, err := filepath.Abs(options.Out)
	if err != nil {
		return ProfileExportResult{}, model.WrapError(model.CodeInvalidInput, "app.profile.export", err)
	}
	if err := guardExportPath(paths.HomeDir, out); err != nil {
		return ProfileExportResult{}, err
	}
	if _, err := os.Lstat(out); err == nil {
		if !options.Force {
			return ProfileExportResult{}, model.NewError(model.CodeInvalidInput, "app.profile.export",
				"output directory exists; use --force to replace")
		}
		if err := os.RemoveAll(out); err != nil {
			return ProfileExportResult{}, model.WrapError(model.CodeStore, "app.profile.export", err)
		}
	} else if !os.IsNotExist(err) {
		return ProfileExportResult{}, model.WrapError(model.CodeStore, "app.profile.export", err)
	}
	if err := os.MkdirAll(out, 0o700); err != nil {
		return ProfileExportResult{}, model.WrapError(model.CodeStore, "app.profile.export", err)
	}
	lock, err := AcquireProfileLock(paths, options.Version)
	if err != nil {
		return ProfileExportResult{}, err
	}
	defer func() { _ = lock.Close() }()
	store, err := sqlite.Open(ctx, paths.StateDB())
	if err != nil {
		return ProfileExportResult{}, err
	}
	defer func() { _ = store.Close() }()
	snapshot := filepath.Join(out, backupDatabaseName)
	if err := store.Backup(ctx, snapshot); err != nil {
		return ProfileExportResult{}, err
	}
	files := []string{backupDatabaseName}
	for _, name := range profileExportPaths[1:] {
		src := filepath.Join(paths.HomeDir, name)
		dst := filepath.Join(out, name)
		if err := copyProfilePath(src, dst); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return ProfileExportResult{}, model.WrapErrorf(model.CodeStore, "app.profile.export", err,
				"copy %s", name)
		}
		files = append(files, name)
	}
	schemaVersion, err := store.SchemaVersion(ctx)
	if err != nil {
		return ProfileExportResult{}, err
	}
	manifest := map[string]any{
		"format_version":  profileExportFormatVersion,
		"created_at":      time.Now().UTC().Format(time.RFC3339),
		"profile":         paths.Profile,
		"shelton_version": options.Version,
		"schema_version":  schemaVersion,
		"excludes":        []string{".env", "run", "logs", "checkpoints", "gateway", "curator", "artifacts", "cache", "backups"},
	}
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return ProfileExportResult{}, model.WrapError(model.CodeInternal, "app.profile.export", err)
	}
	if err := os.WriteFile(filepath.Join(out, "manifest.json"), append(encoded, '\n'), 0o600); err != nil {
		return ProfileExportResult{}, model.WrapError(model.CodeStore, "app.profile.export", err)
	}
	files = append(files, "manifest.json")
	return ProfileExportResult{Path: out, SchemaVersion: schemaVersion, Files: files}, nil
}

// ProfileEraseCLI backs up and removes user data while preserving config.yaml,
// .env and existing backups. The operation requires an explicit confirmation.
func ProfileEraseCLI(ctx context.Context, options ProfileEraseOptions) (ProfileEraseResult, error) {
	if ctx == nil {
		return ProfileEraseResult{}, model.NewError(model.CodeInvalidInput, "app.profile.erase", "context is nil")
	}
	res, err := config.Load(config.Options{Home: options.Home, Profile: options.Profile, ConfigFile: options.ConfigFile})
	if err != nil {
		return ProfileEraseResult{}, err
	}
	paths := res.Paths
	if options.DryRun {
		return ProfileEraseResult{DryRun: true, Removed: append([]string(nil), profileErasePaths...), KeptConfig: true}, nil
	}
	if !options.Yes || strings.TrimSpace(options.Confirm) != "erase" {
		return ProfileEraseResult{}, model.NewError(model.CodeInvalidInput, "app.profile.erase",
			"real erase requires --yes and --confirm erase")
	}
	if strings.TrimSpace(options.Backup) == "" {
		return ProfileEraseResult{}, model.NewError(model.CodeInvalidInput, "app.profile.erase",
			"--backup is required before erase")
	}
	backup, err := BackupCLI(ctx, BackupOptions{
		Home: options.Home, Profile: options.Profile, ConfigFile: options.ConfigFile,
		Version: options.Version, Out: options.Backup,
	})
	if err != nil {
		return ProfileEraseResult{}, model.WrapError(model.CodeStore, "app.profile.erase", err)
	}
	lock, err := AcquireProfileLock(paths, options.Version)
	if err != nil {
		return ProfileEraseResult{}, err
	}
	defer func() { _ = lock.Close() }()
	removed := make([]string, 0, len(profileErasePaths))
	for _, name := range profileErasePaths {
		target := filepath.Join(paths.HomeDir, name)
		if _, err := os.Lstat(target); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return ProfileEraseResult{}, model.WrapErrorf(model.CodeStore, "app.profile.erase", err,
				"inspect %s", name)
		}
		if err := os.RemoveAll(target); err != nil {
			return ProfileEraseResult{}, model.WrapErrorf(model.CodeStore, "app.profile.erase", err,
				"remove %s", name)
		}
		removed = append(removed, name)
	}
	return ProfileEraseResult{DryRun: false, Backup: backup.Path, Removed: removed, KeptConfig: true}, nil
}

func guardExportPath(home, out string) error {
	home = filepath.Clean(home)
	out = filepath.Clean(out)
	if out == home {
		return model.NewError(model.CodeInvalidInput, "app.profile.export", "output must not be the profile home")
	}
	relative, err := filepath.Rel(home, out)
	if err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return model.NewError(model.CodeInvalidInput, "app.profile.export",
			"output must be outside the profile home")
	}
	return nil
}

func copyProfilePath(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlink %s", src)
	}
	if !info.IsDir() {
		return copyProfileFile(src, dst, info.Mode().Perm())
	}
	return filepath.Walk(src, func(path string, entry os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if entry.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		if entry.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		return copyProfileFile(path, target, entry.Mode().Perm())
	})
}

func copyProfileFile(src, dst string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode&0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
