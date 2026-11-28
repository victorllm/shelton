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

func runChatCommand(args []string) int {
	return runChat(args, os.Stdin, os.Stdout, os.Stderr)
}

// runChat parses chat flags and delegates the runtime lifecycle to internal/app.
// It returns 0 on success, 1 on runtime errors, 2 on usage errors and 130 when
// interrupted, matching conventional CLI behavior.
func runChat(args []string, in io.Reader, out, errOut io.Writer) int {
	if len(args) > 0 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
		printChatUsage(out)
		return 0
	}

	fs := flag.NewFlagSet("chat", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { printChatUsage(errOut) }
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	resume := fs.String("resume", "", "Resume an existing session by id")
	oneShot := fs.Bool("q", false, "Read all stdin, run one turn and exit")
	standalone := fs.Bool("standalone", true, "Run the standalone runtime (the only mode in this build)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(errOut, "unexpected arguments: %v\n", fs.Args())
		printChatUsage(errOut)
		return 2
	}
	if !*standalone {
		fmt.Fprintln(errOut, "shelton chat: resident mode is not available in this build; use --standalone (the default)")
		return 2
	}

	_, err := app.Chat(context.Background(), app.ChatOptions{
		Home:       *home,
		Profile:    *profile,
		ConfigFile: *configFile,
		Resume:     *resume,
		OneShot:    *oneShot,
		Version:    version,
		In:         in,
		Out:        out,
		Err:        errOut,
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

func printChatUsage(w io.Writer) {
	fmt.Fprint(w, `Usage:
  shelton chat [flags]

Start a standalone Shelton conversation session. The standalone runtime holds
the profile lock and does not start the gateway or scheduler.

Flags:
  -q                          Read all stdin, run one turn and exit
  --resume SESSION            Resume an existing session id
  --standalone                Standalone runtime (default; the only mode)
  --home DIR                  Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME              Named profile (default: default)
  --config FILE               Explicit config.yaml path

Interactive commands:
  /help  Show commands
  /new   Start a new conversation session
  /exit  Quit

Press Ctrl-C to cancel the current turn and exit.
`)
}
