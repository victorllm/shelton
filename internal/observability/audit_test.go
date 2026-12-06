package observability

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func writeAuditFile(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func TestPruneAuditLogsKeepsWindowAndToday(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "events.jsonl")
	now := time.Date(2026, 12, 6, 15, 30, 0, 0, time.UTC)
	day := func(offset int) string {
		return "events-" + now.AddDate(0, 0, offset).Format("2006-01-02") + ".jsonl"
	}
	// keepDays=30 keeps the 29 previous calendar days plus today: files on the
	// cutoff day (today-29) survive.
	writeAuditFile(t, dir, day(0))
	writeAuditFile(t, dir, day(-29))
	writeAuditFile(t, dir, day(-30))
	writeAuditFile(t, dir, day(-45))
	// Unrelated files must never be touched.
	writeAuditFile(t, dir, "other-2020-01-01.jsonl")
	writeAuditFile(t, dir, "events-not-a-date.jsonl")
	writeAuditFile(t, dir, "events-2020-01-01.txt")
	writeAuditFile(t, dir, "events.jsonl")
	subdir := filepath.Join(dir, "events-2019-01-01.jsonl")
	if err := os.Mkdir(subdir, 0o700); err != nil {
		t.Fatalf("create directory shaped like an audit file: %v", err)
	}
	symlinkCreated := false
	if err := os.Symlink(filepath.Join(dir, day(-500)), filepath.Join(dir, "events-2019-02-02.jsonl")); err == nil {
		symlinkCreated = true
	}

	deleted, err := PruneAuditLogs(base, 30, now)
	if err != nil {
		t.Fatalf("PruneAuditLogs() error = %v", err)
	}
	if deleted != 2 {
		t.Errorf("deleted = %d, want 2", deleted)
	}
	for _, keep := range []string{day(0), day(-29), "other-2020-01-01.jsonl",
		"events-not-a-date.jsonl", "events-2020-01-01.txt", "events.jsonl"} {
		if _, err := os.Stat(filepath.Join(dir, keep)); err != nil {
			t.Errorf("expected %s to survive: %v", keep, err)
		}
	}
	for _, gone := range []string{day(-30), day(-45)} {
		if _, err := os.Stat(filepath.Join(dir, gone)); !os.IsNotExist(err) {
			t.Errorf("expected %s to be removed, stat error = %v", gone, err)
		}
	}
	if info, err := os.Stat(subdir); err != nil || !info.IsDir() {
		t.Errorf("directory shaped like an audit file was removed: %v, %v", info, err)
	}
	if symlinkCreated {
		if _, err := os.Lstat(filepath.Join(dir, "events-2019-02-02.jsonl")); err != nil {
			t.Errorf("audit symlink was removed: %v", err)
		}
	}
}

func TestPruneAuditLogsDisabledOrMissingDirectory(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "events.jsonl")
	old := filepath.Join(dir, "events-2020-01-01.jsonl")
	writeAuditFile(t, dir, filepath.Base(old))

	deleted, err := PruneAuditLogs(base, 0, time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("PruneAuditLogs(keepDays=0) error = %v", err)
	}
	if deleted != 0 {
		t.Errorf("keepDays=0 deleted %d files, want 0", deleted)
	}
	if _, err := os.Stat(old); err != nil {
		t.Errorf("keepDays=0 removed %s: %v", old, err)
	}

	missing := filepath.Join(dir, "absent", "events.jsonl")
	deleted, err = PruneAuditLogs(missing, 30, time.Now())
	if err != nil {
		t.Fatalf("PruneAuditLogs(missing dir) error = %v", err)
	}
	if deleted != 0 {
		t.Errorf("missing directory deleted %d files, want 0", deleted)
	}
}

func TestAuditLogUsesConfiguredBaseFile(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "security", "events.jsonl")
	log, err := NewAuditLog(base)
	if err != nil {
		t.Fatalf("NewAuditLog() error = %v", err)
	}
	eventTime := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	if err := log.Write(AuditEvent{
		Time:   eventTime,
		Type:   "tool.call",
		Detail: "Authorization: Bearer supersecret",
	}); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	path := filepath.Join(dir, "security", "events-2026-11-28.jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read configured audit file: %v", err)
	}
	if strings.Contains(string(data), "supersecret") {
		t.Errorf("audit line leaked a credential: %s", data)
	}
	if !strings.Contains(string(data), `"type":"tool.call"`) {
		t.Errorf("audit line = %s", data)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat configured audit file: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("audit file permissions = %04o, want 0600", info.Mode().Perm())
		}
	}
}
