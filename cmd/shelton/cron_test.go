package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shelton/internal/app"
	"shelton/internal/cron"
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

func cronTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	config := `config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: "http://127.0.0.1:1"
`
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(config), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("SHELTON_HOME", home)
	return home
}

func runCronCLI(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := runCron(args, &out, &errOut)
	return out.String(), errOut.String(), code
}

func TestRunCronUsageAndValidation(t *testing.T) {
	cronTestHome(t)
	tests := []struct {
		name string
		args []string
		want int
	}{
		{name: "no args", args: nil, want: 2},
		{name: "help", args: []string{"help"}, want: 0},
		{name: "flag help", args: []string{"--help"}, want: 0},
		{name: "unknown", args: []string{"explode"}, want: 2},
		{name: "list extra", args: []string{"list", "extra"}, want: 2},
		{name: "show missing job", args: []string{"show"}, want: 2},
		{name: "add missing name", args: []string{"add"}, want: 2},
		{name: "add missing schedule", args: []string{"add", "nightly"}, want: 2},
		{name: "bad flag", args: []string{"list", "--nope"}, want: 2},
		{name: "limit on show", args: []string{"show", "job", "--limit", "3"}, want: 2},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			_, _, code := runCronCLI(t, test.args...)
			if code != test.want {
				t.Fatalf("exit code = %d, want %d", code, test.want)
			}
		})
	}
}

func TestRunCronLifecycle(t *testing.T) {
	home := cronTestHome(t)

	out, errOut, code := runCronCLI(t, "add", "nightly",
		"--home", home,
		"--schedule-kind", "every",
		"--schedule", "every 2h",
		"--prompt", "summarize the day",
		"--skill", "alpha",
		"--skill", "beta",
		"--deliver-platform", "telegram",
		"--deliver-chat", "42",
		"--deliver-thread", "7",
	)
	if code != 0 {
		t.Fatalf("add exit = %d, stderr = %q", code, errOut)
	}
	if !strings.Contains(out, "created nightly") || !strings.Contains(out, "next ") {
		t.Errorf("add output = %q", out)
	}

	out, errOut, code = runCronCLI(t, "list", "--home", home)
	if code != 0 {
		t.Fatalf("list exit = %d, stderr = %q", code, errOut)
	}
	for _, want := range []string{"NAME", "nightly", "active", "every", "every 2h"} {
		if !strings.Contains(out, want) {
			t.Errorf("list output missing %q:\n%s", want, out)
		}
	}

	out, errOut, code = runCronCLI(t, "show", "nightly", "--home", home)
	if code != 0 {
		t.Fatalf("show exit = %d, stderr = %q", code, errOut)
	}
	for _, want := range []string{"name:       nightly", "mode:       agent", "summarize the day",
		"skills:     alpha, beta", "delivery:   telegram chat 42 thread 7"} {
		if !strings.Contains(out, want) {
			t.Errorf("show output missing %q:\n%s", want, out)
		}
	}

	out, errOut, code = runCronCLI(t, "pause", "nightly", "--home", home)
	if code != 0 || !strings.Contains(out, "paused nightly") {
		t.Fatalf("pause = %d, %q, %q", code, out, errOut)
	}
	out, errOut, code = runCronCLI(t, "list", "--home", home)
	if code != 0 || !strings.Contains(out, "paused") {
		t.Fatalf("list after pause = %d, %q, %q", code, out, errOut)
	}

	out, errOut, code = runCronCLI(t, "resume", "nightly", "--home", home)
	if code != 0 || !strings.Contains(out, "resumed nightly") {
		t.Fatalf("resume = %d, %q, %q", code, out, errOut)
	}
	out, errOut, code = runCronCLI(t, "run", "nightly", "--home", home)
	if code != 0 || !strings.Contains(out, "next scheduler tick") {
		t.Fatalf("run = %d, %q, %q", code, out, errOut)
	}

	out, errOut, code = runCronCLI(t, "runs", "nightly", "--home", home)
	if code != 0 || !strings.Contains(out, "(no runs)") {
		t.Fatalf("empty runs = %d, %q, %q", code, out, errOut)
	}

	// Seed a finished run so the runs view and limit are covered.
	var job model.CronJob
	if err := app.CronCLI(context.Background(), app.CronCLIOptions{Home: home, Version: version},
		func(ctx context.Context, service *cron.Service) error {
			var err error
			job, err = service.Get(ctx, "nightly")
			return err
		}); err != nil {
		t.Fatalf("load job: %v", err)
	}
	store, err := sqlite.Open(context.Background(), filepath.Join(home, "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = store.Close() }()
	started := time.Now().UTC()
	run := model.CronRun{ID: "run-seed", JobID: job.ID, StartedAt: started, Status: model.CronRunRunning}
	if claimed, err := store.ClaimCronRun(context.Background(), job.ID, job.NextRunAt, started.Add(time.Hour), run); err != nil || !claimed {
		t.Fatalf("claim run = %v, %v", claimed, err)
	}
	if _, err := store.FinishCronRun(context.Background(), run.ID, model.CronRunSuccess,
		"seed output", "", "sess-seed", started.Add(time.Second)); err != nil {
		t.Fatalf("finish run: %v", err)
	}

	out, errOut, code = runCronCLI(t, "runs", "nightly", "--limit", "1", "--home", home)
	if code != 0 {
		t.Fatalf("runs exit = %d, stderr = %q", code, errOut)
	}
	for _, want := range []string{"RUN", "run-seed", "success", "sess-seed", "seed output"} {
		if !strings.Contains(out, want) {
			t.Errorf("runs output missing %q:\n%s", want, out)
		}
	}
}

func TestRunCronScriptAndFiles(t *testing.T) {
	home := cronTestHome(t)
	promptFile := filepath.Join(home, "prompt.txt")
	if err := os.WriteFile(promptFile, []byte("from a file\n"), 0o600); err != nil {
		t.Fatalf("write prompt file: %v", err)
	}
	scriptFile := filepath.Join(home, "job.sh")
	if err := os.WriteFile(scriptFile, []byte("printf 'from script\\n'\n"), 0o600); err != nil {
		t.Fatalf("write script file: %v", err)
	}
	workdir := t.TempDir()

	out, errOut, code := runCronCLI(t, "add", "file prompt",
		"--home", home,
		"--schedule-kind", "every",
		"--schedule", "every 1h",
		"--prompt-file", promptFile,
		"--workdir", workdir,
	)
	if code != 0 {
		t.Fatalf("add prompt-file = %d, stderr = %q", code, errOut)
	}
	if !strings.Contains(out, "created file prompt") {
		t.Errorf("add prompt-file output = %q", out)
	}
	out, _, _ = runCronCLI(t, "show", "file prompt", "--home", home)
	if !strings.Contains(out, "from a file") || !strings.Contains(out, "workdir:    "+workdir) {
		t.Errorf("show prompt-file = %q", out)
	}

	out, errOut, code = runCronCLI(t, "add", "file script",
		"--home", home,
		"--schedule-kind", "every",
		"--schedule", "every 1h",
		"--script-file", scriptFile,
	)
	if code != 0 {
		t.Fatalf("add script-file = %d, stderr = %q", code, errOut)
	}
	out, _, _ = runCronCLI(t, "show", "file script", "--home", home)
	if !strings.Contains(out, "mode:       script") || strings.Contains(out, "from script") {
		t.Errorf("show script-file leaked contents or missed mode:\n%s", out)
	}

	// Prompt and script modes are mutually exclusive.
	_, errOut, code = runCronCLI(t, "add", "both",
		"--home", home,
		"--schedule-kind", "every",
		"--schedule", "every 1h",
		"--prompt", "task",
		"--script", "echo hi",
	)
	if code != 1 || !strings.Contains(errOut, "cannot have both") {
		t.Fatalf("prompt+script = %d, %q", code, errOut)
	}
	_, errOut, code = runCronCLI(t, "add", "dup prompt",
		"--home", home,
		"--schedule-kind", "every",
		"--schedule", "every 1h",
		"--prompt", "task",
		"--prompt-file", promptFile,
	)
	if code != 1 || !strings.Contains(errOut, "mutually exclusive") {
		t.Fatalf("prompt+prompt-file = %d, %q", code, errOut)
	}
}

func TestRunCronDeleteAndErrors(t *testing.T) {
	home := cronTestHome(t)
	if _, _, code := runCronCLI(t, "add", "temporary",
		"--home", home, "--schedule-kind", "every", "--schedule", "every 1h", "--prompt", "task"); code != 0 {
		t.Fatal("add failed")
	}
	if _, _, code := runCronCLI(t, "runs", "temporary", "--limit", "0", "--home", home); code != 1 {
		t.Fatalf("invalid limit exit = %d, want 1", code)
	}
	out, errOut, code := runCronCLI(t, "delete", "temporary", "--home", home)
	if code != 0 || !strings.Contains(out, "run history is retained") {
		t.Fatalf("delete = %d, %q, %q", code, out, errOut)
	}
	if _, _, code := runCronCLI(t, "show", "temporary", "--home", home); code != 1 {
		t.Fatalf("show deleted exit = %d, want 1", code)
	}
	if _, _, code := runCronCLI(t, "pause", "missing", "--home", home); code != 1 {
		t.Fatalf("pause missing exit = %d, want 1", code)
	}
}

func TestSplitCronArgs(t *testing.T) {
	flags, operands := splitCronArgs([]string{
		"--home", "/tmp/home", "nightly", "--schedule-kind=every", "--schedule", "every 1h",
		"--paused", "--skill", "alpha",
	})
	if len(operands) != 1 || operands[0] != "nightly" {
		t.Fatalf("operands = %v", operands)
	}
	joined := strings.Join(flags, " ")
	for _, want := range []string{"--home /tmp/home", "--schedule-kind=every", "--schedule every 1h", "--paused", "--skill alpha"} {
		if !strings.Contains(joined, want) {
			t.Errorf("flags missing %q: %v", want, flags)
		}
	}
}
