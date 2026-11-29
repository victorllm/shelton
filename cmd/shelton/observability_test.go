package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"shelton/internal/app"
	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

func seedUsageProfile(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	paths, err := config.ResolvePaths(config.PathOptions{Home: home})
	if err != nil {
		t.Fatalf("resolve paths: %v", err)
	}
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("ensure dirs: %v", err)
	}
	ctx := context.Background()
	store, err := sqlite.Open(ctx, paths.StateDB())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	now := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	if err := store.CreateConversation(ctx, model.Conversation{
		ID: "conv-cli", Kind: model.ConversationCLI, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	if err := store.CreateSession(ctx, model.Session{
		ID: "sess-cli", ConversationID: "conv-cli", Source: model.SourceCLI,
		Model: "model-a", Status: model.SessionActive, StartedAt: now,
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := store.RecordUsage(ctx, model.UsageRecord{
		SessionID: "sess-cli",
		Provider:  "provider-a",
		Model:     "model-a",
		Usage:     model.Usage{InputTokens: 1000, OutputTokens: 200, CostUSD: 0.125},
		CreatedAt: now,
	}); err != nil {
		t.Fatalf("record usage: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	return home
}

func TestRunUsageJSONAndValidation(t *testing.T) {
	home := seedUsageProfile(t)
	var out, errOut bytes.Buffer
	code := runUsage([]string{"--home", home, "--json"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("runUsage() = %d, stderr = %s", code, errOut.String())
	}
	var summary model.UsageSummary
	if err := json.Unmarshal(out.Bytes(), &summary); err != nil {
		t.Fatalf("decode usage JSON: %v\n%s", err, out.String())
	}
	if summary.Calls != 1 || summary.Usage.InputTokens != 1000 ||
		summary.Usage.OutputTokens != 200 || summary.Usage.CostUSD != 0.125 {
		t.Errorf("summary = %+v", summary)
	}

	out.Reset()
	errOut.Reset()
	code = runUsage([]string{"--home", home}, &out, &errOut)
	if code != 0 {
		t.Fatalf("runUsage() text = %d, stderr = %s", code, errOut.String())
	}
	text := out.String()
	for _, want := range []string{"Scope:", "Calls: 1", "Estimated cost: $0.125000", "By model", "model-a"} {
		if !strings.Contains(text, want) {
			t.Errorf("usage output missing %q:\n%s", want, text)
		}
	}
}

func TestRunUsageValidationErrors(t *testing.T) {
	var out, errOut bytes.Buffer
	tests := [][]string{
		{"--since", "not-a-time"},
		{"--today", "--since", "2026-11-01"},
		{"--until", "2026-11-01", "--since", "2026-11-02"},
		{"unexpected"},
	}
	for _, args := range tests {
		out.Reset()
		errOut.Reset()
		if code := runUsage(args, &out, &errOut); code != 2 {
			t.Errorf("runUsage(%v) = %d, want 2 (stderr %s)", args, code, errOut.String())
		}
	}
	out.Reset()
	if code := runUsage([]string{"help"}, &out, &errOut); code != 0 {
		t.Errorf("runUsage(help) = %d, want 0", code)
	}
	if !strings.Contains(out.String(), "shelton usage") {
		t.Errorf("help output = %q", out.String())
	}

	// A profile without a database is an operational error, not a usage error.
	out.Reset()
	errOut.Reset()
	if code := runUsage([]string{"--home", t.TempDir()}, &out, &errOut); code != 1 {
		t.Errorf("runUsage(missing db) = %d, want 1 (stderr %s)", code, errOut.String())
	}
}

func TestRunDoctorJSONAndExitCodes(t *testing.T) {
	home := t.TempDir()
	var out, errOut bytes.Buffer
	code := runDoctor([]string{"--home", home, "--json"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("runDoctor() = %d, stderr = %s, out = %s", code, errOut.String(), out.String())
	}
	var report app.DoctorReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("decode doctor JSON: %v\n%s", err, out.String())
	}
	if report.Profile != "default" || len(report.Checks) == 0 {
		t.Errorf("report = %+v", report)
	}

	// Corrupting state.db must produce exit code 1.
	paths, err := config.ResolvePaths(config.PathOptions{Home: home})
	if err != nil {
		t.Fatalf("resolve paths: %v", err)
	}
	if err := os.MkdirAll(paths.Home(), 0o700); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}
	if err := os.WriteFile(paths.StateDB(), []byte("garbage"), 0o600); err != nil {
		t.Fatalf("write corrupt database: %v", err)
	}
	out.Reset()
	errOut.Reset()
	if code := runDoctor([]string{"--home", home}, &out, &errOut); code != 1 {
		t.Errorf("runDoctor(corrupt) = %d, want 1\n%s%s", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "[error]") {
		t.Errorf("doctor output missing error status:\n%s", out.String())
	}

	out.Reset()
	errOut.Reset()
	if code := runDoctor([]string{"--bogus"}, &out, &errOut); code != 2 {
		t.Errorf("runDoctor(bad flag) = %d, want 2", code)
	}
	out.Reset()
	if code := runDoctor([]string{"help"}, &out, &errOut); code != 0 {
		t.Errorf("runDoctor(help) = %d, want 0", code)
	}
	if !strings.Contains(out.String(), "shelton doctor") {
		t.Errorf("help output = %q", out.String())
	}
}
