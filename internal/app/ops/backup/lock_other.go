//go:build !unix && !windows

package backup

import (
	"shelton/internal/config"
	"shelton/internal/model"
)

// AcquireProfileLock is unavailable on platforms without flock or Windows
// exclusive file handles. The build still compiles so cross-platform checks
// surface a clear runtime error instead of a missing symbol.
func AcquireProfileLock(paths config.Paths, version string) (*ProfileLock, error) {
	return nil, model.NewError(model.CodeUnavailable, "app.lock",
		"profile locking is not supported on this platform")
}
