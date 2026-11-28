// Command shelton is the single binary entry point for the Shelton agent.
//
// M0 provides version output, config check, and the standalone chat frontend.
// The resident runtime, gateway and scheduler are wired in later milestones.
package main

import (
	"fmt"
	"os"
	"runtime"
)

// Build metadata is injected with -ldflags by the Makefile.
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	if len(os.Args) < 2 {
		printVersion()
		return
	}

	switch os.Args[1] {
	case "version", "--version", "-v":
		printVersion()
	case "config":
		os.Exit(runConfigCommand(os.Args[2:]))
	case "chat":
		os.Exit(runChatCommand(os.Args[2:]))
	case "help", "--help", "-h":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", os.Args[1])
		printUsage()
		os.Exit(2)
	}
}

func printVersion() {
	fmt.Printf(
		"shelton %s (commit %s, built %s, %s/%s)\n",
		version, commit, date, runtime.GOOS, runtime.GOARCH,
	)
}

func printUsage() {
	fmt.Print(`Usage:
  shelton                     Print version
  shelton version             Print version
  shelton chat                Start a standalone conversation session
  shelton config check        Validate config, home and profile resolution
  shelton help                Show this help

Chat flags:
  -q                          Read all stdin, run one turn and exit
  --resume SESSION            Resume an existing session id
  --standalone                Standalone runtime (default; the only mode)
  --home DIR                  Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME              Named profile (default: default)
  --config FILE               Explicit config.yaml path

Config check flags:
  --home DIR                  Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME              Named profile (default: default)
  --config FILE               Explicit config.yaml path
`)
}
