//go:build windows

package hub

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"

	"shelton/internal/skill"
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
		return nil, &Error{Code: skill.CodeIO, Message: "resolve hub lock file", Err: err}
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
			return nil, &Error{Code: skill.CodeIO, Message: "lock hub lock file", Err: err}
		}
		select {
		case <-ctx.Done():
			return nil, &Error{Code: CodeUnavailable, Message: "timed out waiting for the hub lock", Err: ctx.Err()}
		case <-time.After(lockRetryInterval):
		}
	}
}
