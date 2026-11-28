//go:build unix

package pairing

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"

	"shelton/internal/model"
)

// acquireFileLock takes an exclusive flock without blocking the goroutine, so
// the wait honors the context and the pairing store stays cancellable.
func acquireFileLock(ctx context.Context, path string) (func(), error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, model.WrapErrorf(model.CodeInternal, "pairing.lock", err, "%s", path)
	}
	for {
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
				_ = file.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = file.Close()
			return nil, model.WrapErrorf(model.CodeInternal, "pairing.lock", err, "%s", path)
		}
		select {
		case <-ctx.Done():
			_ = file.Close()
			return nil, model.WrapErrorf(model.CodeUnavailable, "pairing.lock", ctx.Err(),
				"timed out waiting for %s", path)
		case <-time.After(lockRetryInterval):
		}
	}
}
