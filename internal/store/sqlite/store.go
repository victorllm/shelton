// Package sqlite implements Shelton's persistence layer on SQLite. The Store
// serializes all write transactions through one mutex while allowing reads to
// proceed concurrently, matching the single-writer invariant in design.md §9.
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	_ "modernc.org/sqlite" // register the pure-Go SQLite driver

	"shelton/internal/model"
)

const (
	driverName    = "sqlite"
	busyTimeoutMS = 5000
)

// Store is a SQLite-backed persistence store.
type Store struct {
	db      *sql.DB
	path    string
	writeMu sync.Mutex
}

// Open opens or creates the SQLite database at path, applies pending
// migrations and returns a ready store. The parent directory is created with
// private permissions when missing.
func Open(ctx context.Context, path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, model.NewError(model.CodeInvalidInput, "store.open", "database path is empty")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, model.WrapErrorf(model.CodeInvalidInput, "store.open", err, "resolve %q", path)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return nil, model.WrapErrorf(model.CodeStore, "store.open", err, "create database directory")
	}

	db, err := sql.Open(driverName, dataSourceName(abs))
	if err != nil {
		return nil, model.WrapError(model.CodeStore, "store.open", err)
	}
	// Extra connections serve concurrent readers; writes are serialized by
	// writeMu below.
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(8)

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, model.WrapError(model.CodeStore, "store.open", err)
	}

	store := &Store{db: db, path: abs}
	if err := store.initialize(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := os.Chmod(abs, 0o600); err != nil {
		_ = db.Close()
		return nil, model.WrapErrorf(model.CodeStore, "store.open", err, "set database permissions")
	}
	return store, nil
}

// Close checkpoints the WAL and closes the database. A failing checkpoint is
// not reported because SQLite automatically recovers a non-empty WAL.
func (s *Store) Close() error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	if err := s.db.Close(); err != nil {
		return model.WrapError(model.CodeStore, "store.close", err)
	}
	return nil
}

// Path returns the absolute database path.
func (s *Store) Path() string { return s.path }

// dataSourceName builds a SQLite URI whose pragmas apply to every pooled
// connection. journal_mode is persistent; the others are per-connection and
// must therefore live in the DSN rather than a one-off Exec.
func dataSourceName(path string) string {
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	values := u.Query()
	values.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeoutMS))
	values.Add("_pragma", "journal_mode(WAL)")
	values.Add("_pragma", "foreign_keys(1)")
	values.Add("_pragma", "synchronous(NORMAL)")
	u.RawQuery = values.Encode()
	return u.String()
}

// withWriteTx serializes a write transaction. The callback may return typed
// model errors; only transaction boundaries are wrapped here.
func (s *Store) withWriteTx(ctx context.Context, op string, fn func(context.Context, *sql.Tx) error) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return classifyError(op, err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := fn(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return classifyError(op, err)
	}
	return nil
}

// classifyError maps infrastructure failures onto model error codes without
// overwriting typed errors returned by callers.
func classifyError(op string, err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, context.Canceled):
		return model.WrapError(model.CodeCanceled, op, err)
	case errors.Is(err, context.DeadlineExceeded):
		return model.WrapError(model.CodeTimeout, op, err)
	default:
		return model.WrapError(model.CodeStore, op, err)
	}
}
