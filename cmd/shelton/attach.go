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

func runAttachCommand(args []string) int {
	return runAttach(args, os.Stdin, os.Stdout, os.Stderr)
}

// runAttach parses attach flags and delegates the REPL to internal/app.Attach.
// Attach is a thin local API client and never opens the profile database.
func runAttach(args []string, in io.Reader, out, errOut io.Writer) int {
	if len(args) > 0 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
		printAttachUsage(out)
		return 0
	}

	fs := flag.NewFlagSet("attach", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { printAttachUsage(errOut) }
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	sessionKey := fs.String("session", "", "Session key or local user (default: cli:local:default)")
	resume := fs.String("resume", "", "Resume a persisted session id")
	socket := fs.String("socket", "", "Unix socket path override")
	serverURL := fs.String("server", "", "TCP local API base URL, e.g. http://127.0.0.1:8787")
	token := fs.String("token", "", "TCP bearer token (default: read the token file)")
	tokenFile := fs.String("token-file", "", "TCP bearer token file")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(errOut, "unexpected arguments: %v\n", fs.Args())
		printAttachUsage(errOut)
		return 2
	}
	if *socket != "" && *serverURL != "" {
		fmt.Fprintln(errOut, "shelton attach: --socket and --server are mutually exclusive")
		return 2
	}
	if *sessionKey != "" && *resume != "" {
		fmt.Fprintln(errOut, "shelton attach: --session and --resume are mutually exclusive")
		return 2
	}

	_, err := app.Attach(context.Background(), app.AttachOptions{
		Home:            *home,
		Profile:         *profile,
		ConfigFile:      *configFile,
		Version:         version,
		SessionKey:      *sessionKey,
		ResumeSessionID: *resume,
		Socket:          *socket,
		ServerURL:       *serverURL,
		Token:           *token,
		TokenFile:       *tokenFile,
		In:              in,
		Out:             out,
		Err:             errOut,
	})
	if err != nil {
		if model.IsCode(err, model.CodeCanceled) {
			fmt.Fprintln(errOut, "canceled")
			return 130
		}
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	return 0
}

func printAttachUsage(w io.Writer) {
	fmt.Fprint(w, `Usage:
  shelton attach [flags]

Attach to a running `+"`shelton serve`"+` over the local API. Turns, sessions and
approvals stay in the resident runtime; this client never opens the profile
database. Reconnecting with the same session key resumes the same session.

Flags:
  --session KEY               Session key or local user (default: cli:local:default)
  --resume ID                 Resume a persisted session id
  --socket PATH               Unix socket path override
  --server URL                TCP local API base URL (loopback only)
  --token TOKEN               TCP bearer token
  --token-file PATH           TCP bearer token file (default: <profile>/run/api.token)
  --home DIR                  Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME              Named profile (default: default)
  --config FILE               Explicit config.yaml path

Attach commands:
  /help                       Show commands
  /new                        Start a new conversation session
  /stop                       Cancel the running turn
  /status                     Show runtime session status
  /queue                      Toggle queue mode
  /queue <message>            Queue a message without interrupting
  /approve <id> [session|always|confirm]
  /deny <id>                  Deny a pending command
  /model [name]               Show or switch the session model (idle)
  /skills [reload]            List skills or reload the prompt snapshot (idle)
  /memory                     Show memory usage
  /compact                    Compact the conversation (idle)
  /<skill> [args]             Invoke a skill
  /exit                       Disconnect
`)
}
