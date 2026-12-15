//go:build windows

package backup

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"shelton/internal/config"
)

// errorSharingViolation is ERROR_SHARING_VIOLATION, returned when another
// process holds the lock file open without sharing.
const errorSharingViolation syscall.Errno = 32

// AcquireProfileLock opens the runtime lock file with no sharing allowed. The
// Windows handle is exclusive for the lifetime of the process and is released
// by Close, including when the process exits unexpectedly.
func AcquireProfileLock(paths config.Paths, version string) (*ProfileLock, error) {
	path := paths.LockFile()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, lockError("app.lock", path, err)
	}
	pathPtr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, lockError("app.lock", path, err)
	}
	handle, err := syscall.CreateFile(
		pathPtr,
		syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		0,
		nil,
		syscall.OPEN_ALWAYS,
		syscall.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		if errors.Is(err, errorSharingViolation) {
			return nil, lockConflictError(path)
		}
		return nil, lockError("app.lock", path, err)
	}

	lock := &ProfileLock{file: os.NewFile(uintptr(handle), path), path: path}
	if err := lock.writeLockInfo(version); err != nil {
		_ = lock.Close()
		return nil, err
	}
	return lock, nil
}
