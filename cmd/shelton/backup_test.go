package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"shelton/internal/app"
)

func TestBackupAndRestoreCLI(t *testing.T) {
	home := t.TempDir()
	archive := filepath.Join(t.TempDir(), "profile.tar.gz")

	var out, errOut bytes.Buffer
	code := runBackup([]string{"--home", home, "--out", archive, "--json"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("runBackup() code = %d, stderr = %s", code, errOut.String())
	}
	var backup app.BackupResult
	if err := json.Unmarshal(out.Bytes(), &backup); err != nil {
		t.Fatalf("decode backup JSON: %v\n%s", err, out.String())
	}
	if backup.Path != archive || backup.SizeBytes <= 0 {
		t.Errorf("backup result = %#v", backup)
	}
	if info, err := os.Stat(archive); err != nil {
		t.Fatalf("stat archive: %v", err)
	} else if info.Mode().Perm() != 0o600 {
		t.Errorf("archive mode = %o, want 600", info.Mode().Perm())
	}

	restoredHome := t.TempDir()
	out.Reset()
	errOut.Reset()
	code = runRestore([]string{"--home", restoredHome, "--from", archive, "--yes", "--json"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("runRestore() code = %d, stderr = %s", code, errOut.String())
	}
	var restore app.RestoreResult
	if err := json.Unmarshal(out.Bytes(), &restore); err != nil {
		t.Fatalf("decode restore JSON: %v\n%s", err, out.String())
	}
	if restore.SchemaVersion == 0 || len(restore.Restored) == 0 {
		t.Errorf("restore result = %#v", restore)
	}
	if _, err := os.Stat(filepath.Join(restoredHome, "state.db")); err != nil {
		t.Errorf("restored state.db: %v", err)
	}
}

func TestBackupAndRestoreCLIUsage(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := runBackup([]string{"help"}, &out, &errOut); code != 0 ||
		!strings.Contains(out.String(), "shelton backup") {
		t.Errorf("runBackup(help) code = %d, out = %q", code, out.String())
	}
	out.Reset()
	errOut.Reset()
	if code := runRestore([]string{"help"}, &out, &errOut); code != 0 ||
		!strings.Contains(out.String(), "shelton restore") {
		t.Errorf("runRestore(help) code = %d, out = %q", code, out.String())
	}

	out.Reset()
	errOut.Reset()
	if code := runBackup([]string{"extra"}, &out, &errOut); code != 2 {
		t.Errorf("runBackup(extra) code = %d, want 2", code)
	}
	out.Reset()
	errOut.Reset()
	if code := runRestore([]string{}, &out, &errOut); code != 2 ||
		!strings.Contains(errOut.String(), "--from is required") {
		t.Errorf("runRestore() code = %d, stderr = %q", code, errOut.String())
	}

	home := t.TempDir()
	archive := filepath.Join(t.TempDir(), "profile.tar.gz")
	if code := runBackup([]string{"--home", home, "--out", archive}, &out, &errOut); code != 0 {
		t.Fatalf("runBackup() code = %d, stderr = %s", code, errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := runRestore([]string{"--home", t.TempDir(), "--from", archive}, &out, &errOut); code != 1 ||
		!strings.Contains(errOut.String(), "--yes") {
		t.Errorf("runRestore(without --yes) code = %d, stderr = %q", code, errOut.String())
	}
}
