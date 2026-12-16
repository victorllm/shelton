package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"shelton/internal/app/agentops"
	"strings"
	"text/tabwriter"
	"time"

	"shelton/internal/checkpoint"
)

const checkpointUsage = `Usage:
  shelton checkpoint list [flags]
  shelton checkpoint rollback [flags] <checkpoint-id>
  shelton checkpoint rollback-session [flags] <session-id>
  shelton checkpoint audit [flags]

Inspect the shadow git repository that records pre-operation snapshots of the
workspace. Rollback restores the files a checkpointed file write or terminal
command changed; rollback-session restores every path touched by a session to
its earliest checkpoint. Rollback commands take the exclusive profile lock, so
stop "shelton serve" first; list and audit remain lock-free read-only views.

Flags:
  --workspace DIR     Workspace root (default: agent.workspace)
  --home DIR          Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME      Named profile (default: default)
  --config FILE       Explicit config.yaml path
  --json              print machine-readable JSON where supported

List flags:
  --session ID        only checkpoints recorded for this session
  --limit N           maximum checkpoints (default 200, max 500)

Rollback flags:
  --path PATH         restore only this workspace-relative path (repeatable).
                      Without --path, every path recorded for the checkpoint
                      or session is restored.

Audit flags:
  --limit N           number of newest events to show (default 50, max 500)

Checkpoints are disabled unless checkpoint.enabled is true. Sensitive files
(.env, private keys) and files above checkpoint.max_file_bytes are never
recorded. The shadow repository is bounded by checkpoint.max_repo_bytes and
checkpoint.max_checkpoints.
`

func runCheckpointCommand(args []string) int {
	return runCheckpoint(args, os.Stdout, os.Stderr)
}

func runCheckpoint(args []string, out, errOut io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(errOut, checkpointUsage)
		return 2
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(out, checkpointUsage)
		return 0
	case "list":
		return runCheckpointList(args[1:], out, errOut)
	case "rollback":
		return runCheckpointRollback(args[1:], out, errOut)
	case "rollback-session":
		return runCheckpointRollbackSession(args[1:], out, errOut)
	case "audit":
		return runCheckpointAudit(args[1:], out, errOut)
	default:
		fmt.Fprintf(errOut, "unknown checkpoint command %q\n\n", args[0])
		fmt.Fprint(errOut, checkpointUsage)
		return 2
	}
}

type checkpointFlags struct {
	home      string
	profile   string
	config    string
	workspace string
	json      bool
	limit     int
	session   string
	paths     pathList
}

type pathList []string

func (p *pathList) String() string { return strings.Join(*p, ",") }

func (p *pathList) Set(value string) error {
	if strings.TrimSpace(value) == "" {
		return errors.New("path must not be empty")
	}
	*p = append(*p, value)
	return nil
}

func (f *checkpointFlags) register(fs *flag.FlagSet, withJSON bool) {
	fs.StringVar(&f.home, "home", "", "Shelton home directory")
	fs.StringVar(&f.profile, "profile", "", "Named profile")
	fs.StringVar(&f.config, "config", "", "Explicit config.yaml path")
	fs.StringVar(&f.workspace, "workspace", "", "Workspace root")
	if withJSON {
		fs.BoolVar(&f.json, "json", false, "Print JSON")
	}
}

func (f *checkpointFlags) open() (*checkpoint.Manager, error) {
	return agentops.OpenCheckpointCLI(agentops.CheckpointCLIOptions{
		Home:       f.home,
		Profile:    f.profile,
		ConfigFile: f.config,
		Workspace:  f.workspace,
	})
}

func newCheckpointFlagSet(name string, errOut io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(errOut)
	return fs
}

func checkpointContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 2*time.Minute)
}

func runCheckpointList(args []string, out, errOut io.Writer) int {
	fs := newCheckpointFlagSet("checkpoint list", errOut)
	var flags checkpointFlags
	flags.register(fs, true)
	flags.limit = 200
	fs.StringVar(&flags.session, "session", "", "Filter by session id")
	fs.IntVar(&flags.limit, "limit", 200, "Maximum checkpoints")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(errOut, "usage: shelton checkpoint list [flags]")
		return 2
	}
	manager, err := flags.open()
	if err != nil {
		fmt.Fprintf(errOut, "checkpoint list: %v\n", err)
		return 1
	}
	ctx, cancel := checkpointContext()
	defer cancel()
	snapshots, err := manager.List(ctx, flags.session, flags.limit)
	if err != nil {
		fmt.Fprintf(errOut, "checkpoint list: %v\n", err)
		return 1
	}
	if flags.json {
		if err := printCheckpointJSON(out, snapshots); err != nil {
			fmt.Fprintf(errOut, "checkpoint list: %v\n", err)
			return 1
		}
		return 0
	}
	if len(snapshots) == 0 {
		fmt.Fprintln(out, "no checkpoints")
		return 0
	}
	writer := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(writer, "ID\tCREATED\tSESSION\tTOOL\tFILES\tPATHS\tSTATUS")
	for _, snapshot := range snapshots {
		status := "closed"
		if snapshot.Open {
			status = "open"
		}
		fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%d\t%d\t%s\n",
			shortCheckpointID(snapshot.ID),
			snapshot.CreatedAt.Local().Format("2006-01-02 15:04:05"),
			orDash(snapshot.SessionID),
			orDash(snapshot.Tool),
			snapshot.FileCount,
			len(snapshot.Paths),
			status)
	}
	if err := writer.Flush(); err != nil {
		fmt.Fprintf(errOut, "checkpoint list: %v\n", err)
		return 1
	}
	return 0
}

func runCheckpointRollback(args []string, out, errOut io.Writer) int {
	fs := newCheckpointFlagSet("checkpoint rollback", errOut)
	var flags checkpointFlags
	flags.register(fs, true)
	fs.Var(&flags.paths, "path", "Workspace-relative path to restore (repeatable)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(errOut, "usage: shelton checkpoint rollback [flags] <checkpoint-id>")
		return 2
	}
	release, err := lockProfileMutation(flags.home, flags.profile, flags.config)
	if err != nil {
		fmt.Fprintf(errOut, "checkpoint rollback: %v\n", err)
		return 1
	}
	defer release()
	manager, err := flags.open()
	if err != nil {
		fmt.Fprintf(errOut, "checkpoint rollback: %v\n", err)
		return 1
	}
	ctx, cancel := checkpointContext()
	defer cancel()
	result, err := manager.Rollback(ctx, fs.Arg(0), flags.paths)
	printRestoreResult(out, errOut, "checkpoint rollback", result, err, flags.json)
	if err != nil {
		return 1
	}
	return 0
}

func runCheckpointRollbackSession(args []string, out, errOut io.Writer) int {
	fs := newCheckpointFlagSet("checkpoint rollback-session", errOut)
	var flags checkpointFlags
	flags.register(fs, true)
	fs.Var(&flags.paths, "path", "Workspace-relative path to restore (repeatable)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(errOut, "usage: shelton checkpoint rollback-session [flags] <session-id>")
		return 2
	}
	release, err := lockProfileMutation(flags.home, flags.profile, flags.config)
	if err != nil {
		fmt.Fprintf(errOut, "checkpoint rollback-session: %v\n", err)
		return 1
	}
	defer release()
	manager, err := flags.open()
	if err != nil {
		fmt.Fprintf(errOut, "checkpoint rollback-session: %v\n", err)
		return 1
	}
	ctx, cancel := checkpointContext()
	defer cancel()
	result, err := manager.RollbackSession(ctx, fs.Arg(0), flags.paths)
	printRestoreResult(out, errOut, "checkpoint rollback-session", result, err, flags.json)
	if err != nil {
		return 1
	}
	return 0
}

func printRestoreResult(out, errOut io.Writer, name string, result checkpoint.RestoreResult, err error, asJSON bool) {
	if asJSON {
		if encodeErr := printCheckpointJSON(out, result); encodeErr != nil {
			fmt.Fprintf(errOut, "%s: %v\n", name, encodeErr)
		}
	} else {
		if result.Incomplete {
			fmt.Fprintln(out, "warning: the session has an open checkpoint; only completed changes were considered")
		}
		for _, path := range result.Restored {
			fmt.Fprintf(out, "restored %s\n", path)
		}
		for _, path := range result.Deleted {
			fmt.Fprintf(out, "deleted  %s\n", path)
		}
		for _, path := range result.Skipped {
			fmt.Fprintf(out, "skipped  %s\n", path)
		}
		for _, path := range result.Errors {
			fmt.Fprintf(errOut, "error    %s\n", path)
		}
		if len(result.Restored)+len(result.Deleted)+len(result.Skipped) == 0 && len(result.Errors) == 0 {
			fmt.Fprintln(out, "no changes to restore")
		}
	}
	if err != nil {
		fmt.Fprintf(errOut, "%s: %v\n", name, err)
	}
}

func runCheckpointAudit(args []string, out, errOut io.Writer) int {
	fs := newCheckpointFlagSet("checkpoint audit", errOut)
	var flags checkpointFlags
	flags.register(fs, true)
	flags.limit = 50
	fs.IntVar(&flags.limit, "limit", 50, "Maximum audit events")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(errOut, "usage: shelton checkpoint audit [flags]")
		return 2
	}
	manager, err := flags.open()
	if err != nil {
		fmt.Fprintf(errOut, "checkpoint audit: %v\n", err)
		return 1
	}
	ctx, cancel := checkpointContext()
	defer cancel()
	events, err := manager.Audit(ctx, flags.limit)
	if err != nil {
		fmt.Fprintf(errOut, "checkpoint audit: %v\n", err)
		return 1
	}
	if flags.json {
		if err := printCheckpointJSON(out, events); err != nil {
			fmt.Fprintf(errOut, "checkpoint audit: %v\n", err)
			return 1
		}
		return 0
	}
	if len(events) == 0 {
		fmt.Fprintln(out, "no audit events")
		return 0
	}
	writer := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(writer, "TIME\tEVENT\tCHECKPOINT\tSESSION\tTOOL\tPATHS\tDETAIL")
	for _, event := range events {
		fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\t%d\t%s\n",
			event.Time.Local().Format("2006-01-02 15:04:05"),
			event.Event,
			orDash(shortCheckpointID(event.SnapshotID)),
			orDash(event.SessionID),
			orDash(event.Tool),
			event.Paths,
			orDash(event.Detail))
	}
	if err := writer.Flush(); err != nil {
		fmt.Fprintf(errOut, "checkpoint audit: %v\n", err)
		return 1
	}
	return 0
}

func printCheckpointJSON(out io.Writer, value any) error {
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

func shortCheckpointID(id string) string {
	if len(id) <= 12 {
		return id
	}
	return id[:12]
}

func orDash(value string) string {
	if value == "" {
		return "-"
	}
	return value
}
