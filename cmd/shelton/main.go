// Command shelton is the single binary entry point for the Shelton agent.
//
// Milestone M0-01 only provides version output. The CLI, runtime, gateway and
// scheduler are wired in later milestones.
package main

import (
	"fmt"
	"runtime"
)

// Build metadata is injected with -ldflags by the Makefile.
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	fmt.Printf(
		"shelton %s (commit %s, built %s, %s/%s)\n",
		version, commit, date, runtime.GOOS, runtime.GOARCH,
	)
}
