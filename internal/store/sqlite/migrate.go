package sqlite

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"time"

	"shelton/internal/model"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

var migrationNameRE = regexp.MustCompile(`^([0-9]{4})_[a-z0-9_]+\.sql$`)

type migration struct {
	version int
	name    string
	sql     string
}

// loadMigrations reads and validates embedded migration files. Versions must
// be positive and unique, and files are applied in ascending order.
func loadMigrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("read migrations: %w", err)
	}
	migrations := make([]migration, 0, len(entries))
	seen := make(map[int]string, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		match := migrationNameRE.FindStringSubmatch(entry.Name())
		if match == nil {
			return nil, fmt.Errorf("invalid migration file name %q", entry.Name())
		}
		version, err := strconv.Atoi(match[1])
		if err != nil || version == 0 {
			return nil, fmt.Errorf("invalid migration version in %q", entry.Name())
		}
		if previous, ok := seen[version]; ok {
			return nil, fmt.Errorf("duplicate migration version %d in %q and %q", version, previous, entry.Name())
		}
		seen[version] = entry.Name()
		body, err := fs.ReadFile(migrationFS, "migrations/"+entry.Name())
		if err != nil {
			return nil, fmt.Errorf("read migration %q: %w", entry.Name(), err)
		}
		migrations = append(migrations, migration{version: version, name: entry.Name(), sql: string(body)})
	}
	if len(migrations) == 0 {
		return nil, errors.New("no embedded migrations found")
	}
	sort.Slice(migrations, func(i, j int) bool { return migrations[i].version < migrations[j].version })
	return migrations, nil
}

// ensureSchemaVersion creates the version table when needed and returns the
// recorded version. A database without a version row is treated as version 0.
func ensureSchemaVersion(ctx context.Context, db *sql.DB) (int, error) {
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL)`); err != nil {
		return 0, classifyError("store.migrations", err)
	}
	var version int
	err := db.QueryRowContext(ctx, `SELECT version FROM schema_version LIMIT 1`).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		if _, err := db.ExecContext(ctx, `
			INSERT INTO schema_version(version)
			SELECT 0 WHERE NOT EXISTS (SELECT 1 FROM schema_version)`); err != nil {
			return 0, classifyError("store.migrations", err)
		}
		return 0, nil
	}
	if err != nil {
		return 0, classifyError("store.migrations", err)
	}
	if version < 0 {
		return 0, model.NewError(model.CodeStore, "store.migrations", fmt.Sprintf("invalid schema version %d", version))
	}
	return version, nil
}

// initialize applies every migration newer than the recorded version. A
// non-empty database is backed up before the first pending migration runs.
func (s *Store) initialize(ctx context.Context) error {
	current, err := ensureSchemaVersion(ctx, s.db)
	if err != nil {
		return err
	}
	migrations, err := loadMigrations()
	if err != nil {
		return model.WrapError(model.CodeInternal, "store.migrations", err)
	}
	latest := migrations[len(migrations)-1].version
	if current > latest {
		return model.NewError(model.CodeStore, "store.migrations",
			fmt.Sprintf("database schema version %d is newer than supported version %d", current, latest))
	}
	if current == latest {
		return nil
	}
	_, err = applyMigrations(ctx, s.db, s.path, migrations, current)
	return err
}

// applyMigrations applies pending migrations in order, each in its own
// transaction. It returns the path of the pre-migration backup, if one was
// created. A failed migration leaves the database at the previous version.
func applyMigrations(ctx context.Context, db *sql.DB, dbPath string, migrations []migration, current int) (string, error) {
	if len(migrations) == 0 {
		return "", model.NewError(model.CodeInternal, "store.migrations", "no migrations to apply")
	}
	latest := migrations[len(migrations)-1].version
	if current > latest {
		return "", model.NewError(model.CodeStore, "store.migrations",
			fmt.Sprintf("database schema version %d is newer than supported version %d", current, latest))
	}
	if current == latest {
		return "", nil
	}

	backupPath := ""
	if current > 0 {
		path, err := backupDatabase(ctx, db, dbPath, current)
		if err != nil {
			return "", err
		}
		backupPath = path
	}

	for _, m := range migrations {
		if m.version <= current {
			continue
		}
		if err := applyMigration(ctx, db, m); err != nil {
			return backupPath, err
		}
		current = m.version
	}
	return backupPath, nil
}

func applyMigration(ctx context.Context, db *sql.DB, m migration) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return classifyError("store.migrations", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, m.sql); err != nil {
		return model.WrapErrorf(model.CodeStore, "store.migrations", err, "apply %s", m.name)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE schema_version SET version = ?`, m.version); err != nil {
		return model.WrapErrorf(model.CodeStore, "store.migrations", err, "record version for %s", m.name)
	}
	if err := tx.Commit(); err != nil {
		return classifyError("store.migrations", err)
	}
	return nil
}

// backupDatabase takes a consistent snapshot with VACUUM INTO. VACUUM INTO
// fails rather than overwriting, so the destination includes a timestamp.
func backupDatabase(ctx context.Context, db *sql.DB, dbPath string, fromVersion int) (string, error) {
	stamp := time.Now().UTC().Format("20060102T150405.000000000Z")
	dest := filepath.Join(filepath.Dir(dbPath),
		fmt.Sprintf("%s.bak-v%d-%s", filepath.Base(dbPath), fromVersion, stamp))
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, dest); err != nil {
		return "", model.WrapErrorf(model.CodeStore, "store.backup", err, "backup before migration v%d", fromVersion)
	}
	if err := os.Chmod(dest, 0o600); err != nil {
		return "", model.WrapErrorf(model.CodeStore, "store.backup", err, "set backup permissions")
	}
	return dest, nil
}

// schemaVersion returns the recorded schema version. It is used by tests and
// diagnostics; missing tables read as version 0.
func (s *Store) schemaVersion(ctx context.Context) (int, error) {
	var version int
	err := s.db.QueryRowContext(ctx, `SELECT version FROM schema_version LIMIT 1`).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, classifyError("store.schema_version", err)
	}
	return version, nil
}
