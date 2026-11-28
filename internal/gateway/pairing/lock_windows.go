//go:build windows

package pairing

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"

	"shelton/internal/model"
)

const errorSharingViolation syscall.Errno = 32

// acquireFileLock opens the lock file with no sharing allowed. The exclusive
// handle is released by Close, including when the process exits.
func acquireFileLock(ctx context.Context, path string) (func(), error) {
	pathPtr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, model.WrapErrorf(model.CodeInternal, "pairing.lock", err, "%s", path)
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
