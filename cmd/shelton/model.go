package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"shelton/internal/app"
)

func runModelCommand(args []string) int {
	return runModel(args, os.Stdout, os.Stderr)
}

func runModel(args []string, out, errOut io.Writer) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(errOut, "usage: shelton model list [--json]")
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	if args[0] != "list" {
		fmt.Fprintln(errOut, "usage: shelton model list [--json]")
		return 2
	}
	fs := flag.NewFlagSet("model list", flag.ContinueOnError)
	fs.SetOutput(errOut)
	home := fs.String("home", "", "Shelton home")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	socket := fs.String("socket", "", "Unix socket path")
	serverURL := fs.String("server", "", "TCP local API base URL")
	token := fs.String("token", "", "TCP bearer token")
	tokenFile := fs.String("token-file", "", "TCP bearer token file")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	client, _, err := app.OpenLocalClient(app.LocalClientOptions{
		Home: *home, Profile: *profile, ConfigFile: *configFile,
		Socket: *socket, ServerURL: *serverURL, Token: *token, TokenFile: *tokenFile,
	})
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	catalog, err := client.ModelCatalog(ctx)
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	if *asJSON {
		encoded, err := json.MarshalIndent(catalog, "", "  ")
		if err != nil {
			fmt.Fprintf(errOut, "error: %v\n", err)
			return 1
		}
		fmt.Fprintln(out, string(encoded))
		return 0
	}
	fmt.Fprintf(out, "default: %s\n", catalog.Default)
	for _, item := range catalog.Models {
		marks := []string{}
		if item.ID == catalog.Default {
			marks = append(marks, "default")
		}
		if !item.Available {
			marks = append(marks, "unavailable")
		}
		if !item.Priced {
			marks = append(marks, "unpriced")
		}
		suffix := ""
		if len(marks) > 0 {
			suffix = " [" + strings.Join(marks, ",") + "]"
		}
		fmt.Fprintf(out, "  %s%s\n", item.ID, suffix)
	}
	return 0
}
