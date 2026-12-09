package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestReadPaseoProviderAndHome(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	body := `{
		"agents": {"providers": {"shelton": {"command": ["/usr/bin/shelton", "acp", "--home", "/tmp/shelton-home"]}}},
		"daemon": {"auth": {"password": "must-not-be-read"}}
	}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write paseo config: %v", err)
	}
	_, provider, err := readPaseoProvider(path)
	if err != nil {
		t.Fatalf("readPaseoProvider: %v", err)
	}
	if len(provider.Command) != 4 || provider.Command[0] != "/usr/bin/shelton" {
		t.Fatalf("provider command = %#v", provider.Command)
	}
	if home := providerHome(provider.Command); home != "/tmp/shelton-home" {
		t.Fatalf("provider home = %q", home)
	}
}

func TestReadPaseoProviderRejectsMissingShelton(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"agents":{"providers":{}}}`), 0o600); err != nil {
		t.Fatalf("write paseo config: %v", err)
	}
	if _, _, err := readPaseoProvider(path); err == nil {
		t.Fatal("missing shelton provider was accepted")
	}
}

func TestPaseoSetupWritesProviderWithBackup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	body := `{"daemon":{"auth":{"password":"keep-hash"}},"agents":{"providers":{}}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write paseo config: %v", err)
	}
	var out, errOut bytes.Buffer
	code := runPaseoSetup([]string{"--paseo-config", path, "--home", "/tmp/shelton-home", "--write"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("setup exit = %d, stderr=%s", code, errOut.String())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	daemon := doc["daemon"].(map[string]any)
	auth := daemon["auth"].(map[string]any)
	if auth["password"] != "keep-hash" {
		t.Fatalf("daemon auth was not preserved: %+v", auth)
	}
	_, provider, err := readPaseoProvider(path)
	if err != nil || len(provider.Command) < 4 || provider.Command[1] != "acp" {
		t.Fatalf("provider = %#v err=%v", provider, err)
	}
	backups, err := filepath.Glob(path + ".bak.*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("backups = %v err=%v", backups, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("config mode = %v err=%v", info, err)
	}
}
