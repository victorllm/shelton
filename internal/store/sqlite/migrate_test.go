package sqlite

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"shelton/internal/model"
)

func TestLoadMigrations(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}
	if len(migrations) == 0 {
		t.Fatal("expected at least one migration")
	}
	if migrations[0].version != 1 {
		t.Errorf("first migration version = %d, want 1", migrations[0].version)
	}
	if migrations[0].name != "0001_init.sql" {
		t.Errorf("first migration name = %q, want 0001_init.sql", migrations[0].name)
	}
	for i := 1; i < len(migrations); i++ {
		if migrations[i].version <= migrations[i-1].version {
			t.Errorf("migrations are not strictly ordered at index %d", i)
		}
	}
}

func TestMigrationsAreIdempotent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	conversation := model.Conversation{
		ID:        "conv-1",
		Kind:      model.ConversationCLI,
		CreatedAt: time.Unix(1_700_000_000, 0).UTC(),
	}

	first, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	if err := first.CreateConversation(ctx, conversation); err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("first close: %v", err)
	}

	second, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("second open: %v", err)
	}
	defer func() {
		if err := second.Close(); err != nil {
			t.Errorf("second close: %v", err)
		}
	}()

	version, err := second.schemaVersion(ctx)
	if err != nil {
		t.Fatalf("schema version: %v", err)
	}
	latest, err := LatestSchemaVersion()
	if err != nil {
		t.Fatalf("latest schema version: %v", err)
	}
	if version != latest {
		t.Errorf("schema version = %d, want %d", version, latest)
	}
	loaded, err := second.GetConversation(ctx, "conv-1")
	if err != nil {
		t.Fatalf("load conversation after reopen: %v", err)
	}
	if loaded.ID != conversation.ID {
		t.Errorf("conversation id = %q, want %q", loaded.ID, conversation.ID)
	}

	backups, err := filepath.Glob(filepath.Join(filepath.Dir(path), "*.bak-*"))
	if err != nil {
		t.Fatalf("glob backups: %v", err)
	}
	if len(backups) != 0 {
		t.Errorf("unexpected backups on idempotent open: %v", backups)
	}
}

func TestApplyMigrationsBacksUpBeforeUpgrade(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sql.Open(driverName, dataSourceName(path))
	if err != nil {
		t.Fatalf("open raw database: %v", err)
	}
	defer db.Close()

	if _, err := ensureSchemaVersion(ctx, db); err != nil {
		t.Fatalf("ensure schema version: %v", err)
	}
	first := migration{
		version: 1,
		name:    "0001_test.sql",
		sql:     `CREATE TABLE foo (id INTEGER PRIMARY KEY, value TEXT);`,
	}
	if _, err := applyMigrations(ctx, db, path, []migration{first}, 0); err != nil {
		t.Fatalf("apply first migration: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO foo(value) VALUES('before-upgrade')`); err != nil {
		t.Fatalf("insert row: %v", err)
	}

	second := migration{
		version: 2,
		name:    "0002_test.sql",
		sql:     `ALTER TABLE foo ADD COLUMN extra TEXT;`,
	}
	backupPath, err := applyMigrations(ctx, db, path, []migration{first, second}, 1)
	if err != nil {
		t.Fatalf("apply second migration: %v", err)
	}
	if backupPath == "" {
		t.Fatal("expected a pre-migration backup")
	}

	info, err := os.Stat(backupPath)
	if err != nil {
		t.Fatalf("stat backup: %v", err)
	}
	if runtime.GOOS != "windows" {
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("backup permissions = %o, want 600", perm)
		}
	}

	backup, err := sql.Open(driverName, dataSourceName(backupPath))
	if err != nil {
		t.Fatalf("open backup: %v", err)
	}
	defer backup.Close()
	var value string
	if err := backup.QueryRowContext(ctx, `SELECT value FROM foo`).Scan(&value); err != nil {
		t.Fatalf("read backup row: %v", err)
	}
	if value != "before-upgrade" {
		t.Errorf("backup value = %q, want before-upgrade", value)
	}

	var version int
	if err := db.QueryRowContext(ctx, `SELECT version FROM schema_version`).Scan(&version); err != nil {
		t.Fatalf("read version: %v", err)
	}
	if version != 2 {
		t.Errorf("version after upgrade = %d, want 2", version)
	}
}

func TestFailedMigrationRollsBack(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sql.Open(driverName, dataSourceName(path))
	if err != nil {
		t.Fatalf("open raw database: %v", err)
	}
	defer db.Close()

	if _, err := ensureSchemaVersion(ctx, db); err != nil {
		t.Fatalf("ensure schema version: %v", err)
	}
	migrations := []migration{
		{version: 1, name: "0001_ok.sql", sql: `CREATE TABLE foo (id INTEGER PRIMARY KEY);`},
		{version: 2, name: "0002_broken.sql", sql: `CREATE TABLE bar (id INTEGER PRIMARY KEY,;`},
	}
	if _, err := applyMigrations(ctx, db, path, migrations, 0); err == nil {
		t.Fatal("expected broken migration to fail")
	}

	var version int
	if err := db.QueryRowContext(ctx, `SELECT version FROM schema_version`).Scan(&version); err != nil {
		t.Fatalf("read version: %v", err)
	}
	if version != 1 {
		t.Errorf("version = %d, want 1 after failed second migration", version)
	}
	var count int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE name = 'bar'`).Scan(&count); err != nil {
		t.Fatalf("look up bar: %v", err)
	}
	if count != 0 {
		t.Error("failed migration left table bar behind")
	}
}

func TestApplyMigrationsRejectsNewerVersion(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sql.Open(driverName, dataSourceName(path))
	if err != nil {
		t.Fatalf("open raw database: %v", err)
	}
	defer db.Close()

	_, err = applyMigrations(ctx, db, path, []migration{{version: 1, name: "0001_test.sql", sql: ""}}, 5)
	if !model.IsCode(err, model.CodeStore) {
		t.Fatalf("error = %v, want store error", err)
	}
}
