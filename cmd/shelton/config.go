package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"shelton/internal/app"
	"shelton/internal/config"
)

func runConfigCommand(args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Print("usage: shelton config check [--home DIR] [--profile NAME] [--config FILE]\n")
		return 0
	}
	if args[0] == "reload" {
		return runConfigReload(args[1:], os.Stdout, os.Stderr)
	}
	if args[0] != "check" {
		fmt.Fprintln(os.Stderr, "usage: shelton config check|reload ...")
		return 2
	}

	fs := flag.NewFlagSet("config check", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "unexpected arguments: %v\n", fs.Args())
		return 2
	}

	res, err := config.LoadAndValidate(config.Options{
		Home:       *home,
		Profile:    *profile,
		ConfigFile: *configFile,
	})
	if res != nil {
		fmt.Printf("config:  %s\n", res.ConfigPath)
		if res.ConfigExists {
			fmt.Println("status:  found")
		} else {
			fmt.Println("status:  missing (using defaults)")
		}
		fmt.Printf("home:    %s\n", res.Paths.Home())
		fmt.Printf("profile: %s\n", res.Paths.Profile)
		for _, warning := range res.AllWarnings() {
			fmt.Printf("warning: %s\n", warning)
		}
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	fmt.Println("configuration ok")
	return 0
}

func runConfigReload(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("config reload", flag.ContinueOnError)
	fs.SetOutput(errOut)
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	socket := fs.String("socket", "", "Unix socket path")
	serverURL := fs.String("server", "", "TCP local API base URL")
	token := fs.String("token", "", "TCP bearer token")
	tokenFile := fs.String("token-file", "", "TCP bearer token file")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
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
	result, err := client.ReloadConfig(ctx)
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	if *asJSON {
		encoded, _ := json.MarshalIndent(result, "", "  ")
		fmt.Fprintln(out, string(encoded))
		return 0
	}
	if len(result.Applied) == 0 {
		fmt.Fprintln(out, "no hot-reloadable configuration changes")
	}
	for _, field := range result.Applied {
		fmt.Fprintf(out, "applied: %s\n", field)
	}
	return 0
}
