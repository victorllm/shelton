package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"shelton/internal/localapi"
)

const (
	m4GateEnv        = "SHELTON_M4_GATE"
	m4ParallelMarker = "M4_PARALLEL"
	m4ParallelCalls  = 8
)

func requireM4Gate(t *testing.T) {
	t.Helper()
	if os.Getenv(m4GateEnv) != "1" {
		t.Skip("set " + m4GateEnv + "=1 or run make m4-gate")
	}
	if runtime.GOOS == "windows" {
		t.Skip("M4 drills use Unix sockets, signals and /proc metrics")
	}
}

// m4Provider is a scripted OpenAI-compatible endpoint with two behaviors: a
// normal text reply, and eight parallel terminal calls when the user text
// carries the M4_PARALLEL marker. It can also be switched to 503 to simulate a
// provider-wide outage.
type m4Provider struct {
	*httptest.Server

	mu       sync.Mutex
	down     bool
	requests int
}

func newM4Provider(t *testing.T) *m4Provider {
	t.Helper()
	provider := &m4Provider{}
	provider.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+e2eAPIKey {
			http.Error(w, "missing test API key", http.StatusUnauthorized)
			return
		}
		var wire struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
			Stream bool `json:"stream"`
		}
		if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
			http.Error(w, "bad request body", http.StatusBadRequest)
			return
		}
		provider.mu.Lock()
		provider.requests++
		down := provider.down
		provider.mu.Unlock()
		if down {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"error":{"message":"M4 simulated provider outage","type":"server_error"}}`)
			return
		}

		lastUser := ""
		hasToolResult := false
		for _, message := range wire.Messages {
			if message.Role == "user" {
				lastUser = message.Content
			}
			if message.Role == "tool" {
				hasToolResult = true
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(lastUser, m4ParallelMarker) && !hasToolResult {
			calls := make([]any, 0, m4ParallelCalls)
			for i := 0; i < m4ParallelCalls; i++ {
				calls = append(calls, map[string]any{
					"id":   fmt.Sprintf("call-m4-%d", i),
					"type": "function",
					"function": map[string]any{
						"name":      "terminal",
						"arguments": `{"command":"sleep 1"}`,
					},
				})
			}
			writeM4Completion(w, map[string]any{
				"role":       "assistant",
				"content":    nil,
				"tool_calls": calls,
			}, "tool_calls")
			return
		}
		writeM4Completion(w, map[string]any{
			"role":    "assistant",
			"content": "m4 reply",
		}, "stop")
	}))
	t.Cleanup(provider.Server.Close)
	return provider
}

func writeM4Completion(w http.ResponseWriter, message map[string]any, finish string) {
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id":    "chatcmpl-m4",
		"model": "test-model",
		"choices": []any{map[string]any{
			"index":         0,
			"message":       message,
			"finish_reason": finish,
		}},
		"usage": map[string]any{"prompt_tokens": 9, "completion_tokens": 3, "total_tokens": 12},
	})
}

func (p *m4Provider) setDown(down bool) {
	p.mu.Lock()
	p.down = down
	p.mu.Unlock()
}

func (p *m4Provider) requestCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.requests
}

func waitM4Idle(t *testing.T, client *localapi.Client, key string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		status, err := client.SessionStatus(ctx, key)
		cancel()
		if err == nil && status.State == "idle" && status.Messages >= 2 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("session %s did not become idle within %s", key, timeout)
}

func m4ProcessRSS(t *testing.T, process *crashProcess) (soakProcStats, bool) {
	t.Helper()
	return readSoakProcStats(process.cmd.Process.Pid)
}

// TestM4PerformanceBaseline measures cold start, idle memory, memory with 100
// resident sessions, and parallel tool execution against the design targets.
func TestM4PerformanceBaseline(t *testing.T) {
	requireM4Gate(t)
	home := t.TempDir()
	workspace := t.TempDir()
	provider := newM4Provider(t)
	writeSoakConfig(t, home, workspace, provider.URL)
	binary := buildE2EBinary(t)
	socket := filepath.Join(home, "shelton.sock")

	started := time.Now()
	process := startCrashServe(t, binary, home, socket)
	t.Cleanup(func() {
		if process.cmd.Process != nil && process.cmd.ProcessState == nil {
			_ = process.cmd.Process.Kill()
			_, _ = waitCrashProcess(t, process)
		}
	})
	client := waitForCrashHealth(t, socket)
	coldStart := time.Since(started)
	t.Logf("cold start to /healthz: %s (target < 300ms)", coldStart)
	if coldStart > 500*time.Millisecond {
		t.Errorf("cold start = %s, want < 500ms (design target 300ms)", coldStart)
	}

	time.Sleep(500 * time.Millisecond)
	baselineStats, ok := m4ProcessRSS(t, process)
	if !ok {
		t.Fatal("could not read /proc metrics")
	}
	baselineHealth := healthzOverUnix(t, socket)
	baselineGoroutines := healthGoroutines(baselineHealth)
	t.Logf("idle RSS: %s (target < 80MB), goroutines: %d", humanBytes(baselineStats.rss), baselineGoroutines)
	if baselineStats.rss >= 80<<20 {
		t.Errorf("idle RSS = %s, want < 80MB", humanBytes(baselineStats.rss))
	}

	const sessions = 100
	sessionsStarted := time.Now()
	for i := 0; i < sessions; i++ {
		key := fmt.Sprintf("cli:local:m4-%03d", i)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		_, err := client.Submit(ctx, key, fmt.Sprintf("m4 session %d", i), false)
		cancel()
		if err != nil {
			t.Fatalf("submit session %d: %v", i, err)
		}
		waitM4Idle(t, client, key, 30*time.Second)
	}
	t.Logf("%d sessions completed in %s", sessions, time.Since(sessionsStarted))

	time.Sleep(time.Second)
	sessionStats, ok := m4ProcessRSS(t, process)
	if !ok {
		t.Fatal("could not read /proc metrics after sessions")
	}
	sessionHealth := healthzOverUnix(t, socket)
	sessionGoroutines := healthGoroutines(sessionHealth)
	t.Logf("RSS with %d idle sessions: %s, goroutines: %d", sessions,
		humanBytes(sessionStats.rss), sessionGoroutines)
	if sessionStats.rss >= 80<<20 {
		t.Errorf("RSS with %d idle sessions = %s, want < 80MB", sessions,
			humanBytes(sessionStats.rss))
	}

	parallelKey := "cli:local:m4-parallel"
	subscribeCtx, stopSubscription := context.WithCancel(context.Background())
	defer stopSubscription()
	stream, err := client.Subscribe(subscribeCtx, parallelKey)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer stream.Close()
	parallelStarted := time.Now()
	submitCtx, cancelSubmit := context.WithTimeout(context.Background(), 30*time.Second)
	_, err = client.Submit(submitCtx, parallelKey, m4ParallelMarker, false)
	cancelSubmit()
	if err != nil {
		t.Fatalf("submit parallel turn: %v", err)
	}
	event, ok := waitSoakTurn(stream, 60*time.Second)
	if !ok {
		t.Fatal("parallel turn produced no finish event")
	}
	elapsed := time.Since(parallelStarted)
	if event.Status != "completed" {
		t.Fatalf("parallel turn status = %q, error = %v", event.Status, event.Error)
	}
	t.Logf("%d parallel terminal calls completed in %s (serial baseline ~%ds)",
		m4ParallelCalls, elapsed, m4ParallelCalls)
	if elapsed > 4*time.Second {
		t.Errorf("parallel tool turn took %s, want < 4s", elapsed)
	}

	time.Sleep(500 * time.Millisecond)
	finalStats, ok := m4ProcessRSS(t, process)
	if !ok {
		t.Fatal("could not read /proc metrics after parallel turn")
	}
	finalHealth := healthzOverUnix(t, socket)
	t.Logf("final RSS: %s, goroutines: %d, provider requests: %d",
		humanBytes(finalStats.rss), healthGoroutines(finalHealth), provider.requestCount())
	if finalStats.rss > baselineStats.rss+(64<<20) {
		t.Errorf("RSS grew from %s to %s, want < 64MB growth",
			humanBytes(baselineStats.rss), humanBytes(finalStats.rss))
	}
	if finalHealth.Status == localapi.HealthError {
		t.Errorf("health after workload = %q", finalHealth.Status)
	}
}

// TestM4ProviderOutageRecovery drives a full provider outage, checks the turn
// fails without taking the runtime down, then confirms recovery.
func TestM4ProviderOutageRecovery(t *testing.T) {
	requireM4Gate(t)
	home := t.TempDir()
	workspace := t.TempDir()
	provider := newM4Provider(t)
	writeSoakConfig(t, home, workspace, provider.URL)
	binary := buildE2EBinary(t)
	socket := filepath.Join(home, "shelton.sock")
	process := startCrashServe(t, binary, home, socket)
	t.Cleanup(func() {
		if process.cmd.Process != nil && process.cmd.ProcessState == nil {
			_ = process.cmd.Process.Kill()
			_, _ = waitCrashProcess(t, process)
		}
	})
	client := waitForCrashHealth(t, socket)

	key := "cli:local:m4-outage"
	subscribeCtx, stopSubscription := context.WithCancel(context.Background())
	defer stopSubscription()
	stream, err := client.Subscribe(subscribeCtx, key)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer stream.Close()

	provider.setDown(true)
	submitCtx, cancelSubmit := context.WithTimeout(context.Background(), 30*time.Second)
	_, err = client.Submit(submitCtx, key, "provider outage turn", false)
	cancelSubmit()
	if err != nil {
		t.Fatalf("submit during outage: %v", err)
	}
	failed, ok := waitSoakTurn(stream, 60*time.Second)
	if !ok {
		t.Fatal("outage turn produced no finish event")
	}
	if failed.Status == "completed" || failed.Error == nil {
		t.Fatalf("outage turn status = %q error = %v, want a provider error", failed.Status, failed.Error)
	}
	t.Logf("outage turn failed as expected: %s", failed.Error.Message)

	health := healthzOverUnix(t, socket)
	if health.Status == localapi.HealthError {
		t.Fatalf("health during provider outage = %q", health.Status)
	}

	provider.setDown(false)
	submitCtx, cancelSubmit = context.WithTimeout(context.Background(), 30*time.Second)
	_, err = client.Submit(submitCtx, key, "recovery turn", false)
	cancelSubmit()
	if err != nil {
		t.Fatalf("submit after recovery: %v", err)
	}
	completed, ok := waitSoakTurn(stream, 60*time.Second)
	if !ok {
		t.Fatal("recovery turn produced no finish event")
	}
	if completed.Status != "completed" {
		t.Fatalf("recovery turn status = %q, error = %v", completed.Status, completed.Error)
	}
}

// TestM4WebhookCallbackOutage checks that an unreachable gateway callback does
// not take serve down and that delivery resumes once the endpoint returns.
func TestM4WebhookCallbackOutage(t *testing.T) {
	requireM4Gate(t)
	home := t.TempDir()
	workspace := t.TempDir()
	provider := newM4Provider(t)
	webhookAddr := freeLoopbackAddr(t)
	callbackAddr := freeLoopbackAddr(t)
	writeM2DemoConfig(t, home, workspace, provider.URL, webhookAddr,
		"http://"+callbackAddr+"/callback")
	binary := buildE2EBinary(t)
	socket := filepath.Join(home, "shelton.sock")
	process := startCrashServe(t, binary, home, socket)
	t.Cleanup(func() {
		if process.cmd.Process != nil && process.cmd.ProcessState == nil {
			_ = process.cmd.Process.Kill()
			_, _ = waitCrashProcess(t, process)
		}
	})
	waitForCrashHealth(t, socket)
	waitTCP(t, webhookAddr, 15*time.Second)

	postWebhook := func(messageID, text string) int {
		t.Helper()
		body := fmt.Sprintf(`{"message_id":%q,"text":%q}`, messageID, text)
		timestamp := strconv.FormatInt(time.Now().Unix(), 10)
		signature := signM2Request(m2DemoSecret, timestamp, "/hooks/mvp", []byte(body))
		request, err := http.NewRequest(http.MethodPost, "http://"+webhookAddr+"/hooks/mvp",
			strings.NewReader(body))
		if err != nil {
			t.Fatalf("build webhook request: %v", err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Shelton-Timestamp", timestamp)
		request.Header.Set("X-Shelton-Signature", "sha256="+signature)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("post webhook: %v", err)
		}
		defer func() { _ = response.Body.Close() }()
		_, _ = io.Copy(io.Discard, response.Body)
		return response.StatusCode
	}

	if status := postWebhook("m4-outage-1", "callback is down"); status != http.StatusAccepted {
		t.Fatalf("webhook during callback outage status = %d, want 202", status)
	}
	time.Sleep(1500 * time.Millisecond)
	if health := healthzOverUnix(t, socket); health.Status == localapi.HealthError {
		t.Fatalf("health during callback outage = %q", health.Status)
	}
	if err := process.cmd.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("serve exited during callback outage: %v", err)
	}

	callbacks := make(chan bool, 4)
	listener, err := net.Listen("tcp", callbackAddr)
	if err != nil {
		t.Fatalf("listen callback: %v", err)
	}
	callbackServer := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, readErr := io.ReadAll(r.Body)
		if readErr != nil {
			http.Error(w, "read body", http.StatusBadRequest)
			return
		}
		ok := verifyM2Signature(m2DemoSecret, r.Header.Get("X-Shelton-Timestamp"),
			r.URL.RequestURI(), body, r.Header.Get("X-Shelton-Signature"))
		callbacks <- ok
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"message_id":"m4-callback-ok"}`)
	})}
	go func() { _ = callbackServer.Serve(listener) }()
	t.Cleanup(func() { _ = callbackServer.Close() })

	if status := postWebhook("m4-outage-2", "callback is back"); status != http.StatusAccepted {
		t.Fatalf("webhook after callback recovery status = %d, want 202", status)
	}
	select {
	case signatureOK := <-callbacks:
		if !signatureOK {
			t.Error("recovered callback signature did not verify")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("callback was not delivered after the endpoint recovered")
	}
}

// TestM4DatabaseCorruptionRestore corrupts the database, verifies doctor and
// serve fail closed, then restores a backup and confirms normal operation.
func TestM4DatabaseCorruptionRestore(t *testing.T) {
	requireM4Gate(t)
	home := t.TempDir()
	workspace := t.TempDir()
	provider := newM4Provider(t)
	writeSoakConfig(t, home, workspace, provider.URL)
	binary := buildE2EBinary(t)

	if run := runE2EBinary(t, binary, home, "seed turn\n", "chat", "-q"); run.code != 0 {
		t.Fatalf("seed chat failed (%d):\n%s", run.code, run.stderr)
	}
	backupPath := filepath.Join(t.TempDir(), "m4-backup.tar.gz")
	if run := runE2EBinary(t, binary, home, "", "backup", "--out", backupPath); run.code != 0 {
		t.Fatalf("backup failed (%d):\n%s", run.code, run.stderr)
	}

	dbPath := filepath.Join(home, "state.db")
	if err := os.WriteFile(dbPath, []byte("m4 deliberately corrupt database"), 0o600); err != nil {
		t.Fatalf("corrupt database: %v", err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		_ = os.Remove(dbPath + suffix)
	}

	if run := runE2EBinary(t, binary, home, "", "doctor"); run.code != 1 {
		t.Fatalf("doctor on corrupt database = %d, want 1\nstdout:\n%s\nstderr:\n%s",
			run.code, run.stdout, run.stderr)
	}
	if run := runE2EBinary(t, binary, home, "", "serve", "--socket",
		filepath.Join(home, "corrupt.sock")); run.code == 0 {
		t.Fatal("serve started with a corrupt database")
	}

	if run := runE2EBinary(t, binary, home, "", "restore", "--from", backupPath, "--yes"); run.code != 0 {
		t.Fatalf("restore failed (%d):\nstdout:\n%s\nstderr:\n%s", run.code, run.stdout, run.stderr)
	}
	if run := runE2EBinary(t, binary, home, "", "doctor"); run.code != 0 {
		t.Fatalf("doctor after restore = %d, want 0\nstdout:\n%s\nstderr:\n%s",
			run.code, run.stdout, run.stderr)
	}
	if run := runE2EBinary(t, binary, home, "post-restore turn\n", "chat", "-q"); run.code != 0 {
		t.Fatalf("chat after restore failed (%d):\n%s", run.code, run.stderr)
	}
}
