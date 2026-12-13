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
	"shelton/internal/localapi"
	"shelton/internal/model"
)

const sessionUsage = `Usage:
  shelton session search [flags] <query>
  shelton session list [flags]
  shelton session show <session-id|session-key> [flags]
  shelton session delete (<session-id|key> | --session <id|key> | --conversation <id>) [--yes] [--dry-run] [flags]
  shelton session delete <session-id|key> --online [--dry-run] [--yes] [flags]
  shelton session resume <session-id|key> --key <session-key> [--switch] [flags]
  shelton session fork <session-id|key> --key <new-key> [--title T] [--before msg-id] [flags]
  shelton session archive <session-id|key> --yes [flags]
  shelton session unarchive <session-id|key> [flags]
  shelton session queue list <session-key> [flags]
  shelton session queue clear <session-key> --yes [flags]
  shelton session export <session-id|key> --out DIR [--force] [flags]

Search raw messages in the current profile's conversation history. Results are
newest-first and include the matched message plus surrounding context. Search,
list and show read the profile database directly; search holds the profile lock,
so stop "shelton serve" first. List/show use a read-only connection and work
while serve is running.

List/show flags:
  --limit N        sessions to list (default 20, max 200)
  --source NAME    only sessions from one source
  --include-archived  include archived conversations
  --json           print the complete result as JSON

Search flags:
  --limit N        matches to return (default 10, max 50)
  --context N      messages of context on each side (default 2, max 10)
  --before TIME    exclusive upper bound: RFC3339, YYYY-MM-DD or Unix seconds
  --after TIME     inclusive lower bound, same formats
  --source NAME    cli, gateway, telegram, webhook, cron, subagent or api
  --session ID     only this session segment
  --scroll TOKEN   next_scroll/prev_scroll cursor from a previous search
  --json           print the complete result as JSON

Delete flags:
  <session-id|key>      positional identifier (same as --session)
  --session ID          session id or binding key to delete
  --conversation ID     conversation id to delete (offline only)
  --yes                 required to delete; without it the command refuses
  --dry-run             print per-table counts without writing anything
  --json                print the delete plan/counts as JSON
  --online              delete through the running "shelton serve" instead of
                        stopping it; requires a session id or key
  --socket PATH         online mode: runtime Unix socket
  --server URL          online mode: loopback TCP endpoint instead of the socket
  --token TOKEN         online mode: TCP bearer token (default: token file)
  --token-file PATH     online mode: file containing the TCP bearer token
  Offline delete requires the exclusive profile lock, so stop "shelton serve"
  first. Online delete refuses a running turn, queued messages, live event
  streams, pending approvals, unfinished subagents or queued gateway work.
  Deletion is permanent; run "shelton backup" first if you need a copy.

Other flags:
  --home DIR       Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME   Named profile (default: default)
  --config FILE    Explicit config.yaml path

Queue commands:
  list <key>       Read-only queued message summaries; works while serve runs
  clear <key>      Cancel queued rows offline; requires --yes and stopped serve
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
	switch args[0] {
	case "search":
		return runSessionSearch(args[1:], out, errOut)
	case "list":
		return runSessionList(args[1:], out, errOut)
	case "show":
		return runSessionShow(args[1:], out, errOut)
	case "delete":
		return runSessionDelete(args[1:], out, errOut)
	case "resume":
		return runSessionResume(args[1:], out, errOut)
	case "fork":
		return runSessionFork(args[1:], out, errOut)
	case "archive":
		return runSessionArchive(args[1:], out, errOut)
	case "unarchive":
		return runSessionUnarchive(args[1:], out, errOut)
	case "queue":
		return runSessionQueue(args[1:], out, errOut)
	default:
		fmt.Fprintf(errOut, "unknown session command %q\n\n", args[0])
		fmt.Fprint(errOut, sessionUsage)
		return 2
	}
}

func lifecycleFlags(name string, errOut io.Writer) (*flag.FlagSet, *string, *string, *string, *string, *string, *string, *string, *bool) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, sessionUsage) }
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	socket := fs.String("socket", "", "Unix socket path")
	serverURL := fs.String("server", "", "TCP endpoint")
	token := fs.String("token", "", "TCP bearer token")
	tokenFile := fs.String("token-file", "", "TCP token file")
	asJSON := fs.Bool("json", false, "print JSON")
	return fs, home, profile, configFile, socket, serverURL, token, tokenFile, asJSON
}

func lifecycleClient(home, profile, configFile, socket, serverURL, token, tokenFile string) (*localapi.Client, error) {
	client, _, err := app.OpenLocalClient(app.LocalClientOptions{
		Home: home, Profile: profile, ConfigFile: configFile,
		Socket: socket, ServerURL: serverURL, Token: token, TokenFile: tokenFile,
	})
	return client, err
}

func runSessionResume(args []string, out, errOut io.Writer) int {
	fs, home, profile, configFile, socket, serverURL, token, tokenFile, asJSON := lifecycleFlags("session resume", errOut)
	key := fs.String("key", "", "session key to bind")
	switchKey := fs.Bool("switch", false, "switch a key bound to another conversation")
	flags, operands := splitSessionArgs(args)
	if err := fs.Parse(flags); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(operands) != 1 || strings.TrimSpace(*key) == "" {
		fmt.Fprintln(errOut, "usage: shelton session resume <session-id|key> --key <session-key> [--switch]")
		return 2
	}
	client, err := lifecycleClient(*home, *profile, *configFile, *socket, *serverURL, *token, *tokenFile)
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	result, err := client.ResumeSession(ctx, operands[0], localapi.SessionResumeRequest{Key: *key, Switch: *switchKey})
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	return printLifecycle(out, errOut, result, *asJSON, "resumed")
}

func runSessionFork(args []string, out, errOut io.Writer) int {
	fs, home, profile, configFile, socket, serverURL, token, tokenFile, asJSON := lifecycleFlags("session fork", errOut)
	key := fs.String("key", "", "new session key")
	title := fs.String("title", "", "conversation title")
	before := fs.String("before", "", "boundary message id")
	flags, operands := splitSessionArgs(args)
	if err := fs.Parse(flags); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(operands) != 1 || strings.TrimSpace(*key) == "" {
		fmt.Fprintln(errOut, "usage: shelton session fork <session-id|key> --key <new-key> [--title T] [--before msg-id]")
		return 2
	}
	client, err := lifecycleClient(*home, *profile, *configFile, *socket, *serverURL, *token, *tokenFile)
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	result, err := client.ForkSession(ctx, operands[0], localapi.SessionForkRequest{Key: *key, Title: *title, BeforeMessageID: *before})
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	return printLifecycle(out, errOut, result, *asJSON, "forked")
}

func runSessionArchive(args []string, out, errOut io.Writer) int {
	fs, home, profile, configFile, socket, serverURL, token, tokenFile, asJSON := lifecycleFlags("session archive", errOut)
	yes := fs.Bool("yes", false, "confirm archive")
	reason := fs.String("reason", "", "archive reason")
	flags, operands := splitSessionArgs(args)
	if err := fs.Parse(flags); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(operands) != 1 || !*yes {
		fmt.Fprintln(errOut, "usage: shelton session archive <session-id|key> --yes [--reason TEXT]")
		return 2
	}
	client, err := lifecycleClient(*home, *profile, *configFile, *socket, *serverURL, *token, *tokenFile)
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	result, err := client.ArchiveSession(ctx, operands[0], localapi.SessionArchiveRequest{Reason: *reason})
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	return printLifecycle(out, errOut, result, *asJSON, "archived")
}

func runSessionUnarchive(args []string, out, errOut io.Writer) int {
	fs, home, profile, configFile, socket, serverURL, token, tokenFile, asJSON := lifecycleFlags("session unarchive", errOut)
	flags, operands := splitSessionArgs(args)
	if err := fs.Parse(flags); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(operands) != 1 {
		fmt.Fprintln(errOut, "usage: shelton session unarchive <session-id|key>")
		return 2
	}
	client, err := lifecycleClient(*home, *profile, *configFile, *socket, *serverURL, *token, *tokenFile)
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	result, err := client.UnarchiveSession(ctx, operands[0])
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	return printLifecycle(out, errOut, result, *asJSON, "unarchived")
}

func printLifecycle(out, errOut io.Writer, result localapi.SessionLifecycleResult, asJSON bool, action string) int {
	if asJSON {
		encoded, err := json.MarshalIndent(result, "", "  ")
		if err != nil {
			fmt.Fprintf(errOut, "error: %v\n", err)
			return 1
		}
		fmt.Fprintln(out, string(encoded))
		return 0
	}
	switch action {
	case "resumed":
		fmt.Fprintf(out, "resumed conversation=%s session=%s key=%s followed_compression=%t\n",
			result.ConversationID, result.SessionID, result.SessionKey, result.FollowedCompression)
	case "forked":
		fmt.Fprintf(out, "forked conversation=%s session=%s key=%s messages=%d\n",
			result.ConversationID, result.SessionID, result.SessionKey, result.MessageCount)
	case "archived":
		fmt.Fprintf(out, "archived conversation=%s\n", result.ConversationID)
	default:
		fmt.Fprintf(out, "%s session=%s key=%s\n", action, result.SessionID, result.SessionKey)
	}
	return 0
}

func runSessionSearch(args []string, out, errOut io.Writer) int {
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

	flags, operands := splitSessionArgs(args)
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

func runSessionList(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("session list", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, sessionUsage) }
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	limit := fs.Int("limit", 20, "number of sessions")
	source := fs.String("source", "", "session source filter")
	includeArchived := fs.Bool("include-archived", false, "include archived conversations")
	asJSON := fs.Bool("json", false, "print JSON")

	flags, operands := splitSessionArgs(args)
	if err := fs.Parse(flags); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(operands) > 0 {
		fmt.Fprintln(errOut, "usage: shelton session list [flags]")
		return 2
	}
	if *limit < 1 || *limit > 200 {
		fmt.Fprintln(errOut, "--limit must be between 1 and 200")
		return 2
	}
	sourceFilter := model.Source(strings.TrimSpace(*source))
	if sourceFilter != "" && !sourceFilter.Valid() {
		fmt.Fprintf(errOut, "invalid --source %q\n", sourceFilter)
		return 2
	}
	result, err := app.SessionListCLI(context.Background(), app.SessionCLIOptions{
		Home:       *home,
		Profile:    *profile,
		ConfigFile: *configFile,
		Version:    version,
	}, model.SessionListQuery{Limit: *limit, Source: sourceFilter, IncludeArchived: *includeArchived})
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	if *asJSON {
		encoded, err := json.MarshalIndent(result, "", "  ")
		if err != nil {
			fmt.Fprintf(errOut, "error: %v\n", err)
			return 1
		}
		fmt.Fprintln(out, string(encoded))
		return 0
	}
	printSessionList(out, result)
	return 0
}

func runSessionShow(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("session show", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, sessionUsage) }
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	asJSON := fs.Bool("json", false, "print JSON")

	flags, operands := splitSessionArgs(args)
	if err := fs.Parse(flags); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(operands) != 1 || strings.TrimSpace(operands[0]) == "" {
		fmt.Fprintln(errOut, "usage: shelton session show <session-id|session-key> [flags]")
		return 2
	}
	identifier := strings.TrimSpace(operands[0])
	detail, err := app.SessionShowCLI(context.Background(), app.SessionCLIOptions{
		Home:       *home,
		Profile:    *profile,
		ConfigFile: *configFile,
		Version:    version,
	}, identifier)
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	if *asJSON {
		encoded, err := json.MarshalIndent(detail, "", "  ")
		if err != nil {
			fmt.Fprintf(errOut, "error: %v\n", err)
			return 1
		}
		fmt.Fprintln(out, string(encoded))
		return 0
	}
	printSessionDetail(out, detail)
	return 0
}

func runSessionDelete(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("session delete", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, sessionUsage) }
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	sessionID := fs.String("session", "", "session id or binding key")
	conversationID := fs.String("conversation", "", "conversation id")
	yes := fs.Bool("yes", false, "confirm the deletion")
	dryRun := fs.Bool("dry-run", false, "print counts without writing")
	asJSON := fs.Bool("json", false, "print JSON")
	online := fs.Bool("online", false, "delete through a running serve")
	socket := fs.String("socket", "", "online mode: Unix socket path")
	serverURL := fs.String("server", "", "online mode: TCP endpoint")
	token := fs.String("token", "", "online mode: TCP bearer token")
	tokenFile := fs.String("token-file", "", "online mode: TCP token file")

	flags, operands := splitSessionArgs(args)
	if err := fs.Parse(flags); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(operands) > 1 {
		fmt.Fprintln(errOut, "usage: shelton session delete <session-id|key> [--online] [--yes] [--dry-run] [--json]")
		return 2
	}
	if len(operands) == 1 {
		if strings.TrimSpace(*sessionID) != "" || strings.TrimSpace(*conversationID) != "" {
			fmt.Fprintln(errOut, "provide the identifier either as an argument or as --session/--conversation, not both")
			return 2
		}
		*sessionID = operands[0]
	}
	target := model.SessionDeleteTarget{
		Session:      strings.TrimSpace(*sessionID),
		Conversation: strings.TrimSpace(*conversationID),
	}
	if *online {
		if target.Conversation != "" {
			fmt.Fprintln(errOut, "--online requires a session id or key, not --conversation")
			return 2
		}
		if target.Session == "" {
			fmt.Fprintln(errOut, "usage: shelton session delete <session-id|key> --online [--dry-run] [--yes] [--json]")
			return 2
		}
	} else if err := target.Validate(); err != nil {
		fmt.Fprintln(errOut, "provide exactly one of --session or --conversation")
		return 2
	}
	if !*yes && !*dryRun {
		fmt.Fprintln(errOut, "refusing to delete without --yes (use --dry-run to preview)")
		return 2
	}
	if !*dryRun && !*asJSON {
		fmt.Fprintln(errOut, "note: deletion is permanent; run 'shelton backup' first if you need a copy")
	}
	if *online {
		result, err := app.SessionDeleteOnline(context.Background(), app.SessionDeleteOnlineOptions{
			SessionCLIOptions: app.SessionCLIOptions{
				Home:       *home,
				Profile:    *profile,
				ConfigFile: *configFile,
				Version:    version,
			},
			Socket:    *socket,
			ServerURL: *serverURL,
			Token:     *token,
			TokenFile: *tokenFile,
		}, target.Session, *dryRun, *yes)
		if err != nil {
			fmt.Fprintf(errOut, "error: %v\n", err)
			return 1
		}
		if *asJSON {
			encoded, err := json.MarshalIndent(result, "", "  ")
			if err != nil {
				fmt.Fprintf(errOut, "error: %v\n", err)
				return 1
			}
			fmt.Fprintln(out, string(encoded))
			return 0
		}
		printSessionDelete(out, result.SessionDeletePlan, *dryRun)
		return 0
	}
	plan, err := app.SessionDeleteCLI(context.Background(), app.SessionDeleteOptions{
		SessionCLIOptions: app.SessionCLIOptions{
			Home:       *home,
			Profile:    *profile,
			ConfigFile: *configFile,
			Version:    version,
		},
		Target: target,
		DryRun: *dryRun,
	})
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	if *asJSON {
		encoded, err := json.MarshalIndent(plan, "", "  ")
		if err != nil {
			fmt.Fprintf(errOut, "error: %v\n", err)
			return 1
		}
		fmt.Fprintln(out, string(encoded))
		return 0
	}
	printSessionDelete(out, plan, *dryRun)
	return 0
}

func printSessionList(out io.Writer, result model.SessionListResult) {
	if len(result.Sessions) == 0 {
		fmt.Fprintln(out, "no sessions")
		return
	}
	for _, session := range result.Sessions {
		fmt.Fprintf(out, "%s  title=%s  conversation=%s  kind=%s  source=%s  model=%s  status=%s  messages=%d  tokens=%d  cost=$%.6f  started=%s",
			session.ID,
			dashSessionValue(session.Title),
			session.ConversationID,
			session.ConversationKind,
			session.Source,
			dashSessionValue(session.Model),
			session.Status,
			session.MessageCount,
			session.Usage.Total(),
			session.Usage.CostUSD,
			session.StartedAt.UTC().Format(time.RFC3339),
		)
		if session.EndedAt != nil {
			fmt.Fprintf(out, "  ended=%s", session.EndedAt.UTC().Format(time.RFC3339))
		}
		if len(session.SessionKeys) > 0 {
			fmt.Fprintf(out, "  keys=%s", strings.Join(session.SessionKeys, ","))
		}
		fmt.Fprintln(out)
	}
}

func printSessionDetail(out io.Writer, detail model.SessionDetail) {
	session := detail.Session
	fmt.Fprintf(out, "session %s\n", session.ID)
	fmt.Fprintf(out, "  conversation: %s (kind=%s)\n", session.ConversationID, session.ConversationKind)
	if detail.Conversation.Title != "" {
		fmt.Fprintf(out, "  title: %s\n", detail.Conversation.Title)
	}
	if detail.Conversation.Workspace != "" {
		fmt.Fprintf(out, "  workspace: %s\n", detail.Conversation.Workspace)
	}
	if detail.Conversation.ParentConversationID != "" {
		fmt.Fprintf(out, "  parent conversation: %s\n", detail.Conversation.ParentConversationID)
	}
	fmt.Fprintf(out, "  status: %s\n", session.Status)
	fmt.Fprintf(out, "  source: %s\n", session.Source)
	fmt.Fprintf(out, "  model: %s\n", dashSessionValue(session.Model))
	fmt.Fprintf(out, "  messages: %d  tool calls: %d\n", session.MessageCount, session.ToolCallCount)
	fmt.Fprintf(out, "  started: %s\n", session.StartedAt.UTC().Format(time.RFC3339))
	if session.EndedAt != nil {
		fmt.Fprintf(out, "  ended: %s\n", session.EndedAt.UTC().Format(time.RFC3339))
	}
	if session.EndReason != "" {
		fmt.Fprintf(out, "  end reason: %s\n", session.EndReason)
	}
	usage := detail.Usage
	fmt.Fprintf(out, "  usage: input=%d output=%d cache_read=%d cache_write=%d reasoning=%d total=%d cost=$%.6f\n",
		usage.InputTokens, usage.OutputTokens, usage.CacheReadTokens,
		usage.CacheWriteTokens, usage.ReasoningTokens, usage.Total(), usage.CostUSD)
	if detail.Context != nil {
		fmt.Fprintf(out, "  context: estimated=%d window=%d output=%d percent=%.1f%% source=%s\n",
			detail.Context.EstimatedTokens, detail.Context.ContextWindow,
			detail.Context.MaxOutputTokens, detail.Context.Percent, detail.Context.Source)
	}
	for _, binding := range detail.Bindings {
		fmt.Fprintf(out, "  binding: %s", binding.SessionKey)
		if binding.UserID != "" {
			fmt.Fprintf(out, " (user %s)", binding.UserID)
		}
		fmt.Fprintln(out)
	}
	if len(detail.Segments) > 1 {
		fmt.Fprintln(out, "  segments:")
		for _, segment := range detail.Segments {
			marker := " "
			if segment.ID == session.ID {
				marker = "*"
			}
			fmt.Fprintf(out, "   %s %s  status=%s  messages=%d  tokens=%d\n",
				marker, segment.ID, segment.Status, segment.MessageCount, segment.Usage.Total())
		}
	}
	if len(detail.SubagentJobs) > 0 {
		fmt.Fprintln(out, "  subagent jobs:")
		for _, job := range detail.SubagentJobs {
			fmt.Fprintf(out, "    %s  status=%s  parent=%s", job.ID, job.Status, job.ParentConversationID)
			if job.ChildConversationID != "" {
				fmt.Fprintf(out, "  child=%s", job.ChildConversationID)
			}
			fmt.Fprintln(out)
		}
	}
}

func printSessionDelete(out io.Writer, plan model.SessionDeletePlan, dryRun bool) {
	if dryRun {
		fmt.Fprintf(out, "dry run: would delete conversation %s\n", plan.TargetConversationID)
	} else {
		fmt.Fprintf(out, "deleted conversation %s\n", plan.TargetConversationID)
	}
	counts := plan.Counts
	fmt.Fprintf(out, "  conversations=%d sessions=%d messages=%d usage_events=%d session_queue=%d\n",
		counts.Conversations, counts.Sessions, counts.Messages, counts.UsageEvents, counts.SessionQueue)
	fmt.Fprintf(out, "  session_bindings=%d gateway_bindings=%d approvals=%d tool_audit=%d\n",
		counts.SessionBindings, counts.GatewayBindings, counts.Approvals, counts.ToolAudit)
	fmt.Fprintf(out, "  subagent_jobs=%d cron_runs_cleared=%d gateway_inbox=%d gateway_outbox=%d\n",
		counts.SubagentJobs, counts.CronRunsCleared, counts.GatewayInbox, counts.GatewayOutbox)
}

func dashSessionValue(value string) string {
	if strings.TrimSpace(value) == "" {
		return "-"
	}
	return value
}

func runSessionExport(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("session export", flag.ContinueOnError)
	fs.SetOutput(errOut)
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	outDir := fs.String("out", "", "Output directory")
	force := fs.Bool("force", false, "Replace an existing output directory")
	asJSON := fs.Bool("json", false, "JSON output")
	flags, operands := splitSessionArgs(args)
	if err := fs.Parse(flags); err != nil {
		return 2
	}
	if len(operands) != 1 || strings.TrimSpace(*outDir) == "" {
		fmt.Fprintln(errOut, "usage: shelton session export <session-id|key> --out DIR [--force]")
		return 2
	}
	result, err := app.SessionExportCLI(context.Background(), app.SessionExportOptions{
		SessionCLIOptions: app.SessionCLIOptions{
			Home: *home, Profile: *profile, ConfigFile: *configFile, Version: version,
		},
		Out: *outDir, Force: *force,
	}, operands[0])
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	if *asJSON {
		_ = json.NewEncoder(out).Encode(result)
		return 0
	}
	fmt.Fprintf(out, "exported %s: messages=%d attachments=%d -> %s\n",
		result.SessionID, result.Messages, result.Attachments, result.Path)
	return 0
}

func runSessionQueue(args []string, out, errOut io.Writer) int {
	if len(args) == 0 || args[0] == "help" {
		fmt.Fprintln(out, "usage: shelton session queue list|clear <session-key> [flags]")
		return 0
	}
	switch args[0] {
	case "list":
		return runSessionQueueList(args[1:], out, errOut)
	case "clear":
		return runSessionQueueClear(args[1:], out, errOut)
	default:
		fmt.Fprintf(errOut, "unknown session queue command %q\n", args[0])
		return 2
	}
}

func runSessionQueueList(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("session queue list", flag.ContinueOnError)
	fs.SetOutput(errOut)
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	limit := fs.Int("limit", 100, "queued rows to show")
	asJSON := fs.Bool("json", false, "print JSON")
	flags, operands := splitSessionArgs(args)
	if err := fs.Parse(flags); err != nil {
		return 2
	}
	if len(operands) != 1 {
		fmt.Fprintln(errOut, "usage: shelton session queue list <session-key> [flags]")
		return 2
	}
	status, err := app.SessionQueueCLI(context.Background(), app.SessionCLIOptions{
		Home: *home, Profile: *profile, ConfigFile: *configFile, Version: version,
	}, operands[0], *limit)
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	if *asJSON {
		_ = json.NewEncoder(out).Encode(status)
		return 0
	}
	fmt.Fprintf(out, "queue %s: %d\n", status.Key, status.Queued)
	for _, item := range status.Items {
		fmt.Fprintf(out, "  %s  source=%s  created=%s  attachments=%d  text_bytes=%d\n",
			item.ID, item.Source, item.CreatedAt.UTC().Format(time.RFC3339),
			item.AttachmentCount, item.TextBytes)
	}
	return 0
}

func runSessionQueueClear(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("session queue clear", flag.ContinueOnError)
	fs.SetOutput(errOut)
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	yes := fs.Bool("yes", false, "confirm cancellation")
	asJSON := fs.Bool("json", false, "print JSON")
	flags, operands := splitSessionArgs(args)
	if err := fs.Parse(flags); err != nil {
		return 2
	}
	if len(operands) != 1 {
		fmt.Fprintln(errOut, "usage: shelton session queue clear <session-key> --yes")
		return 2
	}
	count, err := app.CancelSessionQueueCLI(context.Background(), app.SessionCLIOptions{
		Home: *home, Profile: *profile, ConfigFile: *configFile, Version: version,
	}, operands[0], *yes)
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	if *asJSON {
		_ = json.NewEncoder(out).Encode(map[string]any{"key": operands[0], "canceled": count})
		return 0
	}
	fmt.Fprintf(out, "canceled %d queued message(s) for %s\n", count, operands[0])
	return 0
}

func splitSessionArgs(args []string) (flags, operands []string) {
	valueFlags := map[string]bool{
		"home": true, "profile": true, "config": true, "limit": true,
		"context": true, "before": true, "after": true, "source": true,
		"session": true, "scroll": true, "conversation": true,
		"socket": true, "server": true, "token": true, "token-file": true,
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
