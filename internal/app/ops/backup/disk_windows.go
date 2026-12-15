//go:build windows

package backup

import "errors"

// DiskFreeBytes is unavailable on Windows; doctor reports the check as
// skipped rather than failing the whole run.
func DiskFreeBytes(string) (int64, error) {
	return 0, errors.New("free-space check is not implemented on windows")
}
