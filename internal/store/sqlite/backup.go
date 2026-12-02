package sqlite

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"shelton/internal/model"
)

// Backup writes a consistent snapshot of the database to dest using
// SQLite's VACUUM INTO. The destination must not exist yet; callers should
// write to a temporary path and rename it into place. VACUUM INTO yields a
// single-file database without WAL sidecars, which makes the snapshot safe to
// copy while the source database is open.
func (s *Store) Backup(ctx context.Context, dest string) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "store.backup", "context is nil")
	}
	if s == nil || s.db == nil {
		return model.NewError(model.CodeUnavailable, "store.backup", "store is closed")
	}
	if strings.TrimSpace(dest) == "" {
		return model.NewError(model.CodeInvalidInput, "store.backup", "destination path is empty")
	}
	abs, err := filepath.Abs(dest)
	if err != nil {
		return model.WrapErrorf(model.CodeInvalidInput, "store.backup", err, "resolve %q", dest)
	}
	if _, err := os.Stat(abs); err == nil {
		return model.NewError(model.CodeInvalidInput, "store.backup",
			"destination already exists: "+abs)
	} else if !os.IsNotExist(err) {
		return model.WrapErrorf(model.CodeStore, "store.backup", err, "stat %s", abs)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return model.WrapErrorf(model.CodeStore, "store.backup", err,
			"create directory for %s", abs)
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, abs); err != nil {
		_ = os.Remove(abs)
		return classifyError("store.backup", err)
	}
	if err := os.Chmod(abs, 0o600); err != nil {
		_ = os.Remove(abs)
		return model.WrapErrorf(model.CodeStore, "store.backup", err,
			"set snapshot permissions")
	}
	return nil
}
