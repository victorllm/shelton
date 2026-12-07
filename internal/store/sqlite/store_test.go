package sqlite

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"shelton/internal/model"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	store, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	return store
}

func TestOpenConfiguresPragmas(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()

	var journalMode string
	if err := store.db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&journalMode); err != nil {
		t.Fatalf("read journal_mode: %v", err)
	}
	if journalMode != "wal" {
		t.Errorf("journal_mode = %q, want wal", journalMode)
	}

	var foreignKeys int
	if err := store.db.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil {
		t.Fatalf("read foreign_keys: %v", err)
	}
	if foreignKeys != 1 {
		t.Errorf("foreign_keys = %d, want 1", foreignKeys)
	}

	var busyTimeout int
	if err := store.db.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&busyTimeout); err != nil {
		t.Fatalf("read busy_timeout: %v", err)
	}
	if busyTimeout != busyTimeoutMS {
		t.Errorf("busy_timeout = %d, want %d", busyTimeout, busyTimeoutMS)
	}

	var synchronous int
	if err := store.db.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&synchronous); err != nil {
		t.Fatalf("read synchronous: %v", err)
	}
	if synchronous != 1 { // NORMAL
		t.Errorf("synchronous = %d, want 1 (NORMAL)", synchronous)
	}
}

func TestOpenCreatesSchema(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()

	version, err := store.schemaVersion(ctx)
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

	for _, table := range []string{
		"conversations", "sessions", "session_bindings", "messages",
		"messages_fts", "messages_fts_trigram", "state_meta", "schema_version",
		"cron_jobs", "cron_runs", "subagent_jobs", "usage_events", "approvals",
		"tool_audit", "session_queue",
	} {
		var count int
		err := store.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE name = ? AND type IN ('table', 'view')`, table).Scan(&count)
		if err != nil {
			t.Fatalf("look up table %s: %v", table, err)
		}
		if count != 1 {
			t.Errorf("table %s not found", table)
		}
	}
}

func TestOpenCreatesPrivateDatabaseFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix permissions are not meaningful on windows")
	}
	store := testStore(t)
	info, err := os.Stat(store.Path())
	if err != nil {
		t.Fatalf("stat database: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("database permissions = %o, want 600", perm)
	}
}

func TestOpenRejectsEmptyPath(t *testing.T) {
	_, err := Open(context.Background(), "   ")
	if !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("error = %v, want invalid input", err)
	}
}

func TestOpenRejectsNewerSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	raw, err := sql.Open(driverName, dataSourceName(path))
	if err != nil {
		t.Fatalf("open raw database: %v", err)
	}
	if _, err := raw.Exec(`CREATE TABLE schema_version (version INTEGER NOT NULL)`); err != nil {
		t.Fatalf("create schema_version: %v", err)
	}
	if _, err := raw.Exec(`INSERT INTO schema_version(version) VALUES(999)`); err != nil {
		t.Fatalf("insert version: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw database: %v", err)
	}

	_, err = Open(context.Background(), path)
	if !model.IsCode(err, model.CodeStore) {
		t.Fatalf("error = %v, want store error", err)
	}
}

func TestFileURIEscapesWindowsDrivePaths(t *testing.T) {
	cases := []struct {
		path string
		want string
	}{
		{"C:/Users/runneradmin/AppData/Local/shelton/state.db",
			"file:///C:/Users/runneradmin/AppData/Local/shelton/state.db"},
		{"c:/shelton/state.db", "file:///c:/shelton/state.db"},
		{"/home/user/state.db", "file:///home/user/state.db"},
	}
	for _, tc := range cases {
		u := fileURI(tc.path)
		if got := u.String(); got != tc.want {
			t.Errorf("fileURI(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}

func TestDataSourceNameKeepsDrivePathOutOfAuthority(t *testing.T) {
	dsn := dataSourceName("C:/Users/runneradmin/state.db")
	if !strings.HasPrefix(dsn, "file:///C:/Users/runneradmin/state.db?") {
		t.Fatalf("dataSourceName() = %q, want file:///C:/... prefix", dsn)
	}
	if strings.Contains(dsn, "file:C:") {
		t.Fatalf("dataSourceName() = %q, drive is still parsed as authority", dsn)
	}
}
