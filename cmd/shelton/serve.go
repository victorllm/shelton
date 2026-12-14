package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"shelton/internal/app"
	"shelton/internal/model"
)

func runServeCommand(args []string) int {
	return runServe(args, os.Stderr)
}

// runServe parses serve flags and delegates the resident runtime lifecycle to
// internal/app. It returns 0 on clean shutdown, 1 on runtime errors and 2 on
// usage errors.
func runServe(args []string, errOut io.Writer) int {
	if len(args) > 0 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
		printServeUsage(errOut)
		return 0
	}

	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { printServeUsage(errOut) }
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	socket := fs.String("socket", "", "Unix socket path override")
	listen := fs.String("listen", "", "Listen address: unix:/path or tcp://127.0.0.1:port")
	tokenFile := fs.String("token-file", "", "TCP bearer token file (default: <profile>/run/api.token)")
	rotateToken := fs.Bool("rotate-token", false, "generate a new TCP bearer token instead of reusing the current one")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(errOut, "unexpected arguments: %v\n", fs.Args())
		printServeUsage(errOut)
		return 2
	}
	if *socket != "" && *listen != "" {
		fmt.Fprintln(errOut, "shelton serve: --socket and --listen are mutually exclusive")
		return 2
	}

	err := app.Serve(context.Background(), app.ServeOptions{
		Home:        *home,
		Profile:     *profile,
		ConfigFile:  *configFile,
		Version:     version,
		Commit:      commit,
		Socket:      *socket,
		Listen:      *listen,
		TokenFile:   *tokenFile,
		RotateToken: *rotateToken,
		Err:         errOut,
	})
	if err != nil {
		if model.IsCode(err, model.CodeCanceled) {
			return 130
		}
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	return 0
}

func printServeUsage(w io.Writer) {
	fmt.Fprint(w, `Usage:
  shelton serve [flags]

Start the resident Shelton runtime and local HTTP/JSON API. The runtime holds
the profile lock until it receives SIGINT/SIGTERM. Attach to it with
shelton attach.

Flags:
  --socket PATH               Unix socket path override
  --listen ADDR               Listen address: unix:/path or tcp://127.0.0.1:port
  --token-file PATH           TCP bearer token file (default: <profile>/run/api.token)
  --rotate-token              generate a new TCP bearer token instead of reusing it
  --home DIR                  Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME              Named profile (default: default)
  --config FILE               Explicit config.yaml path

TCP listeners only accept loopback addresses and always require a bearer
token. The token file is written with mode 0600 and is never printed.
`)
}
