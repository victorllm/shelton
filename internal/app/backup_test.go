package app

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

func TestBackupAndRestoreProfile(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	seedBackupProfile(t, home)
	backupPath := filepath.Join(t.TempDir(), "profile.tar.gz")

	result, err := BackupCLI(ctx, BackupOptions{
		Home:    home,
		Version: "test-version",
		Out:     backupPath,
	})
	if err != nil {
		t.Fatalf("BackupCLI() error = %v", err)
	}
	if result.SizeBytes <= 0 || result.SchemaVersion == 0 {
		t.Fatalf("BackupCLI() result = %#v", result)
	}
	if info, err := os.Stat(backupPath); err != nil {
		t.Fatalf("stat backup: %v", err)
	} else if info.Mode().Perm() != 0o600 {
		t.Errorf("backup mode = %o, want 600", info.Mode().Perm())
	}

	entries, content := readBackupEntries(t, backupPath)
	for _, want := range []string{
		"manifest.json", "state.db", "config.yaml", "SOUL.md",
		"memories/", "memories/MEMORY.md",
		"skills/", "skills/demo/SKILL.md",
		"skill-bundles/", "skill-bundles/demo.yaml",
		"attachments/", "attachments/att_test",
	} {
		if _, ok := entries[want]; !ok {
			t.Errorf("backup missing %q; entries = %v", want, entryNames(entries))
		}
	}
	for _, excluded := range []string{".env", ".env.example", "state.db-wal", "state.db-shm"} {
		if _, ok := entries[excluded]; ok {
			t.Errorf("backup unexpectedly contains %q", excluded)
		}
	}
	var manifest BackupManifest
	if err := json.Unmarshal(content["manifest.json"], &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	if manifest.FormatVersion != backupFormatVersion || manifest.Profile != "default" ||
		manifest.SheltonVersion != "test-version" || manifest.SchemaVersion != result.SchemaVersion {
		t.Errorf("manifest = %#v", manifest)
	}
	target := t.TempDir()
	if err := os.WriteFile(filepath.Join(target, ".env"), []byte("TARGET_SECRET=keep\n"), 0o600); err != nil {
		t.Fatalf("write target .env: %v", err)
	}
	restore, err := RestoreCLI(ctx, RestoreOptions{
		Home: target,
		From: backupPath,
		Yes:  true,
	})
	if err != nil {
		t.Fatalf("RestoreCLI() error = %v", err)
	}
	if restore.SchemaVersion != result.SchemaVersion {
		t.Errorf("restore schema = %d, want %d", restore.SchemaVersion, result.SchemaVersion)
	}
	if len(restore.Restored) == 0 {
		t.Error("restore returned no restored paths")
	}
	if restore.PreviousData != "" {
		// EnsureDirs creates empty managed directories, which are moved aside
		// even though the target had no real profile data.
		if _, err := os.Stat(filepath.Join(restore.PreviousData, "state.db")); !os.IsNotExist(err) {
			t.Errorf("fresh target previous data contains state.db: %v", err)
		}
	}

	env, err := os.ReadFile(filepath.Join(target, ".env"))
	if err != nil {
		t.Fatalf("read target .env: %v", err)
	}
	if string(env) != "TARGET_SECRET=keep\n" {
		t.Errorf("target .env = %q, want it preserved", env)
	}
	for _, file := range []string{"config.yaml", "SOUL.md", "memories/MEMORY.md", "skills/demo/SKILL.md", "skill-bundles/demo.yaml", "attachments/att_test"} {
		if _, err := os.Stat(filepath.Join(target, file)); err != nil {
			t.Errorf("restored %s: %v", file, err)
		}
	}
	info, err := os.Stat(filepath.Join(target, "state.db"))
	if err != nil {
		t.Fatalf("stat restored state.db: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("restored state.db mode = %o, want 600", info.Mode().Perm())
	}
	store, err := sqlite.OpenReadOnly(ctx, filepath.Join(target, "state.db"))
	if err != nil {
		t.Fatalf("OpenReadOnly() error = %v", err)
	}
	defer func() { _ = store.Close() }()
	messages, err := store.Messages(ctx, "sess-backup")
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if len(messages) != 1 || messages[0].Text() != "backup history" {
		t.Errorf("restored messages = %#v", messages)
	}
}

func TestRestoreMovesExistingDataAside(t *testing.T) {
	ctx := context.Background()
	source := t.TempDir()
	seedBackupProfile(t, source)
	backupPath := filepath.Join(t.TempDir(), "profile.tar.gz")
	if _, err := BackupCLI(ctx, BackupOptions{Home: source, Version: "test", Out: backupPath}); err != nil {
		t.Fatalf("BackupCLI() error = %v", err)
	}

	target := t.TempDir()
	seedBackupProfile(t, target)
	if err := os.WriteFile(filepath.Join(target, "config.yaml"), []byte("config_version: 1\nprofile: default\n"), 0o600); err != nil {
		t.Fatalf("write target config: %v", err)
	}
	restore, err := RestoreCLI(ctx, RestoreOptions{Home: target, From: backupPath, Yes: true})
	if err != nil {
		t.Fatalf("RestoreCLI() error = %v", err)
	}
	if restore.PreviousData == "" {
		t.Fatal("restore did not report previous data")
	}
	for _, name := range []string{"state.db", "config.yaml"} {
		if _, err := os.Stat(filepath.Join(restore.PreviousData, name)); err != nil {
			t.Errorf("previous %s: %v", name, err)
		}
	}
	if !strings.Contains(restore.PreviousData, "pre-restore-") {
		t.Errorf("previous data path = %q, want backups/pre-restore-*", restore.PreviousData)
	}
}

func TestRestoreRequiresConfirmation(t *testing.T) {
	home := t.TempDir()
	entry := filepath.Join(t.TempDir(), "backup.tar.gz")
	writeBackupArchiveForTest(t, entry, map[string][]byte{
		"manifest.json": []byte(`{"format_version":1,"schema_version":1}`),
		"state.db":      []byte("not used"),
	})
	if _, err := RestoreCLI(context.Background(), RestoreOptions{Home: home, From: entry}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("RestoreCLI() error = %v, want INVALID_INPUT", err)
	}
	if _, err := os.Stat(filepath.Join(home, "state.db")); !os.IsNotExist(err) {
		t.Errorf("state.db was created without confirmation: %v", err)
	}
}

func TestRestoreRejectsTraversalAndCorruptDatabase(t *testing.T) {
	ctx := context.Background()
	traversal := filepath.Join(t.TempDir(), "traversal.tar.gz")
	writeBackupArchiveForTest(t, traversal, map[string][]byte{
		"manifest.json": []byte(`{"format_version":1,"schema_version":1}`),
		"../escape":     []byte("escape"),
	})
	home := t.TempDir()
	if _, err := RestoreCLI(ctx, RestoreOptions{Home: home, From: traversal, Yes: true}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("RestoreCLI(traversal) error = %v, want INVALID_INPUT", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(home), "escape")); !os.IsNotExist(err) {
		t.Errorf("traversal entry escaped the profile: %v", err)
	}

	corrupt := filepath.Join(t.TempDir(), "corrupt.tar.gz")
	writeBackupArchiveForTest(t, corrupt, map[string][]byte{
		"manifest.json": []byte(`{"format_version":1,"schema_version":1}`),
		"state.db":      []byte("definitely not a sqlite database"),
	})
	home = t.TempDir()
	if _, err := RestoreCLI(ctx, RestoreOptions{Home: home, From: corrupt, Yes: true}); err == nil {
		t.Fatal("RestoreCLI(corrupt) succeeded")
	}
	if _, err := os.Stat(filepath.Join(home, "state.db")); !os.IsNotExist(err) {
		t.Errorf("corrupt restore installed state.db: %v", err)
	}
}

func TestRestoreRejectsMalformedManagedEntries(t *testing.T) {
	ctx := context.Background()
	source := t.TempDir()
	seedBackupProfile(t, source)
	backupPath := filepath.Join(t.TempDir(), "profile.tar.gz")
	if _, err := BackupCLI(ctx, BackupOptions{Home: source, Version: "test", Out: backupPath}); err != nil {
		t.Fatalf("BackupCLI() error = %v", err)
	}
	_, content := readBackupEntries(t, backupPath)

	tests := []struct {
		name   string
		mutate func(map[string][]byte)
	}{
		{
			name: "file used as directory",
			mutate: func(entries map[string][]byte) {
				entries["config.yaml/evil"] = []byte("escape")
			},
		},
		{
			name: "env nested in managed directory",
			mutate: func(entries map[string][]byte) {
				entries["memories/.env"] = []byte("SECRET=x")
			},
		},
		{
			name: "manifest schema mismatch",
			mutate: func(entries map[string][]byte) {
				entries["manifest.json"] = []byte(`{"format_version":1,"schema_version":999}`)
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			entries := make(map[string][]byte, len(content)+1)
			for name, body := range content {
				entries[name] = body
			}
			test.mutate(entries)
			archive := filepath.Join(t.TempDir(), "malformed.tar.gz")
			writeBackupArchiveForTest(t, archive, entries)
			home := t.TempDir()
			if _, err := RestoreCLI(ctx, RestoreOptions{Home: home, From: archive, Yes: true}); !model.IsCode(err, model.CodeInvalidInput) {
				t.Errorf("RestoreCLI() error = %v, want INVALID_INPUT", err)
			}
			if _, err := os.Stat(filepath.Join(home, "state.db")); !os.IsNotExist(err) {
				t.Errorf("malformed restore installed state.db: %v", err)
			}
		})
	}
}

func TestRestoreRejectsNewerSchema(t *testing.T) {
	ctx := context.Background()
	source := t.TempDir()
	seedBackupProfile(t, source)
	backupPath := filepath.Join(t.TempDir(), "profile.tar.gz")
	if _, err := BackupCLI(ctx, BackupOptions{Home: source, Version: "test", Out: backupPath}); err != nil {
		t.Fatalf("BackupCLI() error = %v", err)
	}
	_, content := readBackupEntries(t, backupPath)
	dbPath := filepath.Join(t.TempDir(), "state.db")
	if err := os.WriteFile(dbPath, content["state.db"], 0o600); err != nil {
		t.Fatalf("write state.db: %v", err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open() error = %v", err)
	}
	if _, err := db.Exec("PRAGMA user_version = 999"); err != nil {
		_ = db.Close()
		t.Fatalf("set user_version: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	newer, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("read future db: %v", err)
	}
	content["state.db"] = newer
	content["manifest.json"] = []byte(`{"format_version":1,"schema_version":999}`)
	archive := filepath.Join(t.TempDir(), "future.tar.gz")
	writeBackupArchiveForTest(t, archive, content)
	home := t.TempDir()
	if _, err := RestoreCLI(ctx, RestoreOptions{Home: home, From: archive, Yes: true}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("RestoreCLI(newer schema) error = %v, want INVALID_INPUT", err)
	}
}

func TestBackupRequiresProfileLockAndSafeOutput(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	seedBackupProfile(t, home)
	paths, err := config.ResolvePaths(config.PathOptions{Home: home})
	if err != nil {
		t.Fatalf("ResolvePaths() error = %v", err)
	}
	lock, err := acquireProfileLock(paths, "test")
	if err != nil {
		t.Fatalf("acquireProfileLock() error = %v", err)
	}
	if _, err := BackupCLI(ctx, BackupOptions{Home: home, Out: filepath.Join(t.TempDir(), "locked.tar.gz")}); err == nil {
		t.Error("BackupCLI() succeeded while the profile was locked")
	}
	if err := lock.Close(); err != nil {
		t.Fatalf("close lock: %v", err)
	}

	insideHome := filepath.Join(home, "memories", "backup.tar.gz")
	if _, err := BackupCLI(ctx, BackupOptions{Home: home, Out: insideHome}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("BackupCLI(inside profile) error = %v, want INVALID_INPUT", err)
	}
	if _, err := os.Stat(insideHome); !os.IsNotExist(err) {
		t.Errorf("unsafe backup output was created: %v", err)
	}
}

func TestBackupForceReplacesOutput(t *testing.T) {
	home := t.TempDir()
	seedBackupProfile(t, home)
	out := filepath.Join(t.TempDir(), "backup.tar.gz")
	if _, err := BackupCLI(context.Background(), BackupOptions{Home: home, Out: out}); err != nil {
		t.Fatalf("first BackupCLI() error = %v", err)
	}
	if _, err := BackupCLI(context.Background(), BackupOptions{Home: home, Out: out}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("BackupCLI(existing) error = %v, want INVALID_INPUT", err)
	}
	if _, err := BackupCLI(context.Background(), BackupOptions{Home: home, Out: out, Force: true}); err != nil {
		t.Errorf("BackupCLI(--force) error = %v", err)
	}
}

func seedBackupProfile(t *testing.T, home string) {
	t.Helper()
	paths, err := config.ResolvePaths(config.PathOptions{Home: home})
	if err != nil {
		t.Fatalf("ResolvePaths() error = %v", err)
	}
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs() error = %v", err)
	}
	files := map[string]string{
		"config.yaml":             "config_version: 1\nprofile: default\n",
		".env":                    "SHELTON_TEST_SECRET=do-not-back-up\n",
		"SOUL.md":                 "Be careful and verify facts.\n",
		"memories/MEMORY.md":      "profile memory\n",
		"skills/demo/SKILL.md":    "---\nname: demo\ndescription: demo skill\n---\nbody\n",
		"skill-bundles/demo.yaml": "aliases:\n  demo: [demo]\n",
		"attachments/att_test":    "attachment bytes",
	}
	for name, body := range files {
		path := filepath.Join(home, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", name, err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	store, err := sqlite.Open(context.Background(), paths.StateDB())
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	now := time.Unix(1_700_000_000, 0).UTC()
	if err := store.CreateConversation(context.Background(), model.Conversation{
		ID:        "conv-backup",
		Kind:      model.ConversationCLI,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateConversation() error = %v", err)
	}
	if err := store.CreateSession(context.Background(), model.Session{
		ID:             "sess-backup",
		ConversationID: "conv-backup",
		Source:         model.SourceCLI,
		Model:          "test-model",
		Status:         model.SessionActive,
		StartedAt:      now,
	}); err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	if _, err := store.AppendMessage(context.Background(), "sess-backup", model.UserMessage("backup history")); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
}

func readBackupEntries(t *testing.T, archivePath string) (map[string]tar.Header, map[string][]byte) {
	t.Helper()
	file, err := os.Open(archivePath)
	if err != nil {
		t.Fatalf("open archive: %v", err)
	}
	defer func() { _ = file.Close() }()
	gzipReader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer func() { _ = gzipReader.Close() }()
	reader := tar.NewReader(gzipReader)
	headers := map[string]tar.Header{}
	content := map[string][]byte{}
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}
		headers[header.Name] = *header
		if header.Typeflag == tar.TypeReg {
			data, err := io.ReadAll(reader)
			if err != nil {
				t.Fatalf("read %s: %v", header.Name, err)
			}
			content[header.Name] = data
		}
	}
	return headers, content
}

func entryNames(headers map[string]tar.Header) []string {
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}
	return names
}

func writeBackupArchiveForTest(t *testing.T, archivePath string, entries map[string][]byte) {
	t.Helper()
	file, err := os.Create(archivePath)
	if err != nil {
		t.Fatalf("create archive: %v", err)
	}
	gzipWriter := gzip.NewWriter(file)
	writer := tar.NewWriter(gzipWriter)
	for name, body := range entries {
		header := &tar.Header{
			Name:     name,
			Mode:     0o600,
			Size:     int64(len(body)),
			Typeflag: tar.TypeReg,
			ModTime:  time.Unix(1_700_000_000, 0).UTC(),
		}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatalf("write header %s: %v", name, err)
		}
		if _, err := writer.Write(body); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close archive: %v", err)
	}
}

func TestEncryptedBackupAndRestore(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	seedBackupProfile(t, home)
	identity := filepath.Join(t.TempDir(), "age-identity.txt")
	recipient, err := GenerateAgeIdentity(identity)
	if err != nil {
		t.Fatalf("GenerateAgeIdentity: %v", err)
	}
	archive := filepath.Join(t.TempDir(), "profile.tar.gz.age")
	result, err := BackupCLI(ctx, BackupOptions{
		Home: home, Version: "test-version", Out: archive, EncryptRecipient: recipient,
	})
	if err != nil {
		t.Fatalf("BackupCLI encrypted: %v", err)
	}
	if !result.Encrypted {
		t.Fatal("backup result did not report encryption")
	}
	encrypted, err := isAgeEncrypted(archive)
	if err != nil || !encrypted {
		t.Fatalf("archive is not age encrypted: %v", err)
	}
	target := t.TempDir()
	if _, err := RestoreCLI(ctx, RestoreOptions{
		Home: target, From: archive, Yes: true, Identity: identity,
	}); err != nil {
		t.Fatalf("RestoreCLI encrypted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(target, "memories", "MEMORY.md")); err != nil {
		t.Fatalf("restored memory missing: %v", err)
	}
	if _, err := RestoreCLI(ctx, RestoreOptions{
		Home: t.TempDir(), From: archive, Yes: true,
	}); err == nil {
		t.Fatal("restore without identity succeeded")
	}
	tampered := filepath.Join(t.TempDir(), "tampered.tar.gz.age")
	raw, err := os.ReadFile(archive)
	if err != nil {
		t.Fatalf("read archive: %v", err)
	}
	raw[len(raw)-1] ^= 0xff
	if err := os.WriteFile(tampered, raw, 0o600); err != nil {
		t.Fatalf("write tampered archive: %v", err)
	}
	if _, err := RestoreCLI(ctx, RestoreOptions{
		Home: t.TempDir(), From: tampered, Yes: true, Identity: identity,
	}); err == nil {
		t.Fatal("tampered encrypted backup restored")
	}
}
