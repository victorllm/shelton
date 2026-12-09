package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"

	"shelton/internal/acp"
	"shelton/internal/app"
)

func runACPCommand(args []string) int {
	return runACP(args, os.Stdin, os.Stdout, os.Stderr)
}

// runACP runs the ACP v1 stdio bridge. It is a thin Local API client: it never
// opens the profile database, takes the profile lock or starts a runtime.
func runACP(args []string, in io.Reader, out, errOut io.Writer) int {
	if len(args) > 0 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
		printACPUsage(out)
		return 0
	}

	fs := flag.NewFlagSet("acp", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { printACPUsage(errOut) }
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	socket := fs.String("socket", "", "Unix socket path override")
	serverURL := fs.String("server", "", "TCP local API base URL, e.g. http://127.0.0.1:8787")
	token := fs.String("token", "", "TCP bearer token (default: read the token file)")
	tokenFile := fs.String("token-file", "", "TCP bearer token file")
	ensureServe := fs.Bool("ensure-serve", false, "Verify that shelton serve is reachable before starting ACP")
	printCommands := fs.Bool("print-commands", false, "Print available slash commands and exit")
	asJSON := fs.Bool("json", false, "JSON output for --print-commands")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(errOut, "unexpected arguments: %v\n", fs.Args())
		printACPUsage(errOut)
		return 2
	}
	if *socket != "" && *serverURL != "" {
		fmt.Fprintln(errOut, "shelton acp: --socket and --server are mutually exclusive")
		return 2
	}
	if *printCommands {
		commands := acp.AvailableCommands()
		if *asJSON {
			encoder := json.NewEncoder(out)
			encoder.SetIndent("", "  ")
			if err := encoder.Encode(commands); err != nil {
				fmt.Fprintf(errOut, "shelton acp: encode commands: %v\n", err)
				return 1
			}
			return 0
		}
		for _, item := range commands {
			fmt.Fprintf(out, "%s\t%s\t%s\n", item.Usage, item.RunningPolicy, item.Summary)
		}
		return 0
	}

	client, endpoint, err := app.OpenLocalClient(app.LocalClientOptions{
		Home:       *home,
		Profile:    *profile,
		ConfigFile: *configFile,
		Socket:     *socket,
		ServerURL:  *serverURL,
		Token:      *token,
		TokenFile:  *tokenFile,
	})
	if err != nil {
		fmt.Fprintf(errOut, "shelton acp: %v\n", err)
		return 1
	}
	defer client.CloseIdleConnections()

	if *ensureServe {
		healthCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		health, healthErr := client.Health(healthCtx)
		cancel()
		if healthErr != nil || health.Status != "ok" {
			fmt.Fprintf(errOut, "shelton acp: runtime is not reachable at %s\n", endpoint)
			if healthErr != nil {
				fmt.Fprintf(errOut, "  reason: %v\n", healthErr)
			}
			fmt.Fprintln(errOut, "  start it with: systemctl --user start shelton.service")
			fmt.Fprintln(errOut, "  or: shelton serve --home <profile-home>")
			return 1
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), app.TerminationSignals()...)
	defer stop()
	if err := acp.Run(ctx, acp.Options{
		Client:  client,
		Version: version,
		In:      in,
		Out:     out,
		Err:     errOut,
	}); err != nil {
		fmt.Fprintf(errOut, "shelton acp: %v\n", err)
		return 1
	}
	return 0
}

func printACPUsage(w io.Writer) {
	fmt.Fprint(w, `Usage:
  shelton acp [flags]

Run an Agent Client Protocol (ACP) v1 bridge over stdin/stdout. Every session,
prompt, tool call, approval and cancellation is delegated to a running
`+"`shelton serve`"+` over the local API; this process never opens the profile
database or takes the profile lock. stdout carries JSON-RPC frames only;
diagnostics go to stderr.

Flags:
  --socket PATH               Unix socket path override
  --server URL                TCP local API base URL (loopback only)
  --token TOKEN               TCP bearer token
  --token-file PATH           TCP bearer token file (default: <profile>/run/api.token)
  --ensure-serve              Verify /local/health before starting ACP
  --print-commands            Print available slash commands and exit
  --json                      JSON output with --print-commands
  --home DIR                  Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME              Named profile (default: default)
  --config FILE               Explicit config.yaml path

Notes:
  Start "shelton serve" first, or pass --ensure-serve for a clear error. ACP sessions use keys of the form
  "acp:local:<id>"; continue the same history from a terminal with
  "shelton attach --session acp:local:<id>" after the editor session ends.
`)
}
