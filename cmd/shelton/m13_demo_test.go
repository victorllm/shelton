package main

// M13 gate demo: real binary audit query, age keygen/backup/restore and
// doctor security output. Policy matching is covered by the approval package
// tests run by scripts/m13-gate.sh.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"shelton/internal/app"
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

func m13SeedProfile(t *testing.T, home string) {
	t.Helper()
	config := `config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: "http://127.0.0.1:1"
`
	writeE2EFile(t, filepath.Join(home, "config.yaml"), config, 0o600)
	ctx := context.Background()
	store, err := sqlite.Open(ctx, filepath.Join(home, "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	now := time.Now().UTC()
	if err := store.CreateConversation(ctx, model.Conversation{
		ID: "conv-m13", Kind: model.ConversationCLI, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		_ = store.Close()
		t.Fatalf("create conversation: %v", err)
	}
	if err := store.CreateSession(ctx, model.Session{
		ID: "sess-m13", ConversationID: "conv-m13", Source: model.SourceCLI,
		Status: model.SessionActive, StartedAt: now,
	}); err != nil {
		_ = store.Close()
		t.Fatalf("create session: %v", err)
	}
	if err := store.RecordToolAudit(ctx, model.ToolAuditRecord{
		SessionID: "sess-m13", ToolCallID: "call-m13", ToolName: "terminal",
		ArgsRedacted: "args", ResultSummary: "ok", Status: "ok", CreatedAt: now,
	}); err != nil {
		_ = store.Close()
		t.Fatalf("record tool audit: %v", err)
	}
	if err := store.RecordApproval(ctx, model.ApprovalRecord{
		ID: "approval-m13", SessionID: "sess-m13", ToolName: "terminal",
		CommandSummary: "echo hi", Risk: "safe", Decision: "allowed", CreatedAt: now,
	}); err != nil {
		_ = store.Close()
		t.Fatalf("record approval: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
}

func TestM13GateDemo(t *testing.T) {
	if testing.Short() {
		t.Skip("M13 gate demo builds and runs the real binary")
	}
	home := t.TempDir()
	m13SeedProfile(t, home)
	binary := buildE2EBinary(t)

	audit := runE2EBinary(t, binary, home, "", "audit", "query", "--home", home, "--json")
	if audit.code != 0 {
		t.Fatalf("audit query exit=%d\nstdout=%s\nstderr=%s", audit.code, audit.stdout, audit.stderr)
	}
	var result model.AuditResult
	if err := json.Unmarshal([]byte(audit.stdout), &result); err != nil {
		t.Fatalf("decode audit: %v\n%s", err, audit.stdout)
	}
	if len(result.ToolAudits) != 1 || len(result.Approvals) != 1 {
		t.Fatalf("audit result = %+v", result)
	}

	keyDir := t.TempDir()
	identity := filepath.Join(keyDir, "identity.txt")
	keygen := runE2EBinary(t, binary, home, "", "backup", "keygen", "--out", identity, "--json")
	if keygen.code != 0 {
		t.Fatalf("keygen exit=%d\nstdout=%s\nstderr=%s", keygen.code, keygen.stdout, keygen.stderr)
	}
	var key struct {
		Recipient string `json:"recipient"`
	}
	if err := json.Unmarshal([]byte(keygen.stdout), &key); err != nil || key.Recipient == "" {
		t.Fatalf("keygen output = %s err=%v", keygen.stdout, err)
	}
	info, err := os.Stat(identity)
	if err != nil || (info.Mode().Perm() != 0o600 && runtime.GOOS != "windows") {
		t.Fatalf("identity permissions = %v err=%v", info, err)
	}

	archive := filepath.Join(t.TempDir(), "profile.tar.gz.age")
	backup := runE2EBinary(t, binary, home, "", "backup", "--home", home,
		"--out", archive, "--encrypt-to", key.Recipient, "--json")
	if backup.code != 0 {
		t.Fatalf("encrypted backup exit=%d\nstdout=%s\nstderr=%s", backup.code, backup.stdout, backup.stderr)
	}
	raw, err := os.ReadFile(archive)
	if err != nil || !strings.HasPrefix(string(raw), "age-encryption.org/v1") {
		t.Fatalf("archive is not age encrypted: %v", err)
	}
	target := t.TempDir()
	restore := runE2EBinary(t, binary, target, "", "restore", "--home", target,
		"--from", archive, "--identity", identity, "--yes", "--json")
	if restore.code != 0 {
		t.Fatalf("encrypted restore exit=%d\nstdout=%s\nstderr=%s", restore.code, restore.stdout, restore.stderr)
	}
	if _, err := os.Stat(filepath.Join(target, "state.db")); err != nil {
		t.Fatalf("restored database missing: %v", err)
	}
	doctor := runE2EBinary(t, binary, home, "", "doctor", "--home", home, "--json")
	if doctor.code != 0 {
		t.Fatalf("doctor exit=%d\n%s\n%s", doctor.code, doctor.stdout, doctor.stderr)
	}
	var report app.DoctorReport
	if err := json.Unmarshal([]byte(doctor.stdout), &report); err != nil {
		t.Fatalf("decode doctor: %v", err)
	}
	foundSecurity := false
	for _, check := range report.Checks {
		if check.Name == "security" {
			foundSecurity = true
			if strings.Contains(strings.ToLower(check.Detail), "age1") {
				t.Fatalf("doctor leaked key material: %q", check.Detail)
			}
		}
	}
	if !foundSecurity || report.HasErrors() {
		t.Fatalf("doctor = %+v", report.Checks)
	}
}
