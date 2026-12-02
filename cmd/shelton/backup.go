package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"shelton/internal/app"
)

const backupUsage = `Usage:
  shelton backup [flags]

Create a consistent profile backup (state.db, config.yaml, SOUL.md, memories,
skills and skill-bundles) as a tar.gz archive. The profile lock is held, so
stop "shelton serve" first. .env, checkpoints, artifacts, logs, gateway state,
run files and curator state are excluded.

Flags:
  --out FILE       Output archive (default: <home>/backups/shelton-backup-<UTC>.tar.gz)
  --force          Replace an existing output file
  --json           Print the result as JSON
  --home DIR       Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME   Named profile (default: default)
  --config FILE    Explicit config.yaml path
`

const restoreUsage = `Usage:
  shelton restore --from FILE --yes [flags]

Restore a profile backup. The profile lock is held, so stop "shelton serve"
first. Existing state.db, config.yaml, SOUL.md, memories, skills and
skill-bundles are moved to <home>/backups/pre-restore-<UTC>/ instead of being
deleted. .env and unmanaged files are left untouched.

Flags:
  --from FILE      Backup archive created by "shelton backup"
  --yes            Confirm that profile data may be replaced
  --json           Print the result as JSON
  --home DIR       Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME   Named profile (default: default)
`

// runBackupCommand implements `shelton backup`.
func runBackupCommand(args []string) int {
	return runBackup(args, os.Stdout, os.Stderr)
}

func runBackup(args []string, out, errOut io.Writer) int {
	if len(args) == 1 && args[0] == "help" {
		fmt.Fprint(out, backupUsage)
		return 0
	}
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, backupUsage) }
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	outPath := fs.String("out", "", "Output archive path")
	force := fs.Bool("force", false, "Replace an existing output file")
	asJSON := fs.Bool("json", false, "Print JSON")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(errOut, "unexpected argument %q\n\n", fs.Arg(0))
		fmt.Fprint(errOut, backupUsage)
		return 2
	}

	result, err := app.BackupCLI(context.Background(), app.BackupOptions{
		Home:       *home,
		Profile:    *profile,
		ConfigFile: *configFile,
		Version:    version,
		Out:        *outPath,
		Force:      *force,
	})
	if err != nil {
		fmt.Fprintf(errOut, "shelton backup: %v\n", err)
		return 1
	}
	if *asJSON {
		encoded, encodeErr := json.MarshalIndent(result, "", "  ")
		if encodeErr != nil {
			fmt.Fprintf(errOut, "shelton backup: %v\n", encodeErr)
			return 1
		}
		fmt.Fprintln(out, string(encoded))
		return 0
	}
	fmt.Fprintf(out, "Backup: %s\nSize: %d bytes\nSchema: %d\nCreated: %s\n",
		result.Path, result.SizeBytes, result.SchemaVersion,
		result.CreatedAt.Format("2006-01-02T15:04:05Z07:00"))
	fmt.Fprintln(out, "Excluded: .env, checkpoints, artifacts, logs, gateway, run, curator")
	return 0
}

// runRestoreCommand implements `shelton restore`.
func runRestoreCommand(args []string) int {
	return runRestore(args, os.Stdout, os.Stderr)
}

func runRestore(args []string, out, errOut io.Writer) int {
	if len(args) == 1 && args[0] == "help" {
		fmt.Fprint(out, restoreUsage)
		return 0
	}
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, restoreUsage) }
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	from := fs.String("from", "", "Backup archive path")
	yes := fs.Bool("yes", false, "Confirm replacing profile data")
	asJSON := fs.Bool("json", false, "Print JSON")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(errOut, "unexpected argument %q\n\n", fs.Arg(0))
		fmt.Fprint(errOut, restoreUsage)
		return 2
	}
	if *from == "" {
		fmt.Fprintf(errOut, "--from is required\n\n")
		fmt.Fprint(errOut, restoreUsage)
		return 2
	}

	result, err := app.RestoreCLI(context.Background(), app.RestoreOptions{
		Home:    *home,
		Profile: *profile,
		From:    *from,
		Version: version,
		Yes:     *yes,
	})
	if err != nil {
		fmt.Fprintf(errOut, "shelton restore: %v\n", err)
		return 1
	}
	if *asJSON {
		encoded, encodeErr := json.MarshalIndent(result, "", "  ")
		if encodeErr != nil {
			fmt.Fprintf(errOut, "shelton restore: %v\n", encodeErr)
			return 1
		}
		fmt.Fprintln(out, string(encoded))
		return 0
	}
	fmt.Fprintf(out, "Restored: %s\n", strings.Join(result.Restored, ", "))
	fmt.Fprintf(out, "Schema: %d\n", result.SchemaVersion)
	if result.PreviousData != "" {
		fmt.Fprintf(out, "Previous data: %s\n", result.PreviousData)
	}
	fmt.Fprintln(out, "Next: review config.yaml and .env, run 'shelton doctor', then start the service.")
	return 0
}
