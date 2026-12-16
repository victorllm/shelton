package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"shelton/internal/app/ops/backup"
	"shelton/internal/config"
	"shelton/internal/gateway/pairing"
)

func pairingTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("SHELTON_HOME", home)
	return home
}

func seedPairingRequest(t *testing.T, home string) pairing.Request {
	t.Helper()
	store, err := pairing.Open(filepath.Join(home, "gateway", "pairings.json"))
	if err != nil {
		t.Fatalf("open pairing store: %v", err)
	}
	request, err := store.Request(context.Background(), "telegram", "42", "alice")
	if err != nil {
		t.Fatalf("seed pairing request: %v", err)
	}
	return request
}

func TestRunPairingListHidesCodes(t *testing.T) {
	home := pairingTestHome(t)
	request := seedPairingRequest(t, home)

	var out, errOut bytes.Buffer
	if code := runPairing([]string{"list"}, &out, &errOut); code != 0 {
		t.Fatalf("exit code = %d, stderr = %q", code, errOut.String())
	}
	text := out.String()
	if strings.Contains(text, request.Code) {
		t.Fatalf("list printed the pairing code:\n%s", text)
	}
	for _, want := range []string{"pending:", "telegram", "user 42", "alice", "approved:"} {
		if !strings.Contains(text, want) {
			t.Errorf("list output missing %q:\n%s", want, text)
		}
	}
}

func TestRunPairingApproveAndRevoke(t *testing.T) {
	home := pairingTestHome(t)
	request := seedPairingRequest(t, home)

	// Flags after operands are accepted and still select the temporary home.
	var out, errOut bytes.Buffer
	code := runPairing([]string{"approve", "telegram", request.Code, "--home", home}, &out, &errOut)
	if code != 0 {
		t.Fatalf("approve exit = %d, stderr = %q", code, errOut.String())
	}
	if !strings.Contains(out.String(), "approved telegram user 42") {
		t.Errorf("approve output = %q", out.String())
	}
	if strings.Contains(out.String(), request.Code) {
		t.Errorf("approve printed the pairing code: %q", out.String())
	}

	out.Reset()
	errOut.Reset()
	if code := runPairing([]string{"list", "--home", home}, &out, &errOut); code != 0 {
		t.Fatalf("list exit = %d, stderr = %q", code, errOut.String())
	}
	if !strings.Contains(out.String(), "approved") ||
		!strings.Contains(out.String(), "user 42") ||
		strings.Contains(out.String(), request.Code) {
		t.Errorf("list after approve = %q", out.String())
	}

	out.Reset()
	errOut.Reset()
	if code := runPairing([]string{"revoke", "telegram", "42", "--home", home}, &out, &errOut); code != 0 {
		t.Fatalf("revoke exit = %d, stderr = %q", code, errOut.String())
	}
	if !strings.Contains(out.String(), "revoked telegram user 42") {
		t.Errorf("revoke output = %q", out.String())
	}

	out.Reset()
	errOut.Reset()
	if code := runPairing([]string{"revoke", "telegram", "42", "--home", home}, &out, &errOut); code != 1 {
		t.Fatalf("second revoke exit = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "no pairing entry") {
		t.Errorf("second revoke stderr = %q", errOut.String())
	}
}

func TestRunPairingInvalidCodeDoesNotEchoIt(t *testing.T) {
	home := pairingTestHome(t)
	seedPairingRequest(t, home)

	var out, errOut bytes.Buffer
	const wrong = "ZZZZZZZZ"
	code := runPairing([]string{"approve", "telegram", wrong, "--home", home}, &out, &errOut)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if strings.Contains(errOut.String(), wrong) {
		t.Fatalf("error echoed the submitted code: %q", errOut.String())
	}
	if !strings.Contains(errOut.String(), "invalid or expired") {
		t.Errorf("stderr = %q", errOut.String())
	}
}

func TestRunPairingUsageErrors(t *testing.T) {
	pairingTestHome(t)
	tests := []struct {
		name string
		args []string
		want int
	}{
		{name: "no args", args: nil, want: 2},
		{name: "help", args: []string{"help"}, want: 0},
		{name: "flag help", args: []string{"--help"}, want: 0},
		{name: "unknown", args: []string{"frobnicate"}, want: 2},
		{name: "approve missing code", args: []string{"approve", "telegram"}, want: 2},
		{name: "revoke missing user", args: []string{"revoke", "telegram"}, want: 2},
		{name: "list extra", args: []string{"list", "extra"}, want: 2},
		{name: "bad flag", args: []string{"list", "--nope"}, want: 2},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			if code := runPairing(test.args, &out, &errOut); code != test.want {
				t.Fatalf("exit code = %d, want %d (stdout %q, stderr %q)",
					code, test.want, out.String(), errOut.String())
			}
		})
	}
}

func TestRunPairingProfileFlag(t *testing.T) {
	home := pairingTestHome(t)
	profileHome := filepath.Join(home, "profiles", "work")
	store, err := pairing.Open(filepath.Join(profileHome, "gateway", "pairings.json"))
	if err != nil {
		t.Fatalf("open profile pairing store: %v", err)
	}
	request, err := store.Request(context.Background(), "telegram", "7", "bob")
	if err != nil {
		t.Fatalf("seed profile request: %v", err)
	}

	var out, errOut bytes.Buffer
	code := runPairing([]string{"approve", "--profile", "work", "telegram", request.Code}, &out, &errOut)
	if code != 0 {
		t.Fatalf("exit code = %d, stderr = %q", code, errOut.String())
	}
	if !strings.Contains(out.String(), "user 7") {
		t.Errorf("approve output = %q", out.String())
	}
}

func TestPairingMutationHonorsProfileLock(t *testing.T) {
	home := t.TempDir()
	res, err := config.Load(config.Options{Home: home})
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if err := res.Paths.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}
	lock, err := backup.AcquireProfileLock(res.Paths, "test")
	if err != nil {
		t.Fatalf("AcquireProfileLock: %v", err)
	}
	defer func() { _ = lock.Close() }()
	var out, errOut bytes.Buffer
	code := runPairing([]string{"revoke", "telegram", "user-1", "--home", home}, &out, &errOut)
	if code != 1 || !strings.Contains(errOut.String(), "already served") {
		t.Fatalf("pairing revoke code=%d stderr=%q", code, errOut.String())
	}
}
