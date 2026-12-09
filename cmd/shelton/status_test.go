package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"shelton/internal/config"
	"shelton/internal/store/sqlite"
)

func TestStatusReportsDatabaseWithoutRuntime(t *testing.T) {
	home := t.TempDir()
	body := `config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: "http://127.0.0.1:1"
`
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	paths, err := config.ResolvePaths(config.PathOptions{Home: home})
	if err != nil {
		t.Fatalf("resolve paths: %v", err)
	}
	if store, err := sqlite.Open(t.Context(), paths.StateDB()); err != nil {
		t.Fatalf("create database: %v", err)
	} else if err := store.Close(); err != nil {
		t.Fatalf("close database: %v", err)
	}
	var out, errOut bytes.Buffer
	code := runStatusCommand([]string{"--home", home, "--json"}, &out, &errOut)
	if code != 1 {
		t.Fatalf("status exit = %d, stderr=%s", code, errOut.String())
	}
	var report statusReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("decode status: %v\n%s", err, out.String())
	}
	if report.Serve || report.ServeError == "" {
		t.Fatalf("serve status = %+v", report)
	}
	if report.Database == nil || report.Database.SchemaVersion == 0 {
		t.Fatalf("database status = %+v", report.Database)
	}
	if strings.Contains(out.String(), "sk-") {
		t.Fatal("status leaked a secret")
	}
}
