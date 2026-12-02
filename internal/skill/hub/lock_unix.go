//go:build unix

package hub

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"

	"shelton/internal/skill"
)

const lockRetryInterval = 25 * time.Millisecond

// acquireFileLock takes an exclusive flock without blocking the goroutine, so
// lock.json updates stay cancellable.
func acquireFileLock(ctx context.Context, path string) (func(), error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, &Error{Code: skill.CodeIO, Message: "open hub lock file", Err: err}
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
			return nil, &Error{Code: skill.CodeIO, Message: "lock hub lock file", Err: err}
		}
		select {
		case <-ctx.Done():
			_ = file.Close()
			return nil, &Error{Code: CodeUnavailable, Message: "timed out waiting for the hub lock", Err: ctx.Err()}
		case <-time.After(lockRetryInterval):
		}
	}
}
