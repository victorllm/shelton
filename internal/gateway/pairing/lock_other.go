//go:build !unix && !windows

package pairing

import (
	"context"
	"errors"
	"os"
	"time"

	"shelton/internal/model"
)

// acquireFileLock falls back to an exclusive lock-file create on platforms
// without flock or Windows share modes. A crashed process can leave a stale
// lock; operators may remove "<pairings>.lock" after verifying no runtime is
// running.
func acquireFileLock(ctx context.Context, path string) (func(), error) {
	for {
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
		if err == nil {
			_ = file.Close()
			return func() { _ = os.Remove(path) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, model.WrapErrorf(model.CodeInternal, "pairing.lock", err, "%s", path)
		}
		select {
		case <-ctx.Done():
			return nil, model.WrapErrorf(model.CodeUnavailable, "pairing.lock", ctx.Err(),
				"timed out waiting for %s", path)
		case <-time.After(lockRetryInterval):
		}
	}
}
