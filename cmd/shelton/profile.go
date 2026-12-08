package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"

	"shelton/internal/app"
)

func runProfileCommand(args []string, out, errOut io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(errOut, "usage: shelton profile export|erase ...")
		return 2
	}
	switch args[0] {
	case "export":
		return runProfileExport(args[1:], out, errOut)
	case "erase":
		return runProfileErase(args[1:], out, errOut)
	default:
		fmt.Fprintf(errOut, "unknown profile command %q\n", args[0])
		return 2
	}
}

func runProfileExport(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("profile export", flag.ContinueOnError)
	fs.SetOutput(errOut)
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	outDir := fs.String("out", "", "Output directory")
	force := fs.Bool("force", false, "Replace an existing output directory")
	asJSON := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || *outDir == "" {
		fmt.Fprintln(errOut, "usage: shelton profile export --out DIR [--force]")
		return 2
	}
	result, err := app.ProfileExportCLI(context.Background(), app.ProfileExportOptions{
		Home: *home, Profile: *profile, ConfigFile: *configFile, Version: version,
		Out: *outDir, Force: *force,
	})
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	if *asJSON {
		_ = json.NewEncoder(out).Encode(result)
	} else {
		fmt.Fprintf(out, "exported to %s (schema %d, %d files)\n", result.Path, result.SchemaVersion, len(result.Files))
	}
	return 0
}

func runProfileErase(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("profile erase", flag.ContinueOnError)
	fs.SetOutput(errOut)
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	backup := fs.String("backup", "", "Backup archive created before erase")
	yes := fs.Bool("yes", false, "Required for real erase")
	confirm := fs.String("confirm", "", "Required literal confirmation: erase")
	dryRun := fs.Bool("dry-run", true, "Preview only")
	asJSON := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(errOut, "usage: shelton profile erase [--dry-run=false --yes --confirm erase --backup FILE]")
		return 2
	}
	result, err := app.ProfileEraseCLI(context.Background(), app.ProfileEraseOptions{
		Home: *home, Profile: *profile, ConfigFile: *configFile, Version: version,
		Backup: *backup, Yes: *yes, Confirm: *confirm, DryRun: *dryRun,
	})
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	if *asJSON {
		_ = json.NewEncoder(out).Encode(result)
	} else if result.DryRun {
		fmt.Fprintf(out, "dry-run: would remove %d profile data paths; config/env/backups kept\n", len(result.Removed))
	} else {
		fmt.Fprintf(out, "erased %d profile data paths; backup=%s\n", len(result.Removed), result.Backup)
	}
	return 0
}
