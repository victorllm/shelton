package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"shelton/internal/localapi"
	"shelton/internal/session"
)

// blockingProvider accepts one model request and holds it open until the test
// releases it or the client disconnects. That gives the crash test a reliable
// point at which the turn marker and the user message are already persisted.
type blockingProvider struct {
	*httptest.Server
	started     chan struct{}
	release     chan struct{}
	startedOnce sync.Once
	releaseOnce sync.Once
}

func newBlockingProvider(t *testing.T) *blockingProvider {
	t.Helper()
	provider := &blockingProvider{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	provider.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+e2eAPIKey {
			http.Error(w, "missing test API key", http.StatusUnauthorized)
			return
		}
		var wire struct {
			Stream bool `json:"stream"`
		}
		if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
			http.Error(w, "bad request body", http.StatusBadRequest)
			return
		}
		provider.startedOnce.Do(func() { close(provider.started) })
		select {
		case <-r.Context().Done():
			return
		case <-provider.release:
		}
		if wire.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"late reply\"}}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"chatcmpl-crash","model":"test-model","choices":[{"index":0,"message":{"role":"assistant","content":"late reply"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	t.Cleanup(func() {
		provider.unblock()
		provider.Server.Close()
	})
	return provider
}

func (p *blockingProvider) unblock() {
	p.releaseOnce.Do(func() { close(p.release) })
}

type crashProcess struct {
	cmd    *exec.Cmd
	stderr *bytes.Buffer
}

func startCrashServe(t *testing.T, binary, home, socket string) *crashProcess {
	t.Helper()
	cmd := exec.Command(binary, "serve", "--socket", socket)
	cmd.Env = e2eHomeEnv(t, home)
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	cmd.Stdout = stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start serve: %v", err)
	}
	return &crashProcess{cmd: cmd, stderr: stderr}
}

func waitForCrashHealth(t *testing.T, socket string) *localapi.Client {
	t.Helper()
	client, err := localapi.NewUnixClient(socket)
	if err != nil {
		t.Fatalf("new local API client: %v", err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_, err := client.Health(ctx)
		cancel()
		if err == nil {
			return client
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("serve did not become healthy on %s", socket)
	return nil
}

func waitCrashProcess(t *testing.T, process *crashProcess) (int, error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- process.cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			return 0, nil
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode(), err
		}
		return -1, err
	case <-time.After(15 * time.Second):
		_ = process.cmd.Process.Kill()
		t.Fatal("serve process did not exit")
		return 0, nil
	}
}

func TestServeCrashRecoveryAfterKill9(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix socket and SIGKILL crash recovery are exercised on Unix")
	}
	home := t.TempDir()
	socketDir, err := os.MkdirTemp("", "shelton-crash-")
	if err != nil {
		t.Fatalf("create socket dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	socket := filepath.Join(socketDir, "api.sock")

	provider := newBlockingProvider(t)
	config := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: %q
    api_key_env: E2E_API_KEY
logging:
  level: info
  format: text
  file: '${SHELTON_HOME}/logs/shelton.log'
`, provider.URL)
	writeE2EFile(t, filepath.Join(home, "config.yaml"), config, 0o600)
	writeE2EFile(t, filepath.Join(home, ".env"), "E2E_API_KEY="+e2eAPIKey+"\n", 0o600)

	key, err := session.LocalCLIKey("")
	if err != nil {
		t.Fatalf("build session key: %v", err)
	}

	binary := buildE2EBinary(t)
	first := startCrashServe(t, binary, home, socket)
	client := waitForCrashHealth(t, socket)

	// A second runtime for the same profile must fail while the first holds
	// the lock, and the error must point at attach.
	conflictCtx, cancelConflict := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelConflict()
	conflict := exec.CommandContext(conflictCtx, binary, "serve", "--socket", socket)
	conflict.Env = e2eHomeEnv(t, home)
	var conflictErr bytes.Buffer
	conflict.Stderr = &conflictErr
	conflict.Stdout = &conflictErr
	conflictErrRun := conflict.Run()
	if conflictErrRun == nil {
		t.Fatal("second serve unexpectedly succeeded while the profile lock was held")
	}
	if !strings.Contains(conflictErr.String(), "already served") ||
		!strings.Contains(conflictErr.String(), "shelton attach") {
		t.Fatalf("lock conflict stderr = %q", conflictErr.String())
	}

	submitCtx, cancelSubmit := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelSubmit()
	submitted, err := client.Submit(submitCtx, key, "crash turn", false)
	if err != nil {
		t.Fatalf("Submit() error = %v", err)
	}
	if submitted.SessionID == "" {
		t.Fatal("Submit() returned an empty session id")
	}
	select {
	case <-provider.started:
	case <-time.After(15 * time.Second):
		_ = first.cmd.Process.Kill()
		_, _ = waitCrashProcess(t, first)
		t.Fatalf("model request did not start; serve stderr: %s", first.stderr.String())
	}

	if err := first.cmd.Process.Kill(); err != nil {
		t.Fatalf("kill serve: %v", err)
	}
	if code, waitErr := waitCrashProcess(t, first); waitErr == nil || code == 0 {
		t.Fatalf("killed serve exited cleanly (code %d), want a crash", code)
	}
	provider.unblock()

	walPath := filepath.Join(home, "state.db-wal")
	if info, err := os.Stat(walPath); err != nil || info.Size() == 0 {
		t.Fatalf("WAL after SIGKILL = %v (err %v), want a non-empty file", info, err)
	}

	// Restart on the same socket. The stale socket and the profile lock from
	// the crashed process must not block recovery.
	second := startCrashServe(t, binary, home, socket)
	defer func() {
		if second.cmd.ProcessState == nil {
			_ = second.cmd.Process.Kill()
			_, _ = waitCrashProcess(t, second)
		}
	}()
	client = waitForCrashHealth(t, socket)

	statusCtx, cancelStatus := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelStatus()
	status, err := client.SessionStatus(statusCtx, key)
	if err != nil {
		t.Fatalf("SessionStatus() after restart error = %v", err)
	}
	if status.SessionID != submitted.SessionID {
		t.Errorf("session after recovery = %q, want %q", status.SessionID, submitted.SessionID)
	}
	if status.Status != "active" {
		t.Errorf("recovered session status = %q, want active", status.Status)
	}

	messagesCtx, cancelMessages := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelMessages()
	history, err := client.Messages(messagesCtx, key, 20)
	if err != nil {
		t.Fatalf("Messages() after restart error = %v", err)
	}
	found := false
	for _, message := range history.Messages {
		if message.Role == "user" && message.Text == "crash turn" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("history after restart = %#v, want the pre-crash user message", history.Messages)
	}

	if err := second.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal serve: %v", err)
	}
	if code, waitErr := waitCrashProcess(t, second); waitErr != nil || code != 0 {
		t.Fatalf("graceful serve exit = code %d err %v, want 0; stderr: %s",
			code, waitErr, second.stderr.String())
	}
	if info, err := os.Stat(walPath); err == nil && info.Size() != 0 {
		t.Errorf("WAL after graceful stop = %d bytes, want 0", info.Size())
	} else if err != nil && !os.IsNotExist(err) {
		t.Errorf("stat WAL after graceful stop: %v", err)
	}
	if _, err := os.Stat(socket); !os.IsNotExist(err) {
		t.Errorf("socket still present after graceful stop: %v", err)
	}
}
