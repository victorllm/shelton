package app

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

func retentionTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func writeRetentionFile(t *testing.T, path, body string, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create parent of %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatalf("chtimes %s: %v", path, err)
	}
}

func TestPruneArtifactsTTLBoundaries(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	cutoff := now.AddDate(0, 0, -30)

	oldFile := filepath.Join(root, "conv", "turn", "old.txt")
	boundaryFile := filepath.Join(root, "conv", "turn", "boundary.txt")
	newFile := filepath.Join(root, "conv", "turn", "new.txt")
	nestedOld := filepath.Join(root, "conv", "turn", "nested", "deep-old.txt")
	writeRetentionFile(t, oldFile, "old", cutoff.Add(-time.Second))
	writeRetentionFile(t, boundaryFile, "boundary", cutoff)
	writeRetentionFile(t, newFile, "new", cutoff.Add(time.Second))
	writeRetentionFile(t, nestedOld, "nested", cutoff.AddDate(0, 0, -10))

	outsideTarget := filepath.Join(t.TempDir(), "target.txt")
	writeRetentionFile(t, outsideTarget, "outside", cutoff.AddDate(0, 0, -10))
	linkPath := filepath.Join(root, "conv", "turn", "link.txt")
	linkCreated := false
	if err := os.Symlink(outsideTarget, linkPath); err == nil {
		linkCreated = true
	}

	deleted, failed, err := pruneArtifacts(context.Background(), root, cutoff)
	if err != nil || failed != 0 {
		t.Fatalf("pruneArtifacts() = deleted %d, failed %d, err %v", deleted, failed, err)
	}
	if deleted != 2 {
		t.Errorf("deleted = %d, want 2", deleted)
	}
	for _, gone := range []string{oldFile, nestedOld} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("expected %s removed, stat error = %v", gone, err)
		}
	}
	for _, kept := range []string{boundaryFile, newFile} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("expected %s kept: %v", kept, err)
		}
	}
	if linkCreated {
		if _, err := os.Lstat(linkPath); err != nil {
			t.Errorf("artifact symlink was removed: %v", err)
		}
		if _, err := os.Stat(outsideTarget); err != nil {
			t.Errorf("symlink target outside the artifacts root was touched: %v", err)
		}
	}

	missing := filepath.Join(root, "does-not-exist")
	deleted, failed, err = pruneArtifacts(context.Background(), missing, cutoff)
	if err != nil || deleted != 0 || failed != 0 {
		t.Errorf("missing root = deleted %d, failed %d, err %v; want all zero", deleted, failed, err)
	}
}

func TestRetentionJanitorStartStopRunsInitialPass(t *testing.T) {
	_, paths := doctorProfile(t)
	now := time.Now().UTC()
	oldFile := filepath.Join(paths.ArtifactsDir(), "conv", "turn", "old.txt")
	writeRetentionFile(t, oldFile, "old", now.AddDate(0, 0, -40))

	janitor := newRetentionJanitor(retentionJanitorOptions{
		Logger:          retentionTestLogger(),
		ArtifactsDir:    paths.ArtifactsDir(),
		ArtifactTTLDays: 30,
		AuditFile:       filepath.Join(t.TempDir(), "audit.jsonl"),
	})
	janitor.start()
	janitor.stop()
	janitor.stop() // idempotent

	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Errorf("initial pass did not remove %s (stat error %v)", oldFile, err)
	}
}

func TestRetentionJanitorArtifactTTLZeroDisables(t *testing.T) {
	_, paths := doctorProfile(t)
	oldFile := filepath.Join(paths.ArtifactsDir(), "conv", "turn", "old.txt")
	writeRetentionFile(t, oldFile, "old", time.Now().UTC().AddDate(0, 0, -400))

	janitor := newRetentionJanitor(retentionJanitorOptions{
		Logger:          retentionTestLogger(),
		ArtifactsDir:    paths.ArtifactsDir(),
		ArtifactTTLDays: 0,
		AuditFile:       filepath.Join(t.TempDir(), "audit.jsonl"),
	})
	janitor.runOnce(context.Background())
	if _, err := os.Stat(oldFile); err != nil {
		t.Errorf("artifact_ttl_days=0 removed %s: %v", oldFile, err)
	}
}

func TestRetentionJanitorDefaults(t *testing.T) {
	janitor := newRetentionJanitor(retentionJanitorOptions{})
	if janitor.auditKeepDays != defaultAuditRetentionDays {
		t.Errorf("auditKeepDays = %d, want %d", janitor.auditKeepDays, defaultAuditRetentionDays)
	}
	if janitor.cronRunKeepDays != defaultCronRunRetentionDays {
		t.Errorf("cronRunKeepDays = %d, want %d", janitor.cronRunKeepDays, defaultCronRunRetentionDays)
	}
	if janitor.artifactTTL != 0 {
		t.Errorf("artifactTTL = %v, want disabled", janitor.artifactTTL)
	}
	if janitor.artifactInterval != retentionArtifactInterval || janitor.dailyInterval != retentionDailyInterval {
		t.Errorf("intervals = %v/%v", janitor.artifactInterval, janitor.dailyInterval)
	}

	var nilRuntime *Runtime
	if newRuntimeRetentionJanitor(nilRuntime) != nil {
		t.Error("nil runtime produced a janitor")
	}
	var nilJanitor *retentionJanitor
	nilJanitor.start()
	nilJanitor.stop()
	nilJanitor.runOnce(context.Background())
}

// TestRetentionJanitorPrunesWithoutTouchingUserData exercises the full wiring:
// old artifacts, old audit files and old terminal cron runs are removed while
// messages, usage, memories, the cron job and its latest result survive.
func TestRetentionJanitorPrunesWithoutTouchingUserData(t *testing.T) {
	home, paths := doctorProfile(t)
	ctx := context.Background()
	store, err := sqlite.Open(ctx, paths.StateDB())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now().UTC()
	logger := retentionTestLogger()
	auditFile := filepath.Join(paths.LogsDir(), "audit.jsonl")
	audit, err := newAuditSink(auditFile, paths, store, logger)
	if err != nil {
		t.Fatalf("new audit sink: %v", err)
	}

	// Artifacts: only files older than the TTL go away.
	oldArtifact := filepath.Join(paths.ArtifactsDir(), "conv", "turn", "old.txt")
	newArtifact := filepath.Join(paths.ArtifactsDir(), "conv", "turn", "new.txt")
	writeRetentionFile(t, oldArtifact, "old", now.AddDate(0, 0, -40))
	writeRetentionFile(t, newArtifact, "new", now.AddDate(0, 0, -1))

	// Daily audit files: the old day is pruned, today's file stays.
	oldAudit := filepath.Join(paths.LogsDir(), "audit-"+now.AddDate(0, 0, -40).Format("2006-01-02")+".jsonl")
	todayAudit := filepath.Join(paths.LogsDir(), "audit-"+now.Format("2006-01-02")+".jsonl")
	writeRetentionFile(t, oldAudit, "{}\n", now.AddDate(0, 0, -40))
	writeRetentionFile(t, todayAudit, "{}\n", now)

	// Cron: an old terminal run is pruned; a running run and the newest
	// terminal result are kept together with the job itself.
	job := model.CronJob{
		ID:           "job-retention",
		Name:         "retention",
		ScheduleKind: model.CronScheduleEvery,
		ScheduleExpr: "every 1h",
		Prompt:       "tick",
		NextRunAt:    now,
	}
	if err := store.CreateCronJob(ctx, job); err != nil {
		t.Fatalf("create cron job: %v", err)
	}
	claim := func(runID string, expectedNext, started time.Time) {
		t.Helper()
		claimed, err := store.ClaimCronRun(ctx, job.ID, expectedNext, expectedNext.Add(time.Hour),
			model.CronRun{ID: runID, JobID: job.ID, StartedAt: started, Status: model.CronRunRunning})
		if err != nil || !claimed {
			t.Fatalf("claim %s = %v, %v", runID, claimed, err)
		}
	}
	claim("run-old", now, now.AddDate(0, 0, -120))
	if updated, err := store.FinishCronRun(ctx, "run-old", model.CronRunSuccess,
		"old output", "", "", now.AddDate(0, 0, -120)); err != nil || !updated {
		t.Fatalf("finish run-old = %v, %v", updated, err)
	}
	claim("run-new", now.Add(time.Hour), now.AddDate(0, 0, -1))
	if updated, err := store.FinishCronRun(ctx, "run-new", model.CronRunSuccess,
		"new output", "", "", now.AddDate(0, 0, -1)); err != nil || !updated {
		t.Fatalf("finish run-new = %v, %v", updated, err)
	}
	claim("run-running", now.Add(2*time.Hour), now.AddDate(0, 0, -200))

	// User data the janitor must never touch.
	if err := store.CreateConversation(ctx, model.Conversation{
		ID: "conv-retention", Kind: model.ConversationCLI, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	if err := store.CreateSession(ctx, model.Session{
		ID: "sess-retention", ConversationID: "conv-retention",
		Source: model.SourceCLI, Status: model.SessionActive, StartedAt: now,
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if _, err := store.AppendMessages(ctx, "sess-retention", []model.Message{
		model.UserMessage("remember this"),
		model.AssistantMessage("kept"),
	}); err != nil {
		t.Fatalf("append messages: %v", err)
	}
	if err := store.RecordUsage(ctx, model.UsageRecord{
		SessionID: "sess-retention",
		Usage:     model.Usage{InputTokens: 12, OutputTokens: 4},
		CreatedAt: now,
	}); err != nil {
		t.Fatalf("record usage: %v", err)
	}
	memoryPath := paths.MemoryFile()
	userPath := paths.UserFile()
	writeRetentionFile(t, memoryPath, "memory entry\n", now.AddDate(0, 0, -400))
	writeRetentionFile(t, userPath, "user entry\n", now.AddDate(0, 0, -400))

	janitor := newRetentionJanitor(retentionJanitorOptions{
		Store:           store,
		Audit:           audit,
		Logger:          logger,
		ArtifactsDir:    paths.ArtifactsDir(),
		ArtifactTTLDays: 30,
		AuditFile:       auditFile,
		AuditKeepDays:   30,
		CronRunKeepDays: 90,
		Now:             func() time.Time { return now },
	})
	janitor.runOnce(ctx)

	for _, gone := range []string{oldArtifact, oldAudit} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("expected %s pruned, stat error = %v", gone, err)
		}
	}
	for _, kept := range []string{newArtifact, todayAudit, memoryPath, userPath} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("expected %s kept: %v", kept, err)
		}
	}
	if data, err := os.ReadFile(memoryPath); err != nil || string(data) != "memory entry\n" {
		t.Errorf("MEMORY.md changed: %q, %v", data, err)
	}

	remaining, err := store.CronRuns(ctx, job.ID, 10)
	if err != nil {
		t.Fatalf("cron runs: %v", err)
	}
	remainingIDs := make(map[string]bool, len(remaining))
	for _, run := range remaining {
		remainingIDs[run.ID] = true
	}
	if remainingIDs["run-old"] {
		t.Error("old terminal cron run survived")
	}
	if !remainingIDs["run-new"] || !remainingIDs["run-running"] {
		t.Errorf("cron runs after prune = %+v, want run-new and run-running", remaining)
	}
	if _, err := store.GetCronJob(ctx, job.ID); err != nil {
		t.Errorf("cron job was deleted: %v", err)
	}

	messages, err := store.Messages(ctx, "sess-retention")
	if err != nil || len(messages) != 2 {
		t.Errorf("messages = %d, %v; want 2", len(messages), err)
	}
	usage, err := store.QueryUsage(ctx, model.UsageFilter{SessionID: "sess-retention"})
	if err != nil || usage.Calls != 1 {
		t.Errorf("usage calls = %d, %v; want 1", usage.Calls, err)
	}

	// Pruning is audited with counts only. Scan every surviving daily file:
	// the event timestamp can land on the next UTC day when the test runs near
	// midnight, while the file created above uses the fixed janitor time.
	auditFiles, err := filepath.Glob(filepath.Join(paths.LogsDir(), "audit-*.jsonl"))
	if err != nil {
		t.Fatalf("list audit files: %v", err)
	}
	var auditText strings.Builder
	for _, path := range auditFiles {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read audit file %s: %v", path, err)
		}
		auditText.Write(data)
	}
	text := auditText.String()
	if !strings.Contains(text, `"type":"retention.prune"`) {
		t.Errorf("audit files have no retention event: %s", text)
	}
	if !strings.Contains(text, "audit_files deleted=1") || !strings.Contains(text, "cron_runs deleted=1") {
		t.Errorf("retention audit detail missing counts: %s", text)
	}
	if strings.Contains(text, home) || strings.Contains(text, "old.txt") {
		t.Errorf("retention audit leaked a path: %s", text)
	}
}

func TestRetentionJanitorPruneCronRunsBounded(t *testing.T) {
	_, paths := doctorProfile(t)
	ctx := context.Background()
	store, err := sqlite.Open(ctx, paths.StateDB())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now().UTC()
	job := model.CronJob{
		ID:           "job-bounded",
		Name:         "bounded",
		ScheduleKind: model.CronScheduleEvery,
		ScheduleExpr: "every 1h",
		Prompt:       "tick",
		NextRunAt:    now,
	}
	if err := store.CreateCronJob(ctx, job); err != nil {
		t.Fatalf("create cron job: %v", err)
	}
	// The newest terminal run must survive even when it is older than the
	// cutoff; every older terminal run is eligible.
	next := now
	for i, runID := range []string{"run-a", "run-b", "run-c"} {
		started := now.AddDate(0, 0, -200+i)
		claimed, err := store.ClaimCronRun(ctx, job.ID, next, next.Add(time.Hour),
			model.CronRun{ID: runID, JobID: job.ID, StartedAt: started, Status: model.CronRunRunning})
		if err != nil || !claimed {
			t.Fatalf("claim %s = %v, %v", runID, claimed, err)
		}
		if updated, err := store.FinishCronRun(ctx, runID, model.CronRunSuccess,
			"out", "", "", started); err != nil || !updated {
			t.Fatalf("finish %s = %v, %v", runID, updated, err)
		}
		next = next.Add(time.Hour)
	}

	janitor := newRetentionJanitor(retentionJanitorOptions{
		Store:           store,
		Logger:          retentionTestLogger(),
		AuditFile:       filepath.Join(t.TempDir(), "audit.jsonl"),
		CronRunKeepDays: 90,
		Now:             func() time.Time { return now },
	})
	deleted, err := janitor.pruneCronRuns(ctx, now)
	if err != nil {
		t.Fatalf("pruneCronRuns() error = %v", err)
	}
	if deleted != 2 {
		t.Errorf("deleted = %d, want 2", deleted)
	}
	remaining, err := store.CronRuns(ctx, job.ID, 10)
	if err != nil {
		t.Fatalf("cron runs: %v", err)
	}
	if len(remaining) != 1 || remaining[0].ID != "run-c" {
		t.Errorf("remaining runs = %+v, want only run-c", remaining)
	}
}
