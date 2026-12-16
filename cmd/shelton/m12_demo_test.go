package main

// M12 gate demo: verifies the durable queue schema and CLI surface with the
// real binary. Actor-level lifecycle and crash recovery are covered by the
// session/store tests run by scripts/m12-gate.sh.

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shelton/internal/app"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

func m12WriteProfile(t *testing.T, home string) {
	t.Helper()
	config := `config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: "http://127.0.0.1:1"
agent:
  queue_retention_days: 30
`
	writeE2EFile(t, filepath.Join(home, "config.yaml"), config, 0o600)
	ctx := context.Background()
	store, err := sqlite.Open(ctx, filepath.Join(home, "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	now := time.Now().UTC()
	if err := store.CreateConversation(ctx, model.Conversation{
		ID: "conv-m12", Kind: model.ConversationCLI, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		_ = store.Close()
		t.Fatalf("create conversation: %v", err)
	}
	if err := store.EnqueueSessionMessage(ctx, model.SessionQueueMessage{
		ID: "q-m12", SessionKey: "cli:local:m12", ConversationID: "conv-m12",
		Text: "durable queue marker", Source: "cli", State: model.SessionQueueQueued,
		Priority: 50, CreatedAt: now,
	}); err != nil {
		_ = store.Close()
		t.Fatalf("enqueue: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
}

func TestM12GateDemo(t *testing.T) {
	if testing.Short() {
		t.Skip("M12 gate demo builds and runs the real binary")
	}
	home := t.TempDir()
	m12WriteProfile(t, home)
	binary := buildE2EBinary(t)
	list := runE2EBinary(t, binary, home, "", "session", "queue", "list", "cli:local:m12", "--home", home, "--json")
	if list.code != 0 {
		t.Fatalf("queue list exit=%d\nstdout:%s\nstderr:%s", list.code, list.stdout, list.stderr)
	}
	var status localapi.QueueStatus
	if err := json.Unmarshal([]byte(list.stdout), &status); err != nil {
		t.Fatalf("decode queue list: %v\n%s", err, list.stdout)
	}
	if status.Queued != 1 || len(status.Items) != 1 || status.Items[0].ID != "q-m12" {
		t.Fatalf("queue status = %+v", status)
	}
	clear := runE2EBinary(t, binary, home, "", "session", "queue", "clear", "cli:local:m12",
		"--home", home, "--yes", "--json")
	if clear.code != 0 {
		t.Fatalf("queue clear exit=%d\nstdout:%s\nstderr:%s", clear.code, clear.stdout, clear.stderr)
	}
	var cleared map[string]any
	if err := json.Unmarshal([]byte(clear.stdout), &cleared); err != nil {
		t.Fatalf("decode queue clear: %v", err)
	}
	if cleared["canceled"].(float64) != 1 {
		t.Fatalf("cleared = %+v", cleared)
	}
	list = runE2EBinary(t, binary, home, "", "session", "queue", "list", "cli:local:m12", "--home", home, "--json")
	if err := json.Unmarshal([]byte(list.stdout), &status); err != nil {
		t.Fatalf("decode second queue list: %v", err)
	}
	if status.Queued != 0 {
		t.Fatalf("queue after clear = %+v", status)
	}
	doctor := runE2EBinary(t, binary, home, "", "doctor", "--home", home, "--json")
	if doctor.code != 0 {
		t.Fatalf("doctor exit=%d\n%s\n%s", doctor.code, doctor.stdout, doctor.stderr)
	}
	var report app.DoctorReport
	if err := json.Unmarshal([]byte(doctor.stdout), &report); err != nil {
		t.Fatalf("decode doctor: %v", err)
	}
	found := false
	for _, check := range report.Checks {
		if check.Name == "migrations" {
			found = true
			if !strings.Contains(check.Detail, currentSchemaDetail(t)) {
				t.Fatalf("migrations detail = %q", check.Detail)
			}
		}
	}
	if !found || report.HasErrors() {
		t.Fatalf("doctor = %+v", report.Checks)
	}
}
