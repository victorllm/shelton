// Command shelton is the single binary entry point for the Shelton agent.
//
// M2 provides version output, config check, the resident runtime with its
// local API, and the attach client. The standalone chat frontend remains
// available for compatibility. The gateway and scheduler are wired in later
// milestones.
package main

import (
	"fmt"
	"os"
	"runtime"
	// Embed the IANA timezone database so cron schedules with a named zone
	// work on Windows and in minimal container images without tzdata.
	_ "time/tzdata"
)

// Build metadata is injected with -ldflags by the Makefile.
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	if len(os.Args) < 2 {
		printVersion()
		return
	}

	switch os.Args[1] {
	case "version", "--version", "-v":
		printVersion()
	case "model":
		os.Exit(runModelCommand(os.Args[2:]))
	case "config":
		os.Exit(runConfigCommand(os.Args[2:]))
	case "chat":
		os.Exit(runChatCommand(os.Args[2:]))
	case "serve":
		os.Exit(runServeCommand(os.Args[2:]))
	case "attach":
		os.Exit(runAttachCommand(os.Args[2:]))
	case "acp":
		os.Exit(runACPCommand(os.Args[2:]))
	case "pairing":
		os.Exit(runPairingCommand(os.Args[2:]))
	case "cron":
		os.Exit(runCronCommand(os.Args[2:]))
	case "skills":
		os.Exit(runSkillsCommand(os.Args[2:]))
	case "curator":
		os.Exit(runCuratorCommand(os.Args[2:]))
	case "checkpoint":
		os.Exit(runCheckpointCommand(os.Args[2:]))
	case "session":
		os.Exit(runSessionCommand(os.Args[2:]))
	case "attachments":
		os.Exit(runAttachmentsCommand(os.Args[2:]))
	case "audit":
		os.Exit(runAuditCommand(os.Args[2:]))
	case "approvals":
		os.Exit(runApprovalsCommand(os.Args[2:], os.Stdout, os.Stderr))
	case "profile":
		os.Exit(runProfileCommand(os.Args[2:], os.Stdout, os.Stderr))
	case "paseo":
		os.Exit(runPaseoCommand(os.Args[2:], os.Stdout, os.Stderr))
	case "status":
		os.Exit(runStatusCommand(os.Args[2:], os.Stdout, os.Stderr))
	case "completion":
		os.Exit(runCompletionCommand(os.Args[2:], os.Stdout, os.Stderr))
	case "update":
		os.Exit(runUpdateCommand(os.Args[2:], os.Stdout, os.Stderr))
	case "usage":
		os.Exit(runUsageCommand(os.Args[2:]))
	case "doctor":
		os.Exit(runDoctorCommand(os.Args[2:]))
	case "backup":
		os.Exit(runBackupCommand(os.Args[2:]))
	case "restore":
		os.Exit(runRestoreCommand(os.Args[2:]))
	case "help", "--help", "-h":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", os.Args[1])
		printUsage()
		os.Exit(2)
	}
}

func printVersion() {
	fmt.Printf(
		"shelton %s (commit %s, built %s, %s/%s)\n",
		version, commit, date, runtime.GOOS, runtime.GOARCH,
	)
}

func printUsage() {
	fmt.Print(`Usage:
  shelton                     Print version
  shelton version             Print version
  shelton serve               Start the resident runtime and local API
  shelton attach              Attach to a running resident runtime
  shelton acp                 Run the ACP v1 editor bridge over stdio
  shelton chat                Start a standalone conversation session
  shelton pairing             Manage gateway DM pairing grants
  shelton cron                Manage scheduled jobs
  shelton skills              Install, verify and bundle profile skills
  shelton curator             Review skill usage and memory suggestions
  shelton checkpoint          Inspect and roll back workspace snapshots
  shelton model list          List configured models
  shelton session search      Search past messages in the profile database
  shelton attachments         Inspect and prune the attachment store
  shelton audit               Query redacted tool and approval audit records
  shelton approvals revoke    Revoke one persisted shell always grant
  shelton profile export      Export readable profile data without secrets
  shelton profile erase       Preview/erase profile data after a backup
  shelton paseo doctor        Check the Paseo ACP provider and runtime
  shelton status              Show runtime, database and queue status
  shelton completion          Print bash/zsh/fish completion
  shelton update              Check or install a newer release
  shelton usage               Aggregate token usage and estimated cost
  shelton doctor              Check config, permissions, database and disk
  shelton backup              Back up the profile (stop serve first)
  shelton restore             Restore a profile backup (stop serve first)
  shelton config check        Validate config, home and profile resolution
  shelton help                Show this help

Serve flags:
  --socket PATH               Unix socket path override
  --listen ADDR               unix:/path or tcp://127.0.0.1:port
  --token-file PATH           TCP bearer token file
  --home DIR                  Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME              Named profile (default: default)
  --config FILE               Explicit config.yaml path

Attach flags:
  --session KEY               Session key or local user (default: cli:local:default)
  --socket PATH               Unix socket path override
  --server URL                TCP local API base URL (loopback only)
  --token TOKEN               TCP bearer token
  --token-file PATH           TCP bearer token file
  --home DIR                  Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME              Named profile (default: default)
  --config FILE               Explicit config.yaml path

ACP flags:
  --socket PATH               Unix socket path override
  --server URL                TCP local API base URL (loopback only)
  --token TOKEN               TCP bearer token
  --token-file PATH           TCP bearer token file
  --home DIR                  Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME              Named profile (default: default)
  --config FILE               Explicit config.yaml path

Chat flags:
  -q                          Read all stdin, run one turn and exit
  --resume SESSION            Resume an existing session id
  --standalone                Standalone runtime (default; the only mode)
  --home DIR                  Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME              Named profile (default: default)
  --config FILE               Explicit config.yaml path

Pairing commands:
  shelton pairing list        Show pending and approved DM pairings
  shelton pairing approve P CODE
  shelton pairing revoke P USER
  --home DIR                  Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME              Named profile (default: default)

Cron commands:
  shelton cron list|show|add|pause|resume|run|delete|runs
  Run "shelton cron help" for schedule, prompt, script and delivery flags.
  The profile lock is held, so stop "shelton serve" first.

Skills commands:
  shelton skills list|install|lock|verify
  shelton skills bundle list|show|create|delete
  Import from https/github/official, verify lock.json, and manage bundles.
  Run "shelton skills help" for sources and flags.

Session commands:
  shelton session search [flags] <query>
  Search raw messages with time/source/session filters and scroll cursors.
  Run "shelton session help" for flags. The profile lock is held, so stop
  "shelton serve" first.

Usage commands:
  shelton usage [flags]
  Aggregate model calls, tokens and estimated cost. The database is opened
  read-only, so it works while serve is active. Run "shelton usage help".

Doctor commands:
  shelton doctor [flags]
  Check config, permissions, database integrity, migrations, lock and disk.
  Add --connectivity to probe the default model. Run "shelton doctor help".

Backup commands:
  shelton backup [flags]
  Write a profile archive; stop "shelton serve" first. Run "shelton backup help".
  shelton restore --from FILE --yes [flags]
  Restore a profile archive; existing data is moved to backups/pre-restore-*.

Config check flags:
  --home DIR                  Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME              Named profile (default: default)
  --config FILE               Explicit config.yaml path
`)
}
