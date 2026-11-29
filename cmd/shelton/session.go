package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"shelton/internal/app"
	"shelton/internal/model"
)

const sessionUsage = `Usage:
  shelton session search [flags] <query>

Search raw messages in the current profile's conversation history. Results are
newest-first and include the matched message plus surrounding context. The
command opens the profile database directly and holds the profile lock, so stop
"shelton serve" first.

Search flags:
  --limit N        matches to return (default 10, max 50)
  --context N      messages of context on each side (default 2, max 10)
  --before TIME    exclusive upper bound: RFC3339, YYYY-MM-DD or Unix seconds
  --after TIME     inclusive lower bound, same formats
  --source NAME    cli, gateway, telegram, webhook, cron, subagent or api
  --session ID     only this session segment
  --scroll TOKEN   next_scroll/prev_scroll cursor from a previous search
  --json           print the complete result as JSON

Other flags:
  --home DIR       Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME   Named profile (default: default)
  --config FILE    Explicit config.yaml path
`

const sessionContextRunes = 2000

// runSessionCommand implements `shelton session`.
func runSessionCommand(args []string) int {
	return runSession(args, os.Stdout, os.Stderr)
}

func runSession(args []string, out, errOut io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(errOut, sessionUsage)
		return 2
	}
	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(out, sessionUsage)
		return 0
	}
	if args[0] != "search" {
		fmt.Fprintf(errOut, "unknown session command %q\n\n", args[0])
		fmt.Fprint(errOut, sessionUsage)
		return 2
	}

	fs := flag.NewFlagSet("session search", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, sessionUsage) }
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	limit := fs.Int("limit", 10, "number of matches")
	contextSize := fs.Int("context", 2, "context messages on each side")
	before := fs.String("before", "", "exclusive upper time bound")
	after := fs.String("after", "", "inclusive lower time bound")
	source := fs.String("source", "", "session source filter")
	sessionID := fs.String("session", "", "session segment filter")
	scroll := fs.String("scroll", "", "opaque pagination cursor")
	asJSON := fs.Bool("json", false, "print JSON")

	flags, operands := splitSessionArgs(args[1:])
	if err := fs.Parse(flags); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	query := strings.TrimSpace(strings.Join(operands, " "))
	if query == "" {
		fmt.Fprintln(errOut, "usage: shelton session search [flags] <query>")
		return 2
	}
	if *limit < 1 || *limit > 50 {
		fmt.Fprintln(errOut, "--limit must be between 1 and 50")
		return 2
	}
	if *contextSize < 0 || *contextSize > 10 {
		fmt.Fprintln(errOut, "--context must be between 0 and 10")
		return 2
	}
	parsedBefore, err := parseSessionTime(*before)
	if err != nil {
		fmt.Fprintf(errOut, "--before: %v\n", err)
		return 2
	}
	parsedAfter, err := parseSessionTime(*after)
	if err != nil {
		fmt.Fprintf(errOut, "--after: %v\n", err)
		return 2
	}
	if parsedBefore != nil && parsedAfter != nil && !parsedAfter.Before(*parsedBefore) {
		fmt.Fprintln(errOut, "--after must be earlier than --before")
		return 2
	}
	sourceFilter := model.Source(strings.TrimSpace(*source))
	if sourceFilter != "" && !sourceFilter.Valid() {
		fmt.Fprintf(errOut, "invalid --source %q\n", sourceFilter)
		return 2
	}

	request := model.SessionSearchQuery{
		Query:     query,
		Limit:     *limit,
		Context:   *contextSize,
		After:     parsedAfter,
		Before:    parsedBefore,
		Source:    sourceFilter,
		SessionID: strings.TrimSpace(*sessionID),
		Scroll:    strings.TrimSpace(*scroll),
	}
	err = app.SessionSearchCLI(context.Background(), app.SessionCLIOptions{
		Home:       *home,
		Profile:    *profile,
		ConfigFile: *configFile,
		Version:    version,
	}, func(ctx context.Context, service *app.SessionSearchService) error {
		result, err := service.Search(ctx, request)
		if err != nil {
			return err
		}
		if *asJSON {
			encoded, err := json.MarshalIndent(result, "", "  ")
			if err != nil {
				return err
			}
			fmt.Fprintln(out, string(encoded))
			return nil
		}
		printSessionSearch(out, query, result)
		return nil
	})
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	return 0
}

func splitSessionArgs(args []string) (flags, operands []string) {
	valueFlags := map[string]bool{
		"home": true, "profile": true, "config": true, "limit": true,
		"context": true, "before": true, "after": true, "source": true,
		"session": true, "scroll": true,
	}
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "-h" || arg == "--help" {
			flags = append(flags, arg)
			continue
		}
		if !strings.HasPrefix(arg, "-") {
			operands = append(operands, arg)
			continue
		}
		name := strings.TrimLeft(arg, "-")
		if eq := strings.IndexByte(name, '='); eq >= 0 {
			flags = append(flags, arg)
			continue
		}
		flags = append(flags, arg)
		if valueFlags[name] && index+1 < len(args) {
			index++
			flags = append(flags, args[index])
		}
	}
	return flags, operands
}

func parseSessionTime(value string) (*time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	if parsed, err := time.Parse(time.RFC3339, value); err == nil {
		utc := parsed.UTC()
		return &utc, nil
	}
	if parsed, err := time.Parse("2006-01-02", value); err == nil {
		utc := parsed.UTC()
		return &utc, nil
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		utc := time.Unix(seconds, 0).UTC()
		return &utc, nil
	}
	return nil, errors.New("time must be RFC3339, YYYY-MM-DD, or Unix seconds")
}

func printSessionSearch(out io.Writer, query string, result model.SessionSearchResult) {
	if len(result.Hits) == 0 {
		fmt.Fprintf(out, "no matches for %q\n", query)
		return
	}
	for index, hit := range result.Hits {
		fmt.Fprintf(out, "%d. %s  source=%s  session=%s  conversation=%s\n",
			index+1,
			hit.Message.CreatedAt.UTC().Format(time.RFC3339),
			hit.Source,
			hit.SessionID,
			hit.ConversationID,
		)
		for _, message := range hit.Before {
			printSessionMessage(out, "before", message)
		}
		printSessionMessage(out, "match", hit.Message)
		for _, message := range hit.After {
			printSessionMessage(out, "after", message)
		}
		fmt.Fprintln(out)
	}
	if result.PrevScroll != "" {
		fmt.Fprintf(out, "prev scroll: %s\n", result.PrevScroll)
	}
	if result.NextScroll != "" {
		fmt.Fprintf(out, "next scroll: %s\n", result.NextScroll)
	}
}

func printSessionMessage(out io.Writer, marker string, message model.Message) {
	text := message.Text()
	if strings.TrimSpace(text) == "" {
		if len(message.ToolCalls) > 0 {
			names := make([]string, 0, len(message.ToolCalls))
			for _, call := range message.ToolCalls {
				names = append(names, call.Name)
			}
			text = "[tool calls: " + strings.Join(names, ", ") + "]"
		} else if message.ToolName != "" {
			text = "[tool result: " + message.ToolName + "]"
		} else {
			text = "[no text content]"
		}
	}
	text = truncateSessionRunes(text, sessionContextRunes)
	label := string(message.Role)
	if message.ToolName != "" && message.Role == model.RoleTool {
		label += "/" + message.ToolName
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if i == 0 {
			fmt.Fprintf(out, "   [%s] %s: %s\n", marker, label, line)
		} else {
			fmt.Fprintf(out, "   [%s] %s: %s\n", marker, strings.Repeat(" ", len(label)), line)
		}
	}
}

func truncateSessionRunes(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit]) + "…"
}
