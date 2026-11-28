//go:build !windows

package app

import (
	"os"
	"syscall"
)

// terminationSignals lets shelton serve shut down gracefully on Ctrl-C and
// systemd/launchd's SIGTERM.
func terminationSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM}
}
