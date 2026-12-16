package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"shelton/internal/model"
)

// StateMeta reads one opaque state_meta value. A missing key returns found=false.
func (s *Store) StateMeta(ctx context.Context, key string) (string, bool, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return "", false, model.NewError(model.CodeInvalidInput, "store.state_meta", "key is empty")
	}
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM state_meta WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, classifyError("store.state_meta", err)
	}
	return value, true, nil
}

// SetStateMeta writes one opaque state_meta value.
func (s *Store) SetStateMeta(ctx context.Context, key, value string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return model.NewError(model.CodeInvalidInput, "store.state_meta", "key is empty")
	}
	return s.withWriteTx(ctx, "store.state_meta", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO state_meta (key, value) VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
		return classifyError("store.state_meta", err)
	})
}

// StateMetaWithPrefix lists state_meta entries whose key starts with prefix.
func (s *Store) StateMetaWithPrefix(ctx context.Context, prefix string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM state_meta WHERE key LIKE ? ESCAPE '\'`, escapeLike(prefix)+"%")
	if err != nil {
		return nil, classifyError("store.state_meta", err)
	}
	defer rows.Close()
	out := make(map[string]string)
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, classifyError("store.state_meta", err)
		}
		out[key] = value
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.state_meta", err)
	}
	return out, nil
}
