package main

// M10 gate demo: the real binary exercises model metadata overrides and
// provider retries through a scripted OpenAI-compatible endpoint.
//
//	Metadata   model.metadata overrides context/output and doctor reports it.
//	Retry      one 500 before any visible output is retried on the same target.
//	Zero DB    schema remains v5; a v1.5.0 binary opens the profile after the
//	           new configuration keys are removed.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"shelton/internal/app"
	"shelton/internal/model"
)

const m10Reply = "m10-retry-ok"

type m10Provider struct {
	*httptest.Server

	mu        sync.Mutex
	calls     int
	failFirst bool
}

func newM10Provider(t *testing.T, failFirst bool) *m10Provider {
	t.Helper()
	provider := &m10Provider{failFirst: failFirst}
	provider.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		thinkingOnly := bytes.Contains(body, []byte("Reply with the single word"))
		provider.mu.Lock()
		provider.calls++
		call := provider.calls
		fail := provider.failFirst && call == 1
		provider.mu.Unlock()
		if fail {
			http.Error(w, "temporary provider failure", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if thinkingOnly {
			fmt.Fprintf(w, `{
				"id": "chatcmpl-m10-%d",
				"model": "test-model",
				"choices": [{"index": 0, "message": {"role": "assistant", "content": "", "reasoning_content": "thinking"}, "finish_reason": "stop"}],
				"usage": {"prompt_tokens": 10, "completion_tokens": 3, "total_tokens": 13}
			}`, call)
			return
		}
		fmt.Fprintf(w, `{
			"id": "chatcmpl-m10-%d",
			"model": "test-model",
			"choices": [{"index": 0, "message": {"role": "assistant", "content": %q}, "finish_reason": "stop"}],
			"usage": {"prompt_tokens": 10, "completion_tokens": 3, "total_tokens": 13}
		}`, call, m10Reply)
	}))
	t.Cleanup(provider.Server.Close)
	return provider
}

func (p *m10Provider) Calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func m10WriteConfig(t *testing.T, home, providerURL string) {
	t.Helper()
	config := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
  metadata:
    local/test-model:
      context_window: 200000
      max_output_tokens: 64000
  pricing:
    local/test-model:
      input_per_million: 1
      output_per_million: 2
providers:
  local:
    type: openai_chat
    base_url: %q
    timeout_seconds: 5
    stream_idle_timeout_seconds: 5
    retry:
      max_attempts: 2
      initial_backoff_ms: 1
      max_backoff_ms: 2
logging:
  level: warn
  format: text
  file: '${SHELTON_HOME}/logs/shelton.log'
`, providerURL)
	writeE2EFile(t, filepath.Join(home, "config.yaml"), config, 0o600)
}

func m10WriteV15Config(t *testing.T, home, providerURL string) string {
	t.Helper()
	path := filepath.Join(home, "config-v15.yaml")
	config := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: %q
logging:
  level: warn
  format: text
  file: '${SHELTON_HOME}/logs/shelton.log'
`, providerURL)
	writeE2EFile(t, path, config, 0o600)
	return path
}

func TestM10GateDemo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("M10 gate demo uses loopback listeners and Unix process assumptions")
	}
	if testing.Short() {
		t.Skip("M10 gate demo builds and runs the real binary")
	}
	home := t.TempDir()
	provider := newM10Provider(t, true)
	m10WriteConfig(t, home, provider.URL)

	binary := buildE2EBinary(t)
	run := runE2EBinary(t, binary, home, "hello\n", "chat", "-q", "--home", home)
	if run.code != 0 {
		t.Fatalf("chat exit = %d\nstdout:\n%s\nstderr:\n%s", run.code, run.stdout, run.stderr)
	}
	if !strings.Contains(run.stdout, m10Reply) {
		t.Fatalf("stdout does not contain %q:\n%s", m10Reply, run.stdout)
	}
	if calls := provider.Calls(); calls != 2 {
		t.Fatalf("provider calls = %d, want 2 (one 500 then retry)", calls)
	}

	doctor := runE2EBinary(t, binary, home, "", "doctor", "--home", home, "--json")
	if doctor.code != 0 {
		t.Fatalf("doctor exit = %d\nstdout:\n%s\nstderr:\n%s", doctor.code, doctor.stdout, doctor.stderr)
	}
	var report app.DoctorReport
	if err := json.Unmarshal([]byte(doctor.stdout), &report); err != nil {
		t.Fatalf("decode doctor: %v\n%s", err, doctor.stdout)
	}
	if report.HasErrors() {
		t.Fatalf("doctor errors: %+v", report.Checks)
	}
	modelCheck := ""
	for _, check := range report.Checks {
		if check.Name == "model" {
			modelCheck = check.Status + ": " + check.Detail
			if check.Status != app.DoctorOK {
				t.Fatalf("model check = %+v", check)
			}
		}
	}
	for _, want := range []string{"source=config", "context=200000", "output=64000"} {
		if !strings.Contains(modelCheck, want) {
			t.Fatalf("model check = %q, want %q", modelCheck, want)
		}
	}

	connectivity := runE2EBinary(t, binary, home, "", "doctor", "--home", home, "--connectivity", "--json")
	if connectivity.code != 0 {
		t.Fatalf("doctor --connectivity exit = %d\nstdout:\n%s\nstderr:\n%s",
			connectivity.code, connectivity.stdout, connectivity.stderr)
	}
	var liveReport app.DoctorReport
	if err := json.Unmarshal([]byte(connectivity.stdout), &liveReport); err != nil {
		t.Fatalf("decode connectivity doctor: %v\n%s", err, connectivity.stdout)
	}
	var providerCheck *app.DoctorCheck
	for index := range liveReport.Checks {
		if liveReport.Checks[index].Name == "provider" {
			providerCheck = &liveReport.Checks[index]
		}
	}
	if providerCheck == nil || providerCheck.Status != app.DoctorOK {
		t.Fatalf("thinking-only provider probe = %+v", providerCheck)
	}

	list := runE2EBinary(t, binary, home, "", "session", "list", "--home", home, "--json")
	if list.code != 0 {
		t.Fatalf("session list exit = %d\nstdout:\n%s\nstderr:\n%s", list.code, list.stdout, list.stderr)
	}
	var sessions model.SessionListResult
	if err := json.Unmarshal([]byte(list.stdout), &sessions); err != nil {
		t.Fatalf("decode session list: %v\n%s", err, list.stdout)
	}
	if len(sessions.Sessions) == 0 {
		t.Fatalf("session list is empty: %s", list.stdout)
	}
	shown := runE2EBinary(t, binary, home, "", "session", "show", sessions.Sessions[0].ID, "--home", home, "--json")
	if shown.code != 0 {
		t.Fatalf("session show exit = %d\nstdout:\n%s\nstderr:\n%s", shown.code, shown.stdout, shown.stderr)
	}
	var detail model.SessionDetail
	if err := json.Unmarshal([]byte(shown.stdout), &detail); err != nil {
		t.Fatalf("decode session show: %v\n%s", err, shown.stdout)
	}
	if detail.Context == nil || detail.Context.ContextWindow != 200000 ||
		detail.Context.EstimatedTokens <= 0 {
		t.Fatalf("session context = %+v", detail.Context)
	}
}

func TestM10VersionInterop(t *testing.T) {
	skipInteropForSchema(t)
	v15 := strings.TrimSpace(os.Getenv("SHELTON_M10_V15_BIN"))
	if v15 == "" {
		t.Skip("SHELTON_M10_V15_BIN not set")
	}
	home := t.TempDir()
	provider := newM10Provider(t, false)
	m10WriteConfig(t, home, provider.URL)
	v15Config := m10WriteV15Config(t, home, provider.URL)

	current := buildE2EBinary(t)
	run := runE2EBinary(t, current, home, "interop marker m10 117\n", "chat", "-q", "--home", home)
	if run.code != 0 {
		t.Fatalf("current chat exit = %d\nstdout:\n%s\nstderr:\n%s", run.code, run.stdout, run.stderr)
	}

	doctor := runE2EBinary(t, v15, home, "", "doctor", "--home", home, "--config", v15Config, "--json")
	if doctor.code != 0 {
		t.Fatalf("v1.5 doctor exit = %d\nstdout:\n%s\nstderr:\n%s", doctor.code, doctor.stdout, doctor.stderr)
	}
	var report app.DoctorReport
	if err := json.Unmarshal([]byte(doctor.stdout), &report); err != nil {
		t.Fatalf("decode v1.5 doctor: %v\n%s", err, doctor.stdout)
	}
	if report.HasErrors() {
		t.Fatalf("v1.5 doctor errors: %+v", report.Checks)
	}

	search := runE2EBinary(t, v15, home, "", "session", "search", "interop marker m10 117",
		"--home", home, "--config", v15Config, "--json")
	if search.code != 0 {
		t.Fatalf("v1.5 search exit = %d\nstdout:\n%s\nstderr:\n%s", search.code, search.stdout, search.stderr)
	}
	var result model.SessionSearchResult
	if err := json.Unmarshal([]byte(search.stdout), &result); err != nil {
		t.Fatalf("decode v1.5 search: %v\n%s", err, search.stdout)
	}
	if len(result.Hits) == 0 {
		t.Fatalf("v1.5 could not read the v1.6 message: %+v", result.Hits)
	}

	archive := filepath.Join(t.TempDir(), "v15-backup.tar.gz")
	backup := runE2EBinary(t, v15, home, "", "backup", "--home", home, "--config", v15Config,
		"--out", archive, "--json")
	if backup.code != 0 {
		t.Fatalf("v1.5 backup exit = %d\nstdout:\n%s\nstderr:\n%s", backup.code, backup.stdout, backup.stderr)
	}
	restore := runE2EBinary(t, current, home, "", "restore", "--from", archive, "--yes",
		"--home", home, "--json")
	if restore.code != 0 {
		t.Fatalf("v1.6 restore exit = %d\nstdout:\n%s\nstderr:\n%s", restore.code, restore.stdout, restore.stderr)
	}
}
