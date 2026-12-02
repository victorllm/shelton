//go:build windows

package curator

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"

	"shelton/internal/model"
)

const (
	lockRetryInterval                   = 25 * time.Millisecond
	errorSharingViolation syscall.Errno = 32
)

// acquireFileLock opens the lock file with no sharing allowed. The exclusive
// handle is released by Close, including when the process exits.
func acquireFileLock(ctx context.Context, path string) (func(), error) {
	pathPtr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, model.WrapError(model.CodeStore, "curator.lock", err)
	}
	for {
		handle, err := syscall.CreateFile(
			pathPtr,
			syscall.GENERIC_READ|syscall.GENERIC_WRITE,
			0,
			nil,
			syscall.OPEN_ALWAYS,
			syscall.FILE_ATTRIBUTE_NORMAL,
			0,
		)
		if err == nil {
			file := os.NewFile(uintptr(handle), path)
			return func() { _ = file.Close() }, nil
		}
		if !errors.Is(err, errorSharingViolation) {
			return nil, model.WrapError(model.CodeStore, "curator.lock", err)
		}
		select {
		case <-ctx.Done():
			return nil, model.WrapError(model.CodeTimeout, "curator.lock", ctx.Err())
		case <-time.After(lockRetryInterval):
		}
	}
}
