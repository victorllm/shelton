//go:build !unix && !windows

package hub

import (
	"context"
	"errors"
	"os"
	"time"

	"shelton/internal/skill"
)

const lockRetryInterval = 25 * time.Millisecond

// acquireFileLock falls back to an exclusive lock-file create on platforms
// without flock or Windows share modes. A crashed process can leave a stale
// lock; operators may remove "<lock>.lock" after verifying no import runs.
func acquireFileLock(ctx context.Context, path string) (func(), error) {
	for {
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
		if err == nil {
			_ = file.Close()
			return func() { _ = os.Remove(path) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, &Error{Code: skill.CodeIO, Message: "lock hub lock file", Err: err}
		}
		select {
		case <-ctx.Done():
			return nil, &Error{Code: CodeUnavailable, Message: "timed out waiting for the hub lock", Err: ctx.Err()}
		case <-time.After(lockRetryInterval):
		}
	}
}
