//go:build windows

package app

import "errors"

// diskFreeBytes is unavailable on Windows; doctor reports the check as
// skipped rather than failing the whole run.
func diskFreeBytes(string) (int64, error) {
	return 0, errors.New("free-space check is not implemented on windows")
}
