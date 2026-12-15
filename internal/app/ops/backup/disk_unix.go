//go:build unix

package backup

import "syscall"

// DiskFreeBytes returns the free bytes available to unprivileged users on the
// filesystem containing path.
func DiskFreeBytes(path string) (int64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, err
	}
	return int64(stat.Bavail) * int64(stat.Bsize), nil
}
