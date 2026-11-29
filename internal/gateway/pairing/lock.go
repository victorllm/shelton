package pairing

import (
	"context"
	"time"

	"shelton/internal/model"
)

const pairingLockTimeout = 5 * time.Second

// withLock serializes one read-modify-write cycle across goroutines and
// processes. The lock file is advisory; the atomic rename still guarantees
// readers never observe a partially written state file.
func (s *Store) withLock(ctx context.Context, fn func() error) error {
	if err := ctx.Err(); err != nil {
		return model.WrapError(model.CodeCanceled, "pairing.lock", err)
	}
	lockCtx, cancel := context.WithTimeout(ctx, pairingLockTimeout)
	defer cancel()
	release, err := acquireFileLock(lockCtx, s.path+".lock")
	if err != nil {
		return err
	}
	defer release()
	return fn()
}
