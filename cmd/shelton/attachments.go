package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"shelton/internal/app"
)

func runAttachmentsCommand(args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		printAttachmentsUsage(os.Stdout)
		return 0
	}
	switch args[0] {
	case "stats":
		return runAttachmentsStats(args[1:], os.Stdout, os.Stderr)
	case "prune":
		return runAttachmentsPrune(args[1:], os.Stdout, os.Stderr)
	default:
		fmt.Fprintf(os.Stderr, "unknown attachments command %q\n", args[0])
		printAttachmentsUsage(os.Stderr)
		return 2
	}
}

func attachmentsFlagSet(name string, errOut io.Writer) (*flag.FlagSet, *string, *string, *string, *bool) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(errOut)
	home := fs.String("home", "", "Shelton home")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	asJSON := fs.Bool("json", false, "JSON output")
	return fs, home, profile, configFile, asJSON
}

func runAttachmentsStats(args []string, out, errOut io.Writer) int {
	fs, home, profile, configFile, asJSON := attachmentsFlagSet("attachments stats", errOut)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	stats, err := app.AttachmentStats(context.Background(), app.AttachmentStatsOptions{
		Home: *home, Profile: *profile, ConfigFile: *configFile, Version: version,
	})
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	if *asJSON {
		_ = json.NewEncoder(out).Encode(stats)
		return 0
	}
	fmt.Fprintf(out, "attachments: %d blobs, %d bytes\n", stats.Count, stats.Bytes)
	return 0
}

func runAttachmentsPrune(args []string, out, errOut io.Writer) int {
	fs, home, profile, configFile, asJSON := attachmentsFlagSet("attachments prune", errOut)
	dryRun := fs.Bool("dry-run", false, "Report unreferenced attachments without deleting")
	yes := fs.Bool("yes", false, "Confirm deletion")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	result, err := app.AttachmentPrune(context.Background(), app.AttachmentPruneOptions{
		AttachmentStatsOptions: app.AttachmentStatsOptions{
			Home: *home, Profile: *profile, ConfigFile: *configFile, Version: version,
		},
		DryRun: *dryRun, Confirm: *yes,
	})
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	if *asJSON {
		_ = json.NewEncoder(out).Encode(result)
		return 0
	}
	verb := "removed"
	if result.DryRun {
		verb = "would remove"
	}
	fmt.Fprintf(out, "attachments: %s %d blobs (%d bytes)\n", verb, result.Removed, result.Bytes)
	return 0
}

func printAttachmentsUsage(w io.Writer) {
	fmt.Fprint(w, `Usage:
  shelton attachments stats [flags]
  shelton attachments prune [--dry-run] [--yes] [flags]

Commands:
  stats   Report attachment blob count and bytes
  prune   Remove blobs not referenced by persisted messages (requires --yes)

Flags:
  --home DIR       Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME   Named profile (default: default)
  --config FILE    Explicit config.yaml path
  --json           JSON output
`)
}
