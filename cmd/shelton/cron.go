package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"shelton/internal/app"
	"shelton/internal/cron"
	"shelton/internal/model"
)

const cronUsage = `Usage:
  shelton cron list [flags]
  shelton cron show [flags] <job>
  shelton cron add [flags] <name>
  shelton cron pause [flags] <job>
  shelton cron resume [flags] <job>
  shelton cron run [flags] <job>
  shelton cron delete [flags] <job>
  shelton cron runs [flags] <job>

Manage scheduled jobs for a profile. The command opens the profile database
directly and holds the profile lock, so stop "shelton serve" first (or use the
agent's cronjob tool over "shelton attach"). Jobs added while stopped run on
the next "shelton serve".

Add flags:
  --schedule-kind KIND        cron, every or at (required)
  --schedule EXPR             five-field cron, "every 2h"/"every 1d at 09:00",
                              or an RFC3339 timestamp (required)
  --timezone TZ               IANA timezone for cron/every (default: local)
  --prompt TEXT               agent task text
  --prompt-file PATH          read the agent task from a file
  --script TEXT               shell script; skips the model
  --script-file PATH          read the shell script from a file
  --skill NAME                inject a skill body (repeatable)
  --workdir DIR               absolute existing directory for the run
  --deliver-platform P        telegram or webhook
  --deliver-chat ID           delivery chat id
  --deliver-thread ID         optional delivery thread id
  --paused                    create the job paused

Other flags:
  --limit N                   runs to show for "runs" (default 10, max 100)
  --home DIR                  Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME              Named profile (default: default)
  --config FILE               Explicit config.yaml path
`

// runCronCommand implements `shelton cron`.
func runCronCommand(args []string) int {
	return runCron(args, os.Stdout, os.Stderr)
}

func runCron(args []string, out, errOut io.Writer) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(out, cronUsage)
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	action := args[0]
	switch action {
	case "list", "show", "add", "pause", "resume", "run", "delete", "runs":
	default:
		fmt.Fprintf(errOut, "unknown cron command %q\n\n", action)
		fmt.Fprint(errOut, cronUsage)
		return 2
	}

	fs := flag.NewFlagSet("cron "+action, flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, cronUsage) }
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	limit := fs.Int("limit", 10, "number of runs to show")

	var (
		scheduleKind    string
		scheduleExpr    string
		timezone        string
		prompt          string
		promptFile      string
		script          string
		scriptFile      string
		workdir         string
		deliverPlatform string
		deliverChat     string
		deliverThread   string
		paused          bool
	)
	var skills stringListFlag
	if action == "add" {
		fs.StringVar(&scheduleKind, "schedule-kind", "", "cron, every or at")
		fs.StringVar(&scheduleExpr, "schedule", "", "schedule expression")
		fs.StringVar(&timezone, "timezone", "", "IANA timezone")
		fs.StringVar(&prompt, "prompt", "", "agent task text")
		fs.StringVar(&promptFile, "prompt-file", "", "read the agent task from a file")
		fs.StringVar(&script, "script", "", "shell script")
		fs.StringVar(&scriptFile, "script-file", "", "read the shell script from a file")
		fs.Var(&skills, "skill", "skill name to inject (repeatable)")
		fs.StringVar(&workdir, "workdir", "", "absolute working directory")
		fs.StringVar(&deliverPlatform, "deliver-platform", "", "telegram or webhook")
		fs.StringVar(&deliverChat, "deliver-chat", "", "delivery chat id")
		fs.StringVar(&deliverThread, "deliver-thread", "", "delivery thread id")
		fs.BoolVar(&paused, "paused", false, "create the job paused")
	}
	flags, operands := splitCronArgs(args[1:])
	if err := fs.Parse(flags); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if err := validateCronOperands(action, operands); err != nil {
		fmt.Fprintln(errOut, err)
		return 2
	}

	switch action {
	case "list", "show", "pause", "resume", "run", "delete", "runs":
		if action != "runs" && flagWasSet(fs, "limit") {
			fmt.Fprintln(errOut, "--limit is only valid for shelton cron runs")
			return 2
		}
	case "add":
		if strings.TrimSpace(scheduleKind) == "" || strings.TrimSpace(scheduleExpr) == "" {
			fmt.Fprintln(errOut, "add requires --schedule-kind and --schedule")
			return 2
		}
	}

	ctx := context.Background()
	err := app.CronCLI(ctx, app.CronCLIOptions{
		Home:       *home,
		Profile:    *profile,
		ConfigFile: *configFile,
		Version:    version,
	}, func(ctx context.Context, service *cron.Service) error {
		switch action {
		case "list":
			jobs, err := service.List(ctx)
			if err != nil {
				return err
			}
			printCronJobs(out, jobs)
			return nil
		case "show":
			job, err := service.Get(ctx, operands[0])
			if err != nil {
				return err
			}
			printCronJob(out, job)
			return nil
		case "add":
			request, err := buildCronRequest(scheduleKind, scheduleExpr, timezone, prompt, promptFile,
				script, scriptFile, skills, workdir, deliverPlatform, deliverChat, deliverThread, paused, operands[0])
			if err != nil {
				return err
			}
			job, err := service.Create(ctx, request)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "created %s (%s) next %s\n", job.Name, job.ID, formatCronTime(job.NextRunAt))
			return nil
		case "pause":
			job, err := service.Pause(ctx, operands[0])
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "paused %s (%s)\n", job.Name, job.ID)
			return nil
		case "resume":
			job, err := service.Resume(ctx, operands[0])
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "resumed %s (%s) next %s\n", job.Name, job.ID, formatCronTime(job.NextRunAt))
			return nil
		case "run":
			job, err := service.RunNow(ctx, operands[0])
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "job %s (%s) will run on the next scheduler tick\n", job.Name, job.ID)
			return nil
		case "delete":
			job, err := service.Delete(ctx, operands[0])
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "deleted %s (%s); run history is retained\n", job.Name, job.ID)
			return nil
		case "runs":
			if *limit < 1 || *limit > 100 {
				return model.NewError(model.CodeInvalidInput, "cli.cron", "--limit must be between 1 and 100")
			}
			runs, err := service.Runs(ctx, operands[0], *limit)
			if err != nil {
				return err
			}
			printCronRuns(out, runs)
			return nil
		default:
			return nil
		}
	})
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", cronCLIError(err))
		return 1
	}
	return 0
}

func validateCronOperands(action string, operands []string) error {
	switch action {
	case "list":
		if len(operands) != 0 {
			return errors.New("usage: shelton cron list")
		}
	case "show", "pause", "resume", "run", "delete", "runs":
		if len(operands) != 1 {
			return fmt.Errorf("usage: shelton cron %s <job>", action)
		}
	case "add":
		if len(operands) != 1 {
			return errors.New("usage: shelton cron add <name>")
		}
	}
	return nil
}

func buildCronRequest(kind, expr, timezone, prompt, promptFile, script, scriptFile string,
	skills []string, workdir, platform, chat, thread string, paused bool, name string) (cron.CreateRequest, error) {
	if prompt != "" && promptFile != "" {
		return cron.CreateRequest{}, model.NewError(model.CodeInvalidInput, "cli.cron",
			"--prompt and --prompt-file are mutually exclusive")
	}
	if script != "" && scriptFile != "" {
		return cron.CreateRequest{}, model.NewError(model.CodeInvalidInput, "cli.cron",
			"--script and --script-file are mutually exclusive")
	}
	if promptFile != "" {
		content, err := readCronFile(promptFile, 1<<20)
		if err != nil {
			return cron.CreateRequest{}, err
		}
		prompt = content
	}
	if scriptFile != "" {
		content, err := readCronFile(scriptFile, 1<<20)
		if err != nil {
			return cron.CreateRequest{}, err
		}
		script = content
	}
	request := cron.CreateRequest{
		Name:         name,
		ScheduleKind: model.CronScheduleKind(strings.TrimSpace(kind)),
		ScheduleExpr: expr,
		Timezone:     timezone,
		Prompt:       prompt,
		Skills:       skills,
		Workdir:      workdir,
		Script:       script,
		Paused:       paused,
	}
	if platform != "" || chat != "" || thread != "" {
		request.Delivery = &model.CronDelivery{
			Platform: platform,
			ChatID:   chat,
			ThreadID: thread,
		}
	}
	return request, nil
}

func readCronFile(path string, limit int64) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", model.WrapErrorf(model.CodeInvalidInput, "cli.cron", err, "open %s", path)
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return "", model.WrapErrorf(model.CodeInvalidInput, "cli.cron", err, "read %s", path)
	}
	if int64(len(data)) > limit {
		return "", model.NewError(model.CodeInvalidInput, "cli.cron",
			fmt.Sprintf("%s exceeds %d bytes", path, limit))
	}
	return string(data), nil
}

func printCronJobs(out io.Writer, jobs []model.CronJob) {
	if len(jobs) == 0 {
		fmt.Fprintln(out, "(no cron jobs)")
		return
	}
	fmt.Fprintf(out, "%-24s %-14s %-10s %-20s %-20s %s\n",
		"NAME", "ID", "STATE", "NEXT", "LAST", "SCHEDULE")
	for _, job := range jobs {
		state := "active"
		if job.Paused {
			state = "paused"
		}
		last := "-"
		if !job.LastRunAt.IsZero() {
			last = formatCronTime(job.LastRunAt)
			if job.LastStatus != "" {
				last += " " + job.LastStatus
			}
		}
		fmt.Fprintf(out, "%-24s %-14s %-10s %-20s %-20s %s %s\n",
			truncateCell(job.Name, 24), truncateCell(job.ID, 14), state,
			formatCronTime(job.NextRunAt), last,
			job.ScheduleKind, job.ScheduleExpr)
	}
}

func printCronJob(out io.Writer, job model.CronJob) {
	fmt.Fprintf(out, "name:       %s\n", job.Name)
	fmt.Fprintf(out, "id:         %s\n", job.ID)
	fmt.Fprintf(out, "schedule:   %s %s\n", job.ScheduleKind, job.ScheduleExpr)
	if job.Timezone != "" {
		fmt.Fprintf(out, "timezone:   %s\n", job.Timezone)
	}
	fmt.Fprintf(out, "state:      %s\n", cronState(job))
	fmt.Fprintf(out, "next:       %s\n", formatCronTime(job.NextRunAt))
	fmt.Fprintf(out, "last run:   %s\n", formatCronTime(job.LastRunAt))
	if job.LastStatus != "" {
		fmt.Fprintf(out, "last state: %s\n", job.LastStatus)
	}
	if job.LastError != "" {
		fmt.Fprintf(out, "last error: %s\n", job.LastError)
	}
	if job.Workdir != "" {
		fmt.Fprintf(out, "workdir:    %s\n", job.Workdir)
	}
	if len(job.Skills) > 0 {
		fmt.Fprintf(out, "skills:     %s\n", strings.Join(job.Skills, ", "))
	}
	if job.Delivery != nil {
		fmt.Fprintf(out, "delivery:   %s chat %s", job.Delivery.Platform, job.Delivery.ChatID)
		if job.Delivery.ThreadID != "" {
			fmt.Fprintf(out, " thread %s", job.Delivery.ThreadID)
		}
		fmt.Fprintln(out)
	}
	if job.Script != "" {
		fmt.Fprintf(out, "mode:       script (%d bytes)\n", len(job.Script))
	} else {
		fmt.Fprintf(out, "mode:       agent\nprompt:     %s\n", job.Prompt)
	}
}

func printCronRuns(out io.Writer, runs []model.CronRun) {
	if len(runs) == 0 {
		fmt.Fprintln(out, "(no runs)")
		return
	}
	fmt.Fprintf(out, "%-16s %-14s %-20s %-20s %-12s %s\n",
		"RUN", "STATUS", "STARTED", "ENDED", "SESSION", "DETAIL")
	for _, run := range runs {
		ended := "-"
		if run.EndedAt != nil {
			ended = formatCronTime(*run.EndedAt)
		}
		detail := run.Error
		if detail == "" {
			detail = singleLine(run.Output, 120)
		}
		fmt.Fprintf(out, "%-16s %-14s %-20s %-20s %-12s %s\n",
			truncateCell(run.ID, 16), run.Status, formatCronTime(run.StartedAt), ended,
			truncateCell(run.SessionID, 12), detail)
	}
}

func cronState(job model.CronJob) string {
	if job.Paused {
		return "paused"
	}
	return "active"
}

func formatCronTime(value time.Time) string {
	if value.IsZero() {
		return "-"
	}
	return value.UTC().Format(time.RFC3339)
}

func singleLine(value string, limit int) string {
	value = strings.Join(strings.Fields(value), " ")
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit]) + "..."
}

func truncateCell(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit-1]) + "…"
}

func cronCLIError(err error) error {
	var typed *model.Error
	if errors.As(err, &typed) && typed.Message != "" {
		return errors.New(typed.Message)
	}
	return err
}

// stringListFlag collects a repeatable string flag.
type stringListFlag []string

func (s *stringListFlag) String() string { return strings.Join(*s, ",") }

func (s *stringListFlag) Set(value string) error {
	value = strings.TrimSpace(value)
	if value != "" {
		*s = append(*s, value)
	}
	return nil
}

// splitCronArgs allows flags before or after positional operands. Booleans and
// flags with separate values are distinguished by name so a following operand
// is never swallowed.
func splitCronArgs(args []string) (flags, operands []string) {
	valueFlags := map[string]bool{
		"home": true, "profile": true, "config": true, "limit": true,
		"schedule-kind": true, "schedule": true, "timezone": true,
		"prompt": true, "prompt-file": true, "script": true, "script-file": true,
		"skill": true, "workdir": true, "deliver-platform": true,
		"deliver-chat": true, "deliver-thread": true,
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

func flagWasSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(item *flag.Flag) {
		if item.Name == name {
			set = true
		}
	})
	return set
}
