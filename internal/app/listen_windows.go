//go:build windows

package app

import (
	"errors"
	"net"
)

// Windows named pipes are not implemented yet (PLAN M2-01 allows deferring
// them). Use --listen tcp://127.0.0.1:PORT, which requires a bearer token.
func listenUnix(string) (net.Listener, error) {
	return nil, errors.New("unix sockets are not supported on Windows; use --listen tcp://127.0.0.1:PORT")
}
