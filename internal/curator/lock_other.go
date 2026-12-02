//go:build !unix && !windows

package curator

import (
	"context"
	"errors"
	"os"
	"time"

	"shelton/internal/model"
)

const lockRetryInterval = 25 * time.Millisecond

// acquireFileLock falls back to an exclusive lock-file create on platforms
// without flock or Windows share modes. A crashed process can leave a stale
// lock; operators may remove "<lock>.lock" after verifying no curator runs.
func acquireFileLock(ctx context.Context, path string) (func(), error) {
	for {
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
		if err == nil {
			_ = file.Close()
			return func() { _ = os.Remove(path) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, model.WrapError(model.CodeStore, "curator.lock", err)
		}
		select {
		case <-ctx.Done():
			return nil, model.WrapError(model.CodeTimeout, "curator.lock", ctx.Err())
		case <-time.After(lockRetryInterval):
		}
	}
}
