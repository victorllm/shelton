package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"shelton/internal/app"
	"shelton/internal/curator"
)

const curatorUsage = `Usage:
  shelton curator status [flags]
  shelton curator suggestions [flags]
  shelton curator review [flags]
  shelton curator apply <id>
  shelton curator dismiss <id>
  shelton curator rollback <id>
  shelton curator audit [flags]

Review recorded skill usage and memory pressure, inspect or confirm curator
suggestions, and roll back memory changes. State lives under <home>/curator/.

Suggestions are advisory by default. memory.auto_curate only applies small
memory_add suggestions; every applied change is backed up for rollback and
recorded in audit.jsonl.

Flags:
  --json              print machine-readable JSON where supported
  --home DIR          Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME      Named profile (default: default)
  --config FILE       Explicit config.yaml path

Suggestions flags:
  --all               include applied, dismissed and rolled-back suggestions

Review flags:
  --session ID        review this session's recent messages with
                      auxiliary.curator when configured

Audit flags:
  --limit N           number of newest events to show (default 50, max 500)

"curator review" always runs deterministic checks; the auxiliary model is only
called when auxiliary.curator is configured and --session is set.
`

// runCuratorCommand implements `shelton curator`.
func runCuratorCommand(args []string) int {
	return runCurator(args, os.Stdout, os.Stderr)
}

func runCurator(args []string, out, errOut io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(errOut, curatorUsage)
		return 2
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(out, curatorUsage)
		return 0
	case "status":
		return runCuratorStatus(args[1:], out, errOut)
	case "suggestions":
		return runCuratorSuggestions(args[1:], out, errOut)
	case "review":
		return runCuratorReview(args[1:], out, errOut)
	case "apply":
		return runCuratorApply(args[1:], out, errOut)
	case "dismiss":
		return runCuratorDismiss(args[1:], out, errOut)
	case "rollback":
		return runCuratorRollback(args[1:], out, errOut)
	case "audit":
		return runCuratorAudit(args[1:], out, errOut)
	default:
		fmt.Fprintf(errOut, "unknown curator command %q\n\n", args[0])
		fmt.Fprint(errOut, curatorUsage)
		return 2
	}
}

type curatorFlags struct {
	home    string
	profile string
	config  string
	json    bool
}

func (f *curatorFlags) register(fs *flag.FlagSet, withJSON bool) {
	fs.StringVar(&f.home, "home", "", "Shelton home directory")
	fs.StringVar(&f.profile, "profile", "", "Named profile")
	fs.StringVar(&f.config, "config", "", "Explicit config.yaml path")
	if withJSON {
		fs.BoolVar(&f.json, "json", false, "Print JSON")
	}
}

func (f *curatorFlags) open() (*app.CuratorCLIService, error) {
	return app.OpenCuratorCLI(app.CuratorCLIOptions{
		Home:       f.home,
		Profile:    f.profile,
		ConfigFile: f.config,
	})
}

func newCuratorFlagSet(name string, errOut io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(errOut)
	return fs
}

func runCuratorStatus(args []string, out, errOut io.Writer) int {
	fs := newCuratorFlagSet("curator status", errOut)
	var flags curatorFlags
	flags.register(fs, true)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	service, err := flags.open()
	if err != nil {
		fmt.Fprintf(errOut, "curator status: %v\n", err)
		return 1
	}
	defer service.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	snapshot, err := service.Service.Snapshot(ctx)
	if err != nil {
		fmt.Fprintf(errOut, "curator status: %v\n", err)
		return 1
	}
	if flags.json {
		return printCuratorJSON(out, errOut, snapshot)
	}
	fmt.Fprintf(out, "Curator: %s\n", service.Paths.CuratorDir())
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "MEMORY\tUSAGE\tPERCENT")
	for _, memory := range snapshot.Memory {
		fmt.Fprintf(tw, "%s\t%d/%d\t%d%%\n", memoryFileName(memory.Target), memory.Chars, memory.Limit, memory.Percent)
	}
	if err := tw.Flush(); err != nil {
		return 1
	}
	fmt.Fprintln(out)
	if len(snapshot.Skills) == 0 {
		fmt.Fprintln(out, "Skills: none recorded yet")
	} else {
		fmt.Fprintln(out, "Skills:")
		tw = tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "  NAME\tLOADS\tFAILURES\tTOKENS\tAVG\tLAST USED")
		for _, stat := range snapshot.Skills {
			last := "-"
			if !stat.LastUsedAt.IsZero() {
				last = stat.LastUsedAt.UTC().Format(time.RFC3339)
			}
			fmt.Fprintf(tw, "  %s\t%d\t%d\t%d\t%d\t%s\n",
				stat.Name, stat.Loads, stat.Failures, stat.Tokens, stat.AverageTokens(), last)
		}
		if err := tw.Flush(); err != nil {
			return 1
		}
	}
	applied, dismissed, rolled := 0, 0, 0
	for _, suggestion := range snapshot.Suggestions {
		switch suggestion.Status {
		case curator.StatusApplied:
			applied++
		case curator.StatusDismissed:
			dismissed++
		case curator.StatusRolledBack:
			rolled++
		}
	}
	fmt.Fprintf(out, "\nSuggestions: %d pending, %d applied, %d dismissed, %d rolled back\n",
		snapshot.Pending, applied, dismissed, rolled)
	return 0
}

func runCuratorSuggestions(args []string, out, errOut io.Writer) int {
	fs := newCuratorFlagSet("curator suggestions", errOut)
	var flags curatorFlags
	flags.register(fs, true)
	all := fs.Bool("all", false, "Include resolved suggestions")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	service, err := flags.open()
	if err != nil {
		fmt.Fprintf(errOut, "curator suggestions: %v\n", err)
		return 1
	}
	defer service.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	suggestions, err := service.Service.List(ctx)
	if err != nil {
		fmt.Fprintf(errOut, "curator suggestions: %v\n", err)
		return 1
	}
	if !*all {
		filtered := suggestions[:0]
		for _, suggestion := range suggestions {
			if suggestion.Status == curator.StatusPending {
				filtered = append(filtered, suggestion)
			}
		}
		suggestions = filtered
	}
	if flags.json {
		return printCuratorJSON(out, errOut, suggestions)
	}
	if len(suggestions) == 0 {
		fmt.Fprintln(out, "No suggestions.")
		return 0
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tKIND\tSUBJECT\tSTATUS\tCREATED\tDETAIL\tREASON")
	for _, suggestion := range suggestions {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			suggestion.ID,
			suggestion.Kind,
			curatorSubject(suggestion),
			suggestion.Status,
			suggestion.CreatedAt.UTC().Format(time.RFC3339),
			trimForTable(curatorDetail(suggestion), 60),
			trimForTable(suggestion.Reason, 70),
		)
	}
	if err := tw.Flush(); err != nil {
		return 1
	}
	return 0
}

func runCuratorReview(args []string, out, errOut io.Writer) int {
	fs := newCuratorFlagSet("curator review", errOut)
	var flags curatorFlags
	flags.register(fs, true)
	sessionID := fs.String("session", "", "Session id to review with the auxiliary model")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	release, err := lockProfileMutation(flags.home, flags.profile, flags.config)
	if err != nil {
		fmt.Fprintf(errOut, "curator review: %v\n", err)
		return 1
	}
	defer release()
	service, err := flags.open()
	if err != nil {
		fmt.Fprintf(errOut, "curator review: %v\n", err)
		return 1
	}
	defer service.Close()
	if warning := service.ModelWarning(); warning != "" {
		fmt.Fprintf(errOut, "warning: %s\n", warning)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	result, err := service.Service.Review(ctx, *sessionID)
	if err != nil {
		fmt.Fprintf(errOut, "curator review: %v\n", err)
		return 1
	}
	if flags.json {
		if code := printCuratorJSON(out, errOut, result); code != 0 {
			return code
		}
	} else {
		modelState := "skipped (set --session and configure auxiliary.curator)"
		switch {
		case result.ModelUsed:
			modelState = "used"
		case result.ModelError != "":
			modelState = "failed: " + result.ModelError
		}
		fmt.Fprintf(out, "Review: %d new suggestion(s), %d auto-applied; model review %s\n",
			len(result.Suggestions), result.AutoApplied, modelState)
		for _, suggestion := range result.Suggestions {
			fmt.Fprintf(out, "  %s  %s  %s  %s\n",
				suggestion.ID, suggestion.Kind, curatorSubject(suggestion), suggestion.Status)
		}
	}
	if result.ModelError != "" && !flags.json {
		fmt.Fprintf(errOut, "model review failed: %s\n", result.ModelError)
	}
	return 0
}

func runCuratorApply(args []string, out, errOut io.Writer) int {
	return runCuratorMutation("apply", args, out, errOut)
}

func runCuratorDismiss(args []string, out, errOut io.Writer) int {
	return runCuratorMutation("dismiss", args, out, errOut)
}

func runCuratorRollback(args []string, out, errOut io.Writer) int {
	return runCuratorMutation("rollback", args, out, errOut)
}

func runCuratorMutation(name string, args []string, out, errOut io.Writer) int {
	fs := newCuratorFlagSet("curator "+name, errOut)
	var flags curatorFlags
	flags.register(fs, false)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintf(errOut, "usage: shelton curator %s <id>\n", name)
		return 2
	}
	release, err := lockProfileMutation(flags.home, flags.profile, flags.config)
	if err != nil {
		fmt.Fprintf(errOut, "curator %s: %v\n", name, err)
		return 1
	}
	defer release()
	service, err := flags.open()
	if err != nil {
		fmt.Fprintf(errOut, "curator %s: %v\n", name, err)
		return 1
	}
	defer service.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	id := fs.Arg(0)
	var updated curator.Suggestion
	switch name {
	case "apply":
		updated, err = service.Service.Apply(ctx, id)
	case "dismiss":
		updated, err = service.Service.Dismiss(ctx, id)
	case "rollback":
		updated, err = service.Service.Rollback(ctx, id)
	}
	if err != nil {
		fmt.Fprintf(errOut, "curator %s: %v\n", name, err)
		return 1
	}
	fmt.Fprintf(out, "%s  %s  %s  %s\n", updated.ID, updated.Kind, curatorSubject(updated), updated.Status)
	return 0
}

func runCuratorAudit(args []string, out, errOut io.Writer) int {
	fs := newCuratorFlagSet("curator audit", errOut)
	var flags curatorFlags
	flags.register(fs, true)
	limit := fs.Int("limit", 50, "Number of newest events")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	service, err := flags.open()
	if err != nil {
		fmt.Fprintf(errOut, "curator audit: %v\n", err)
		return 1
	}
	defer service.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	events, err := service.Service.Audit(ctx, *limit)
	if err != nil {
		fmt.Fprintf(errOut, "curator audit: %v\n", err)
		return 1
	}
	if flags.json {
		return printCuratorJSON(out, errOut, events)
	}
	if len(events) == 0 {
		fmt.Fprintln(out, "No audit events.")
		return 0
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TIME\tEVENT\tID\tKIND\tDETAIL")
	for _, event := range events {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
			event.Time.UTC().Format(time.RFC3339), event.Event,
			event.SuggestionID, event.Kind, trimForTable(event.Detail, 80))
	}
	if err := tw.Flush(); err != nil {
		return 1
	}
	return 0
}

func printCuratorJSON(out, errOut io.Writer, value any) int {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		fmt.Fprintf(errOut, "encode JSON: %v\n", err)
		return 1
	}
	if _, err := out.Write(append(data, '\n')); err != nil {
		return 1
	}
	return 0
}

func curatorDetail(suggestion curator.Suggestion) string {
	switch suggestion.Kind {
	case curator.KindMemoryReplace:
		return suggestion.Entry + " -> " + suggestion.NewEntry
	case curator.KindMemoryAdd, curator.KindMemoryRemove:
		return suggestion.Entry
	default:
		return ""
	}
}

func curatorSubject(suggestion curator.Suggestion) string {
	if suggestion.Skill != "" {
		return "skill:" + suggestion.Skill
	}
	if suggestion.Target != "" {
		return memoryFileName(suggestion.Target)
	}
	return "-"
}

func memoryFileName(target string) string {
	if target == "user" {
		return "USER.md"
	}
	return "MEMORY.md"
}

func trimForTable(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}
