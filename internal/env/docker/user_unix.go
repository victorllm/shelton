//go:build !windows

package docker

import (
	"fmt"
	"os"
)

// defaultUser avoids creating root-owned files in the bind-mounted workspace.
func defaultUser() string {
	return fmt.Sprintf("%d:%d", os.Geteuid(), os.Getegid())
}
