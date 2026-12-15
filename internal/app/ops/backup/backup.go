package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

// Profile backups are plain tar.gz archives so users can inspect them with
// standard tools and restore them without a running Shelton instance. The
// format is versioned; restore refuses unknown versions.
const (
	BackupFormatVersion   = 1
	backupManifestName    = "manifest.json"
	backupDatabaseName    = "state.db"
	backupMaxEntries      = 100000
	backupMaxFileBytes    = int64(8 << 30)
	backupMaxArchiveBytes = int64(16 << 30)
)

var backupExcludes = []string{
	".env",
	".env.*",
	"checkpoints/",
	"artifacts/",
	"logs/",
	"gateway/",
	"run/",
	"curator/",
	"state.db-wal",
	"state.db-shm",
}

var backupManagedPaths = []string{
	backupDatabaseName,
	"config.yaml",
	"SOUL.md",
	"memories",
	"attachments",
	"skills",
	"skill-bundles",
}

// BackupManifest describes one profile archive. It intentionally contains no
// secrets and no filesystem paths outside the profile.
type BackupManifest struct {
	FormatVersion  int      `json:"format_version"`
	CreatedAt      string   `json:"created_at"`
	Profile        string   `json:"profile"`
	SheltonVersion string   `json:"shelton_version"`
	SchemaVersion  int      `json:"schema_version"`
	Excludes       []string `json:"excludes"`
}

// BackupOptions configures an offline profile backup.
type BackupOptions struct {
	Home       string
	Profile    string
	ConfigFile string
	Version    string
	Out        string
	Force      bool
	// EncryptRecipient is an age X25519 recipient ("age1...") or a recipient
	// file. Empty keeps the archive unencrypted.
	EncryptRecipient string
}

// BackupResult summarizes a completed backup.
type BackupResult struct {
	Path          string    `json:"path"`
	SizeBytes     int64     `json:"size_bytes"`
	SchemaVersion int       `json:"schema_version"`
	CreatedAt     time.Time `json:"created_at"`
	Encrypted     bool      `json:"encrypted,omitempty"`
}

// RestoreOptions configures restoring a profile archive.
type RestoreOptions struct {
	Home     string
	Profile  string
	From     string
	Version  string
	Yes      bool
	Identity string
}

// RestoreResult summarizes a completed restore.
type RestoreResult struct {
	Restored      []string `json:"restored"`
	PreviousData  string   `json:"previous_data,omitempty"`
	SchemaVersion int      `json:"schema_version"`
}

// BackupCLI writes a consistent database snapshot plus the human-editable
// profile files. It holds the profile lock, so the service must be stopped
// while the backup runs. The .env file and runtime-only state are excluded.
func BackupCLI(ctx context.Context, options BackupOptions) (BackupResult, error) {
	if ctx == nil {
		return BackupResult{}, model.NewError(model.CodeInvalidInput, "app.backup", "context is nil")
	}
	res, err := config.Load(config.Options{
		Home:       options.Home,
		Profile:    options.Profile,
		ConfigFile: options.ConfigFile,
	})
	if err != nil {
		return BackupResult{}, err
	}
	paths := res.Paths
	if err := paths.EnsureDirs(); err != nil {
		return BackupResult{}, model.WrapError(model.CodeInternal, "app.backup", err)
	}
	lock, err := AcquireProfileLock(paths, options.Version)
	if err != nil {
		return BackupResult{}, err
	}
	defer func() { _ = lock.Close() }()

	store, err := sqlite.Open(ctx, paths.StateDB())
	if err != nil {
		return BackupResult{}, err
	}
	defer func() { _ = store.Close() }()

	schemaVersion, err := store.SchemaVersion(ctx)
	if err != nil {
		return BackupResult{}, err
	}

	created := time.Now().UTC()
	out := strings.TrimSpace(options.Out)
	if out == "" {
		suffix := ".tar.gz"
		if strings.TrimSpace(options.EncryptRecipient) != "" {
			suffix += ".age"
		}
		out = filepath.Join(paths.HomeDir, "backups",
			"shelton-backup-"+created.Format("20060102T150405Z")+suffix)
	}
	out, err = filepath.Abs(out)
	if err != nil {
		return BackupResult{}, model.WrapErrorf(model.CodeInvalidInput, "app.backup", err,
			"resolve output %q", options.Out)
	}
	if err := ensureBackupOutputAllowed(paths, out); err != nil {
		return BackupResult{}, err
	}
	if _, statErr := os.Lstat(out); statErr == nil {
		if !options.Force {
			return BackupResult{}, model.NewError(model.CodeInvalidInput, "app.backup",
				"backup already exists: "+out+" (use --force to replace it)")
		}
	} else if !os.IsNotExist(statErr) {
		return BackupResult{}, model.WrapErrorf(model.CodeStore, "app.backup", statErr, "stat %s", out)
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
		return BackupResult{}, model.WrapErrorf(model.CodeStore, "app.backup", err,
			"create backup directory")
	}

	workDir, err := os.MkdirTemp(filepath.Dir(out), ".shelton-backup-*")
	if err != nil {
		return BackupResult{}, model.WrapErrorf(model.CodeStore, "app.backup", err,
			"create backup work directory")
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	snapshotPath := filepath.Join(workDir, backupDatabaseName)
	if err := store.Backup(ctx, snapshotPath); err != nil {
		return BackupResult{}, err
	}
	snapshotInfo, err := os.Stat(snapshotPath)
	if err != nil {
		return BackupResult{}, model.WrapErrorf(model.CodeStore, "app.backup", err,
			"stat database snapshot")
	}
	if _, err := sqlite.Inspect(ctx, snapshotPath); err != nil {
		return BackupResult{}, err
	}

	manifest := BackupManifest{
		FormatVersion:  BackupFormatVersion,
		CreatedAt:      created.Format(time.RFC3339),
		Profile:        paths.Profile,
		SheltonVersion: options.Version,
		SchemaVersion:  schemaVersion,
		Excludes:       append([]string(nil), backupExcludes...),
	}
	manifestJSON, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return BackupResult{}, model.WrapError(model.CodeInternal, "app.backup", err)
	}
	manifestJSON = append(manifestJSON, '\n')

	archivePath := filepath.Join(workDir, "profile.tar.gz")
	if err := writeBackupArchive(ctx, archivePath, manifestJSON, snapshotPath, snapshotInfo.Size(), paths); err != nil {
		return BackupResult{}, err
	}
	if _, err := os.Stat(archivePath); err != nil {
		return BackupResult{}, model.WrapErrorf(model.CodeStore, "app.backup", err,
			"stat backup archive")
	}
	if options.Force {
		if err := os.Remove(out); err != nil && !os.IsNotExist(err) {
			return BackupResult{}, model.WrapErrorf(model.CodeStore, "app.backup", err,
				"replace existing backup")
		}
	}
	if strings.TrimSpace(options.EncryptRecipient) != "" {
		if err := encryptAgeFile(archivePath, out, options.EncryptRecipient); err != nil {
			return BackupResult{}, err
		}
	} else if err := os.Rename(archivePath, out); err != nil {
		return BackupResult{}, model.WrapErrorf(model.CodeStore, "app.backup", err,
			"install backup archive")
	}
	if err := os.Chmod(out, 0o600); err != nil {
		return BackupResult{}, model.WrapErrorf(model.CodeStore, "app.backup", err,
			"set backup permissions")
	}
	installed, err := os.Stat(out)
	if err != nil {
		return BackupResult{}, model.WrapErrorf(model.CodeStore, "app.backup", err,
			"stat installed backup")
	}
	return BackupResult{
		Path:          out,
		SizeBytes:     installed.Size(),
		SchemaVersion: schemaVersion,
		CreatedAt:     created,
		Encrypted:     strings.TrimSpace(options.EncryptRecipient) != "",
	}, nil
}

// RestoreCLI replaces the managed profile files from a backup archive. It
// requires an explicit confirmation, holds the profile lock, validates the
// archive before touching the profile, and moves existing data to
// <home>/backups/pre-restore-<timestamp> instead of deleting it.
func RestoreCLI(ctx context.Context, options RestoreOptions) (RestoreResult, error) {
	if ctx == nil {
		return RestoreResult{}, model.NewError(model.CodeInvalidInput, "app.restore", "context is nil")
	}
	paths, err := config.ResolvePaths(config.PathOptions{
		Home:    options.Home,
		Profile: options.Profile,
	})
	if err != nil {
		return RestoreResult{}, err
	}
	if strings.TrimSpace(options.From) == "" {
		return RestoreResult{}, model.NewError(model.CodeInvalidInput, "app.restore",
			"--from requires a backup archive")
	}
	if !options.Yes {
		return RestoreResult{}, model.NewError(model.CodeInvalidInput, "app.restore",
			"restore replaces profile data; pass --yes to confirm")
	}
	from, err := filepath.Abs(options.From)
	if err != nil {
		return RestoreResult{}, model.WrapErrorf(model.CodeInvalidInput, "app.restore", err,
			"resolve backup %q", options.From)
	}
	info, err := os.Stat(from)
	if err != nil {
		if os.IsNotExist(err) {
			return RestoreResult{}, model.NewError(model.CodeNotFound, "app.restore",
				"backup archive does not exist: "+from)
		}
		return RestoreResult{}, model.WrapErrorf(model.CodeStore, "app.restore", err, "stat %s", from)
	}
	if !info.Mode().IsRegular() {
		return RestoreResult{}, model.NewError(model.CodeInvalidInput, "app.restore",
			"backup archive is not a regular file: "+from)
	}
	if err := paths.EnsureDirs(); err != nil {
		return RestoreResult{}, model.WrapError(model.CodeInternal, "app.restore", err)
	}
	lock, err := AcquireProfileLock(paths, options.Version)
	if err != nil {
		return RestoreResult{}, err
	}
	defer func() { _ = lock.Close() }()

	staging, err := os.MkdirTemp(paths.HomeDir, ".restore-*")
	if err != nil {
		return RestoreResult{}, model.WrapErrorf(model.CodeStore, "app.restore", err,
			"create restore staging directory")
	}
	defer func() { _ = os.RemoveAll(staging) }()

	var manifest BackupManifest
	encrypted, err := IsAgeEncrypted(from)
	if err != nil {
		return RestoreResult{}, model.WrapError(model.CodeStore, "app.restore", err)
	}
	if encrypted {
		if strings.TrimSpace(options.Identity) == "" {
			return RestoreResult{}, model.NewError(model.CodeInvalidInput, "app.restore",
				"--identity is required for an age-encrypted backup")
		}
		decrypted, err := os.CreateTemp("", "shelton-restore-*.tar.gz")
		if err != nil {
			return RestoreResult{}, model.WrapError(model.CodeStore, "app.restore", err)
		}
		decryptedPath := decrypted.Name()
		_ = decrypted.Close()
		defer func() { _ = os.Remove(decryptedPath) }()
		if err := decryptAgeFile(from, decryptedPath, options.Identity); err != nil {
			return RestoreResult{}, err
		}
		manifest, err = extractBackupArchive(ctx, decryptedPath, staging)
		if err != nil {
			return RestoreResult{}, err
		}
	} else if strings.TrimSpace(options.Identity) != "" {
		return RestoreResult{}, model.NewError(model.CodeInvalidInput, "app.restore",
			"--identity is only valid for an age-encrypted backup")
	} else {
		manifest, err = extractBackupArchive(ctx, from, staging)
		if err != nil {
			return RestoreResult{}, err
		}
	}
	if manifest.FormatVersion != BackupFormatVersion {
		return RestoreResult{}, model.NewError(model.CodeInvalidInput, "app.restore",
			fmt.Sprintf("unsupported backup format version %d", manifest.FormatVersion))
	}
	snapshot, err := sqlite.Inspect(ctx, filepath.Join(staging, backupDatabaseName))
	if err != nil {
		return RestoreResult{}, err
	}
	if manifest.SchemaVersion != snapshot.SchemaVersion {
		return RestoreResult{}, model.NewError(model.CodeInvalidInput, "app.restore",
			fmt.Sprintf("manifest schema %d does not match database schema %d",
				manifest.SchemaVersion, snapshot.SchemaVersion))
	}
	latestSchema, err := sqlite.LatestSchemaVersion()
	if err != nil {
		return RestoreResult{}, err
	}
	if snapshot.SchemaVersion > latestSchema {
		return RestoreResult{}, model.NewError(model.CodeInvalidInput, "app.restore",
			fmt.Sprintf("backup schema %d is newer than this build (%d); install a newer shelton",
				snapshot.SchemaVersion, latestSchema))
	}

	existing := make([]string, 0, len(backupManagedPaths)+2)
	for _, name := range []string{backupDatabaseName, "state.db-wal", "state.db-shm"} {
		if _, err := os.Lstat(filepath.Join(paths.HomeDir, name)); err == nil {
			existing = append(existing, name)
		}
	}
	for _, name := range backupManagedPaths {
		if name == backupDatabaseName {
			continue
		}
		if _, err := os.Lstat(filepath.Join(staging, name)); err == nil {
			if _, err := os.Lstat(filepath.Join(paths.HomeDir, name)); err == nil {
				existing = append(existing, name)
			}
		}
	}

	previousDir := ""
	moved := make([]string, 0, len(existing))
	if len(existing) > 0 {
		previousDir = filepath.Join(paths.HomeDir, "backups",
			"pre-restore-"+time.Now().UTC().Format("20060102T150405Z"))
		if err := os.MkdirAll(previousDir, 0o700); err != nil {
			return RestoreResult{}, model.WrapErrorf(model.CodeStore, "app.restore", err,
				"create pre-restore directory")
		}
		for _, name := range existing {
			if err := os.Rename(filepath.Join(paths.HomeDir, name), filepath.Join(previousDir, name)); err != nil {
				rollbackMoved(paths.HomeDir, previousDir, moved)
				return RestoreResult{}, model.WrapErrorf(model.CodeStore, "app.restore", err,
					"move existing %s aside", name)
			}
			moved = append(moved, name)
		}
	}

	restored := make([]string, 0, len(backupManagedPaths))
	for _, name := range backupManagedPaths {
		src := filepath.Join(staging, name)
		if _, err := os.Lstat(src); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			rollbackRestore(paths.HomeDir, previousDir, moved, restored)
			return RestoreResult{}, model.WrapErrorf(model.CodeStore, "app.restore", err,
				"inspect staged %s", name)
		}
		if err := os.Rename(src, filepath.Join(paths.HomeDir, name)); err != nil {
			rollbackRestore(paths.HomeDir, previousDir, moved, restored)
			return RestoreResult{}, model.WrapErrorf(model.CodeStore, "app.restore", err,
				"install restored %s", name)
		}
		restored = append(restored, name)
	}
	if len(restored) == 0 {
		rollbackRestore(paths.HomeDir, previousDir, moved, restored)
		return RestoreResult{}, model.NewError(model.CodeInvalidInput, "app.restore",
			"backup archive contains no restorable profile files")
	}
	return RestoreResult{
		Restored:      restored,
		PreviousData:  previousDir,
		SchemaVersion: snapshot.SchemaVersion,
	}, nil
}

func ensureBackupOutputAllowed(paths config.Paths, out string) error {
	protected := []string{
		paths.StateDB(),
		paths.StateDB() + "-wal",
		paths.StateDB() + "-shm",
		paths.ConfigFile(),
		paths.EnvFile(),
		filepath.Join(paths.HomeDir, "SOUL.md"),
		paths.MemoriesDir(),
		paths.SkillsDir(),
		paths.SkillBundlesDir(),
	}
	for _, candidate := range protected {
		if pathContains(candidate, out) || pathContains(out, candidate) {
			return model.NewError(model.CodeInvalidInput, "app.backup",
				"refusing to write a backup inside profile data: "+out)
		}
	}
	return nil
}

func pathContains(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func writeBackupArchive(ctx context.Context, archivePath string, manifest []byte, snapshotPath string, snapshotSize int64, paths config.Paths) error {
	file, err := os.OpenFile(archivePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return model.WrapErrorf(model.CodeStore, "app.backup", err, "create archive")
	}
	success := false
	defer func() {
		if !success {
			_ = file.Close()
			_ = os.Remove(archivePath)
		}
	}()

	gzipWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzipWriter)
	fail := func(err error) error {
		_ = tarWriter.Close()
		_ = gzipWriter.Close()
		return err
	}
	if err := writeTarBytes(tarWriter, backupManifestName, manifest, 0o600); err != nil {
		return fail(model.WrapError(model.CodeStore, "app.backup", err))
	}
	if err := writeTarFile(tarWriter, snapshotPath, backupDatabaseName, snapshotSize); err != nil {
		return fail(err)
	}
	for _, item := range []struct {
		path string
		name string
	}{
		{paths.ConfigFile(), "config.yaml"},
		{filepath.Join(paths.HomeDir, "SOUL.md"), "SOUL.md"},
	} {
		if err := writeTarOptionalFile(tarWriter, item.path, item.name); err != nil {
			return fail(err)
		}
	}
	for _, dir := range []struct {
		path string
		name string
	}{
		{paths.MemoriesDir(), "memories"},
		{paths.AttachmentsDir(), "attachments"},
		{paths.SkillsDir(), "skills"},
		{paths.SkillBundlesDir(), "skill-bundles"},
	} {
		if err := writeTarTree(ctx, tarWriter, dir.path, dir.name); err != nil {
			return fail(err)
		}
	}
	if err := tarWriter.Close(); err != nil {
		_ = gzipWriter.Close()
		return model.WrapError(model.CodeStore, "app.backup", err)
	}
	if err := gzipWriter.Close(); err != nil {
		return model.WrapError(model.CodeStore, "app.backup", err)
	}
	if err := file.Sync(); err != nil {
		return model.WrapError(model.CodeStore, "app.backup", err)
	}
	if err := file.Close(); err != nil {
		return model.WrapError(model.CodeStore, "app.backup", err)
	}
	success = true
	return nil
}

func writeTarBytes(writer *tar.Writer, name string, data []byte, mode int64) error {
	header := &tar.Header{
		Name:     name,
		Mode:     mode,
		Size:     int64(len(data)),
		Typeflag: tar.TypeReg,
		ModTime:  time.Now().UTC(),
	}
	if err := writer.WriteHeader(header); err != nil {
		return err
	}
	_, err := writer.Write(data)
	return err
}

func writeTarOptionalFile(writer *tar.Writer, src, name string) error {
	info, err := os.Lstat(src)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return model.WrapErrorf(model.CodeStore, "app.backup", err, "stat %s", src)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil
	}
	return writeTarFile(writer, src, name, info.Size())
}

func writeTarFile(writer *tar.Writer, src, name string, size int64) error {
	if err := checkBackupFileSize(size); err != nil {
		return err
	}
	file, err := os.Open(src)
	if err != nil {
		return model.WrapErrorf(model.CodeStore, "app.backup", err, "open %s", src)
	}
	defer func() { _ = file.Close() }()
	header := &tar.Header{
		Name:     name,
		Mode:     0o600,
		Size:     size,
		Typeflag: tar.TypeReg,
		ModTime:  time.Now().UTC(),
	}
	if err := writer.WriteHeader(header); err != nil {
		return model.WrapError(model.CodeStore, "app.backup", err)
	}
	written, err := io.CopyN(writer, file, size)
	if err != nil {
		return model.WrapErrorf(model.CodeStore, "app.backup", err, "archive %s", name)
	}
	if written != size {
		return model.NewError(model.CodeStore, "app.backup",
			fmt.Sprintf("short read while archiving %s", name))
	}
	return nil
}

func writeTarTree(ctx context.Context, writer *tar.Writer, root, name string) error {
	info, err := os.Lstat(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return model.WrapErrorf(model.CodeStore, "app.backup", err, "stat %s", root)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil
	}
	if err := writer.WriteHeader(&tar.Header{
		Name:     name + "/",
		Mode:     0o700,
		Typeflag: tar.TypeDir,
		ModTime:  time.Now().UTC(),
	}); err != nil {
		return model.WrapError(model.CodeStore, "app.backup", err)
	}
	return filepath.WalkDir(root, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return model.WrapErrorf(model.CodeStore, "app.backup", walkErr, "walk %s", root)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(root, current)
		if err != nil {
			return model.WrapError(model.CodeStore, "app.backup", err)
		}
		if rel == "." {
			return nil
		}
		base := entry.Name()
		if strings.HasPrefix(base, ".env") {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			if base == ".git" || base == "node_modules" {
				return filepath.SkipDir
			}
			archiveName := path.Join(name, filepath.ToSlash(rel))
			if archiveName == path.Join("skills", ".hub", "quarantine") {
				return filepath.SkipDir
			}
			return writer.WriteHeader(&tar.Header{
				Name:     archiveName + "/",
				Mode:     0o700,
				Typeflag: tar.TypeDir,
				ModTime:  time.Now().UTC(),
			})
		}
		info, err := entry.Info()
		if err != nil {
			return model.WrapErrorf(model.CodeStore, "app.backup", err, "stat %s", current)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if strings.HasSuffix(base, ".db-wal") || strings.HasSuffix(base, ".db-shm") {
			return nil
		}
		return writeTarFile(writer, current, path.Join(name, filepath.ToSlash(rel)), info.Size())
	})
}

func checkBackupFileSize(size int64) error {
	if size < 0 {
		return model.NewError(model.CodeStore, "app.backup", "negative file size in backup")
	}
	if size > backupMaxFileBytes {
		return model.NewError(model.CodeStore, "app.backup",
			fmt.Sprintf("profile file is too large to back up (%d bytes)", size))
	}
	return nil
}

func extractBackupArchive(ctx context.Context, archivePath, staging string) (BackupManifest, error) {
	file, err := os.Open(archivePath)
	if err != nil {
		return BackupManifest{}, model.WrapErrorf(model.CodeStore, "app.restore", err,
			"open backup archive")
	}
	defer func() { _ = file.Close() }()
	gzipReader, err := gzip.NewReader(file)
	if err != nil {
		return BackupManifest{}, model.WrapErrorf(model.CodeInvalidInput, "app.restore", err,
			"backup is not a gzip archive")
	}
	defer func() { _ = gzipReader.Close() }()
	reader := tar.NewReader(gzipReader)

	entries := 0
	var total int64
	var manifest *BackupManifest
	haveDatabase := false
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return BackupManifest{}, model.WrapErrorf(model.CodeInvalidInput, "app.restore", err,
				"read backup archive")
		}
		if err := ctx.Err(); err != nil {
			return BackupManifest{}, err
		}
		entries++
		if entries > backupMaxEntries {
			return BackupManifest{}, model.NewError(model.CodeInvalidInput, "app.restore",
				"backup archive has too many entries")
		}
		name, ok := cleanBackupEntryName(header.Name)
		if !ok || !allowedBackupEntry(name) {
			return BackupManifest{}, model.NewError(model.CodeInvalidInput, "app.restore",
				"unsafe or unsupported backup entry: "+header.Name)
		}
		if header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeDir {
			return BackupManifest{}, model.NewError(model.CodeInvalidInput, "app.restore",
				"unsupported backup entry type for: "+header.Name)
		}
		target := filepath.Join(staging, filepath.FromSlash(name))
		if !pathContains(staging, target) {
			return BackupManifest{}, model.NewError(model.CodeInvalidInput, "app.restore",
				"backup entry escapes the profile: "+header.Name)
		}
		if header.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(target, 0o700); err != nil {
				return BackupManifest{}, model.WrapErrorf(model.CodeStore, "app.restore", err,
					"create directory %s", name)
			}
			continue
		}
		if header.Size < 0 || header.Size > backupMaxFileBytes {
			return BackupManifest{}, model.NewError(model.CodeInvalidInput, "app.restore",
				fmt.Sprintf("backup entry is too large: %s", header.Name))
		}
		total += header.Size
		if total > backupMaxArchiveBytes {
			return BackupManifest{}, model.NewError(model.CodeInvalidInput, "app.restore",
				"backup archive expands beyond the size limit")
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return BackupManifest{}, model.WrapErrorf(model.CodeStore, "app.restore", err,
				"create directory for %s", name)
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return BackupManifest{}, model.WrapErrorf(model.CodeStore, "app.restore", err,
				"create %s", name)
		}
		written, copyErr := io.CopyN(out, reader, header.Size)
		closeErr := out.Close()
		if copyErr != nil {
			_ = os.Remove(target)
			return BackupManifest{}, model.WrapErrorf(model.CodeInvalidInput, "app.restore", copyErr,
				"extract %s", name)
		}
		if closeErr != nil {
			_ = os.Remove(target)
			return BackupManifest{}, model.WrapErrorf(model.CodeStore, "app.restore", closeErr,
				"close %s", name)
		}
		if written != header.Size {
			_ = os.Remove(target)
			return BackupManifest{}, model.NewError(model.CodeInvalidInput, "app.restore",
				"short read while extracting "+name)
		}
		if name == backupDatabaseName {
			haveDatabase = true
		}
		if name == backupManifestName {
			if header.Size > 1<<20 {
				return BackupManifest{}, model.NewError(model.CodeInvalidInput, "app.restore",
					"backup manifest is too large")
			}
			data, err := os.ReadFile(target)
			if err != nil {
				return BackupManifest{}, model.WrapErrorf(model.CodeStore, "app.restore", err,
					"read backup manifest")
			}
			var decoded BackupManifest
			if err := json.Unmarshal(data, &decoded); err != nil {
				return BackupManifest{}, model.WrapErrorf(model.CodeInvalidInput, "app.restore", err,
					"decode backup manifest")
			}
			manifest = &decoded
		}
	}
	if manifest == nil {
		return BackupManifest{}, model.NewError(model.CodeInvalidInput, "app.restore",
			"backup archive has no manifest")
	}
	if !haveDatabase {
		return BackupManifest{}, model.NewError(model.CodeInvalidInput, "app.restore",
			"backup archive has no state.db")
	}
	return *manifest, nil
}

func cleanBackupEntryName(name string) (string, bool) {
	if name == "" || strings.Contains(name, "\\") || strings.HasPrefix(name, "/") {
		return "", false
	}
	trimmed := strings.TrimSuffix(name, "/")
	if trimmed == "" {
		return "", false
	}
	cleaned := path.Clean(trimmed)
	if cleaned == "." || cleaned != trimmed || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false
	}
	for _, part := range strings.Split(cleaned, "/") {
		if strings.HasPrefix(part, ".env") {
			return "", false
		}
	}
	return cleaned, true
}

func allowedBackupEntry(name string) bool {
	switch name {
	case backupManifestName, backupDatabaseName, "config.yaml", "SOUL.md",
		"memories", "attachments", "skills", "skill-bundles":
		return true
	}
	for _, prefix := range []string{"memories/", "attachments/", "skills/", "skill-bundles/"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func rollbackRestore(home, previousDir string, moved, restored []string) {
	for i := len(restored) - 1; i >= 0; i-- {
		_ = os.RemoveAll(filepath.Join(home, restored[i]))
	}
	rollbackMoved(home, previousDir, moved)
}

func rollbackMoved(home, previousDir string, moved []string) {
	if previousDir == "" {
		return
	}
	for i := len(moved) - 1; i >= 0; i-- {
		_ = os.Rename(filepath.Join(previousDir, moved[i]), filepath.Join(home, moved[i]))
	}
}
