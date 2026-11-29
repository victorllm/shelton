package observability

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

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
