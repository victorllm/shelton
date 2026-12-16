package main

import (
	"context"
	"flag"
	"fmt"
	"io"

	"shelton/internal/app"
)

func runApprovalsCommand(args []string, out, errOut io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(errOut, "usage: shelton approvals revoke <command>")
		return 2
	}
	switch args[0] {
	case "revoke":
		return runApprovalsRevoke(args[1:], out, errOut)
	default:
		fmt.Fprintf(errOut, "unknown approvals command %q\n", args[0])
		return 2
	}
}

func runApprovalsRevoke(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("approvals revoke", flag.ContinueOnError)
	fs.SetOutput(errOut)
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	config := fs.String("config", "", "Explicit config.yaml path")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(errOut, "usage: shelton approvals revoke <command>")
		return 2
	}
	release, err := lockProfileMutation(*home, *profile, *config)
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	defer release()
	err = app.RevokeAlwaysGrantCLI(context.Background(), app.SessionCLIOptions{
		Home: *home, Profile: *profile, ConfigFile: *config, Version: version,
	}, fs.Arg(0))
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	fmt.Fprintln(out, "revoked always approval grant")
	return 0
}
