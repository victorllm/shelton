package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const (
	releaseSmokeVersion = "1.2.3-smoke"
	releaseSmokeCommit  = "0123456"
	releaseSmokeDate    = "2026-12-02T00:00:00Z"
)

// TestReleaseSmoke is the portable release acceptance test: it builds the
// binary the same way the release pipeline does (version metadata injected
// with -ldflags, CGO off), verifies `shelton version`, and completes one
// minimal conversation against a loopback OpenAI-compatible provider.
//
// The test has no Unix-only assumptions so the CI matrix can run it natively
// on Linux, macOS and Windows. Release packaging itself is covered by
// scripts/release.sh and docs/release.md.
func TestReleaseSmoke(t *testing.T) {
	if testing.Short() {
		t.Skip("release smoke builds and runs the real binary")
	}

	binary := buildReleaseSmokeBinary(t)
	home := t.TempDir()

	version := runE2EBinary(t, binary, home, "", "version")
	if version.code != 0 {
		t.Fatalf("version exit = %d\nstdout:\n%s\nstderr:\n%s",
			version.code, version.stdout, version.stderr)
	}
	wantVersion := fmt.Sprintf(
		"shelton %s (commit %s, built %s, %s/%s)\n",
		releaseSmokeVersion, releaseSmokeCommit, releaseSmokeDate,
		runtime.GOOS, runtime.GOARCH,
	)
	if !strings.Contains(version.stdout, wantVersion) {
		t.Fatalf("version output = %q, want it to contain %q", version.stdout, wantVersion)
	}
	for _, leaked := range []string{e2eAPIKey, "E2E_API_KEY"} {
		if strings.Contains(version.stdout+version.stderr, leaked) {
			t.Errorf("version output leaked %q", leaked)
		}
	}

	provider := newE2EChatServer(t)
	workspace := t.TempDir()
	config := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: %q
    api_key_env: E2E_API_KEY
agent:
  workspace: %q
logging:
  level: warn
  format: text
  file: "${SHELTON_HOME}/logs/shelton.log"
`, provider.URL, workspace)
	writeE2EFile(t, filepath.Join(home, "config.yaml"), config, 0o600)
	writeE2EFile(t, filepath.Join(home, ".env"), "E2E_API_KEY="+e2eAPIKey+"\n", 0o600)

	chat := runE2EBinary(t, binary, home, "release smoke conversation\n", "chat", "-q")
	if chat.code != 0 {
		t.Fatalf("chat exit = %d\nstdout:\n%s\nstderr:\n%s", chat.code, chat.stdout, chat.stderr)
	}
	if !strings.Contains(chat.stdout, "reply-1") {
		t.Fatalf("chat stdout = %q, want reply-1", chat.stdout)
	}
	if strings.Contains(chat.stdout+chat.stderr, e2eAPIKey) {
		t.Errorf("chat output leaked the provider key")
	}

	requests, _, unauthorized := provider.snapshot()
	if len(requests) != 1 {
		t.Errorf("provider requests = %d, want 1", len(requests))
	}
	if unauthorized != 0 {
		t.Errorf("provider saw %d requests without the configured key", unauthorized)
	}

	info, err := os.Stat(filepath.Join(home, "state.db"))
	if err != nil {
		t.Fatalf("stat state.db: %v", err)
	}
	if info.Size() == 0 {
		t.Error("state.db is empty after a minimal conversation")
	}

	t.Logf("release smoke: %s/%s version=%s conversation=reply-1 state.db=%d bytes",
		runtime.GOOS, runtime.GOARCH, releaseSmokeVersion, info.Size())
}

func buildReleaseSmokeBinary(t *testing.T) string {
	t.Helper()
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go tool not available; skipping release smoke test")
	}
	name := "shelton"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	binary := filepath.Join(t.TempDir(), name)
	ldflags := fmt.Sprintf(
		"-s -w -X main.version=%s -X main.commit=%s -X main.date=%s",
		releaseSmokeVersion, releaseSmokeCommit, releaseSmokeDate,
	)
	cmd := exec.Command(goTool, "build", "-buildvcs=false", "-trimpath",
		"-ldflags", ldflags, "-o", binary, ".")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build release smoke binary: %v\n%s", err, out)
	}
	return binary
}
