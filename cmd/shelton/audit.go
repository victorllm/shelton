package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"shelton/internal/app"
	"shelton/internal/model"
)

const auditUsage = `Usage:
  shelton audit query [flags]

Read redacted tool, approval and policy-decision audit records. The profile
database is opened read-only, so this works while serve is running. Prompt
text, responses and raw tool arguments are never returned.

Flags:
  --session ID     only this session id
  --tool NAME      only this tool name
  --status STATE   tool status: ok, error or canceled
  --decision NAME  approval decision (allowlist, session_allow, deny, ...)
  --since TIME     inclusive lower bound: RFC3339, YYYY-MM-DD or Unix seconds
  --until TIME     exclusive upper bound, same formats
  --limit N        rows per section (default 100, max 1000)
  --json           print the complete result as JSON
  --export FILE    write one JSONL stream (tool/approval records tagged by kind)
  --home DIR       Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME   Named profile (default: default)
  --config FILE    Explicit config.yaml path
`

func runAuditCommand(args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(os.Stdout, auditUsage)
		return 0
	}
	if args[0] != "query" {
		fmt.Fprintf(os.Stderr, "unknown audit command %q\n", args[0])
		return 2
	}
	return runAuditQuery(args[1:], os.Stdout, os.Stderr)
}

func runAuditQuery(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("audit query", flag.ContinueOnError)
	fs.SetOutput(errOut)
	home := fs.String("home", "", "Shelton home")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	sessionID := fs.String("session", "", "session id filter")
	toolName := fs.String("tool", "", "tool name filter")
	status := fs.String("status", "", "tool status filter")
	decision := fs.String("decision", "", "approval decision filter")
	since := fs.String("since", "", "inclusive lower time bound")
	until := fs.String("until", "", "exclusive upper time bound")
	limit := fs.Int("limit", 100, "rows per section")
	asJSON := fs.Bool("json", false, "JSON output")
	export := fs.String("export", "", "JSONL export path")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	parse := func(name, value string) (*time.Time, error) {
		if strings.TrimSpace(value) == "" {
			return nil, nil
		}
		parsed, err := parseSessionTime(value)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		return parsed, nil
	}
	from, err := parse("--since", *since)
	if err != nil {
		fmt.Fprintln(errOut, err)
		return 2
	}
	to, err := parse("--until", *until)
	if err != nil {
		fmt.Fprintln(errOut, err)
		return 2
	}
	query := model.AuditQuery{
		SessionID: strings.TrimSpace(*sessionID), ToolName: strings.TrimSpace(*toolName),
		Status: strings.TrimSpace(*status), Decision: strings.TrimSpace(*decision),
		Limit: *limit,
	}
	if from != nil {
		query.Since = *from
	}
	if to != nil {
		query.Until = *to
	}
	result, err := app.AuditCLI(context.Background(), app.SessionCLIOptions{
		Home: *home, Profile: *profile, ConfigFile: *configFile, Version: version,
	}, query)
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	if *export != "" {
		if err := writeAuditJSONL(*export, result); err != nil {
			fmt.Fprintf(errOut, "error: %v\n", err)
			return 1
		}
	}
	if *asJSON {
		_ = json.NewEncoder(out).Encode(result)
		return 0
	}
	fmt.Fprintf(out, "tool_audits: %d\n", len(result.ToolAudits))
	for _, record := range result.ToolAudits {
		fmt.Fprintf(out, "  %s  %s  %s  %s  %dms\n",
			record.CreatedAt.UTC().Format(time.RFC3339), record.SessionID,
			record.ToolName, record.Status, record.DurationMS)
	}
	fmt.Fprintf(out, "approvals: %d\n", len(result.Approvals))
	for _, record := range result.Approvals {
		fmt.Fprintf(out, "  %s  %s  %s  %s  %s\n",
			record.CreatedAt.UTC().Format(time.RFC3339), record.SessionID,
			record.ToolName, record.Risk, record.Decision)
	}
	fmt.Fprintf(out, "policy_decisions: %d\n", len(result.PolicyDecisions))
	for _, record := range result.PolicyDecisions {
		fmt.Fprintf(out, "  %s  %s  %s  %s  %s\n",
			record.CreatedAt.UTC().Format(time.RFC3339), record.SessionID,
			record.ToolName, record.Decision, record.RuleID)
	}
	if *export != "" {
		fmt.Fprintf(out, "exported audit JSONL to %s\n", *export)
	}
	return 0
}

func writeAuditJSONL(path string, result model.AuditResult) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(file)
	writeErr := error(nil)
	for _, record := range result.ToolAudits {
		writeErr = encoder.Encode(map[string]any{"kind": "tool_audit", "record": record})
		if writeErr != nil {
			break
		}
	}
	if writeErr == nil {
		for _, record := range result.Approvals {
			writeErr = encoder.Encode(map[string]any{"kind": "approval", "record": record})
			if writeErr != nil {
				break
			}
		}
	}
	if writeErr == nil {
		for _, record := range result.PolicyDecisions {
			writeErr = encoder.Encode(map[string]any{"kind": "policy_decision", "record": record})
			if writeErr != nil {
				break
			}
		}
	}
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}
