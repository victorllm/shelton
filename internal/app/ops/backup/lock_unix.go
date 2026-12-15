//go:build unix

package backup

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"shelton/internal/config"
)

// AcquireProfileLock takes a non-blocking exclusive flock on the profile's
// runtime lock file. The open file description holds the lock until Close.
func AcquireProfileLock(paths config.Paths, version string) (*ProfileLock, error) {
	path := paths.LockFile()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, lockError("app.lock", path, err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, lockError("app.lock", path, err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, lockConflictError(path)
		}
		return nil, lockError("app.lock", path, err)
	}

	lock := &ProfileLock{file: file, path: path}
	if err := lock.writeLockInfo(version); err != nil {
		_ = lock.Close()
		return nil, err
	}
	return lock, nil
}
