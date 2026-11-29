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
	"text/tabwriter"
	"time"

	"shelton/internal/app"
	"shelton/internal/model"
)

const usageCommandUsage = `Usage:
  shelton usage [flags]

Aggregate model usage and estimated cost for the current profile. The command
opens the profile database read-only, so it can run while "shelton serve" owns
the profile.

Flags:
  --today          only events since 00:00 UTC today
  --session ID     only one session segment
  --model NAME     only one model id
  --since TIME     inclusive lower bound: RFC3339, YYYY-MM-DD or Unix seconds
  --until TIME     exclusive upper bound, same formats
  --json           print the complete summary as JSON
  --home DIR       Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME   Named profile (default: default)
  --config FILE    Explicit config.yaml path

Cost is an estimate from model.pricing in config.yaml; unpriced models report
zero cost while still counting tokens.
`

// runUsageCommand implements `shelton usage`.
func runUsageCommand(args []string) int {
	return runUsage(args, os.Stdout, os.Stderr)
}

func runUsage(args []string, out, errOut io.Writer) int {
	if len(args) == 1 && args[0] == "help" {
		fmt.Fprint(out, usageCommandUsage)
		return 0
	}
	fs := flag.NewFlagSet("usage", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, usageCommandUsage) }
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	today := fs.Bool("today", false, "only events since 00:00 UTC today")
	sessionID := fs.String("session", "", "session segment filter")
	modelName := fs.String("model", "", "model id filter")
	since := fs.String("since", "", "inclusive lower time bound")
	until := fs.String("until", "", "exclusive upper time bound")
	asJSON := fs.Bool("json", false, "print JSON")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(errOut, "unexpected argument %q\n\n", fs.Arg(0))
		fmt.Fprint(errOut, usageCommandUsage)
		return 2
	}

	parsedSince, err := parseSessionTime(*since)
	if err != nil {
		fmt.Fprintf(errOut, "--since: %v\n", err)
		return 2
	}
	parsedUntil, err := parseSessionTime(*until)
	if err != nil {
		fmt.Fprintf(errOut, "--until: %v\n", err)
		return 2
	}
	if *today {
		if parsedSince != nil {
			fmt.Fprintln(errOut, "--today cannot be combined with --since")
			return 2
		}
		start := time.Now().UTC().Truncate(24 * time.Hour)
		parsedSince = &start
	}
	filter := model.UsageFilter{
		Since:     parsedSince,
		Until:     parsedUntil,
		SessionID: strings.TrimSpace(*sessionID),
		Model:     strings.TrimSpace(*modelName),
	}
	if err := filter.Validate(); err != nil {
		fmt.Fprintf(errOut, "%v\n", err)
		return 2
	}

	err = app.UsageCLI(context.Background(), app.UsageCLIOptions{
		Home:       *home,
		Profile:    *profile,
		ConfigFile: *configFile,
	}, func(ctx context.Context, service *app.UsageService) error {
		summary, queryErr := service.Summary(ctx, filter)
		if queryErr != nil {
			return queryErr
		}
		if *asJSON {
			encoded, encodeErr := json.MarshalIndent(summary, "", "  ")
			if encodeErr != nil {
				return encodeErr
			}
			fmt.Fprintln(out, string(encoded))
			return nil
		}
		fmt.Fprintf(out, "Scope: %s\n", usageScope(filter))
		writeUsageSummary(out, summary)
		return nil
	})
	if err != nil {
		fmt.Fprintf(errOut, "shelton usage: %v\n", err)
		return 1
	}
	return 0
}

func writeUsageSummary(out io.Writer, summary model.UsageSummary) {
	fmt.Fprintf(out, "Calls: %d\n", summary.Calls)
	fmt.Fprintf(out, "Tokens: input=%d output=%d cache_read=%d cache_write=%d reasoning=%d\n",
		summary.Usage.InputTokens,
		summary.Usage.OutputTokens,
		summary.Usage.CacheReadTokens,
		summary.Usage.CacheWriteTokens,
		summary.Usage.ReasoningTokens,
	)
	fmt.Fprintf(out, "Estimated cost: $%.6f\n", summary.Usage.CostUSD)
	if summary.Calls == 0 {
		return
	}
	writeUsageGroups(out, "By model", "MODEL", summary.ByModel)
	writeUsageGroups(out, "By day (UTC)", "DAY", summary.ByDay)
}

func writeUsageGroups(out io.Writer, title, keyHeader string, groups []model.UsageGroup) {
	if len(groups) == 0 {
		return
	}
	fmt.Fprintf(out, "\n%s:\n", title)
	table := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintf(table, "%s\tCALLS\tINPUT\tOUTPUT\tCACHE_READ\tCACHE_WRITE\tREASONING\tCOST_USD\n", keyHeader)
	for _, group := range groups {
		key := group.Key
		if key == "" {
			key = "(unknown)"
		}
		fmt.Fprintf(table, "%s\t%d\t%d\t%d\t%d\t%d\t%d\t%.6f\n",
			key,
			group.Calls,
			group.Usage.InputTokens,
			group.Usage.OutputTokens,
			group.Usage.CacheReadTokens,
			group.Usage.CacheWriteTokens,
			group.Usage.ReasoningTokens,
			group.Usage.CostUSD,
		)
	}
	_ = table.Flush()
}

func usageScope(filter model.UsageFilter) string {
	parts := make([]string, 0, 4)
	if filter.Since != nil {
		parts = append(parts, "since "+filter.Since.UTC().Format(time.RFC3339))
	}
	if filter.Until != nil {
		parts = append(parts, "until "+filter.Until.UTC().Format(time.RFC3339))
	}
	if filter.SessionID != "" {
		parts = append(parts, "session "+filter.SessionID)
	}
	if filter.Model != "" {
		parts = append(parts, "model "+filter.Model)
	}
	if len(parts) == 0 {
		return "all recorded usage"
	}
	return strings.Join(parts, ", ")
}
