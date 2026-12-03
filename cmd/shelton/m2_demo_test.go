package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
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
	"testing"
	"time"

	"shelton/internal/app"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/store/sqlite"
)

const m2DemoSecret = "m2-demo-webhook-secret-0123456789"

type m2WireMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type m2Callback struct {
	ChatID    string `json:"chat_id"`
	Text      string `json:"text"`
	ReplyTo   string `json:"reply_to"`
	Signature bool
}

// TestM2MVPDemo drives the real binary through the M2 acceptance path without
// external services: serve + local API + tools + cron + webhook gateway, then
// offline usage, audit and doctor verification.
func TestM2MVPDemo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("MVP demo uses a Unix socket and signals")
	}
	if testing.Short() {
		t.Skip("MVP demo builds and runs the real binary")
	}
	home := t.TempDir()
	workspace := t.TempDir()

	webhookAddr := freeLoopbackAddr(t)
	callbacks := make(chan m2Callback, 4)
	callbackServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read body", http.StatusBadRequest)
			return
		}
		signatureOK := verifyM2Signature(m2DemoSecret, r.Header.Get("X-Shelton-Timestamp"),
			r.URL.RequestURI(), body, r.Header.Get("X-Shelton-Signature"))
		var payload struct {
			ChatID  string `json:"chat_id"`
			Text    string `json:"text"`
			ReplyTo string `json:"reply_to"`
		}
		_ = json.Unmarshal(body, &payload)
		callbacks <- m2Callback{ChatID: payload.ChatID, Text: payload.Text,
			ReplyTo: payload.ReplyTo, Signature: signatureOK}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"message_id":"callback-ok"}`)
	}))
	t.Cleanup(callbackServer.Close)

	provider := newM2DemoProvider(t)
	writeM2DemoConfig(t, home, workspace, provider.URL, webhookAddr, callbackServer.URL+"/callback")

	binary := buildE2EBinary(t)
	socket := filepath.Join(home, "shelton.sock")
	process := startCrashServe(t, binary, home, socket)
	client := waitForCrashHealth(t, socket)
	defer func() {
		if process.cmd.ProcessState == nil {
			_ = process.cmd.Process.Kill()
			_, _ = waitCrashProcess(t, process)
		}
	}()

	waitTCP(t, webhookAddr, 15*time.Second)
	if report := healthzOverUnix(t, socket); report.Status != localapi.HealthOK {
		t.Fatalf("/healthz = %+v, want ok", report)
	} else if !hasHealthCheck(report, "gateway", localapi.HealthOK) {
		t.Errorf("/healthz checks = %+v, want a running gateway", report.Checks)
	}

	// 1. Local API conversation with a real tool call.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	stream, err := client.Subscribe(ctx, "cli:local:mvp")
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer stream.Close()
	if _, err := client.Submit(ctx, "cli:local:mvp", "write the MVP note", false); err != nil {
		t.Fatalf("Submit() error = %v", err)
	}
	event, ok := waitSoakTurn(stream, 20*time.Second)
	if !ok || event.Status != "completed" {
		t.Fatalf("tool turn = %+v (ok=%v), want completed", event, ok)
	}
	note, err := os.ReadFile(filepath.Join(workspace, "mvp-note.txt"))
	if err != nil {
		t.Fatalf("read tool output: %v", err)
	}
	if string(note) != "shelton mvp demo\n" {
		t.Errorf("mvp-note.txt = %q", note)
	}
	page, err := client.Messages(ctx, "cli:local:mvp", 20)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if got := lastM2Assistant(page); !strings.Contains(got, "MVP note written") {
		t.Errorf("assistant reply = %q", got)
	}

	// 2. Schedule a one-shot cron job through the agent and let the resident
	// scheduler execute it.
	if _, err := client.Submit(ctx, "cli:local:mvp", "schedule the demo cron", false); err != nil {
		t.Fatalf("Submit() error = %v", err)
	}
	event, ok = waitSoakTurn(stream, 20*time.Second)
	if !ok || event.Status != "completed" {
		t.Fatalf("cron scheduling turn = %+v (ok=%v), want completed", event, ok)
	}
	waitM2CronRun(t, home, "mvp-cron", 30*time.Second)

	// 3. Webhook gateway: signed inbound request, signed callback reply.
	body := `{"message_id":"evt-mvp-1","text":"hello from webhook"}`
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	signature := signM2Request(m2DemoSecret, timestamp, "/hooks/mvp", []byte(body))
	request, err := http.NewRequest(http.MethodPost, "http://"+webhookAddr+"/hooks/mvp", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build webhook request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Shelton-Timestamp", timestamp)
	request.Header.Set("X-Shelton-Signature", "sha256="+signature)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("webhook request: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("webhook status = %d, want 202", response.StatusCode)
	}
	select {
	case callback := <-callbacks:
		if !callback.Signature {
			t.Error("webhook callback signature did not verify")
		}
		if !strings.Contains(callback.Text, "webhook reply") || callback.ChatID != "mvp" {
			t.Errorf("callback = %+v", callback)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("webhook callback was not delivered")
	}

	if report := healthzOverUnix(t, socket); report.Status != localapi.HealthOK {
		t.Fatalf("/healthz after traffic = %+v, want ok", report)
	}

	// 4. Graceful shutdown, then offline verification.
	if err := process.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("interrupt serve: %v", err)
	}
	if code, waitErr := waitCrashProcess(t, process); code != 0 {
		t.Fatalf("serve exit code = %d (%v), want 0; stderr:\n%s", code, waitErr, process.stderr.String())
	}

	usageRun := runE2EBinary(t, binary, home, "", "usage", "--json")
	if usageRun.code != 0 {
		t.Fatalf("usage --json failed (%d):\n%s", usageRun.code, usageRun.stderr)
	}
	var usage model.UsageSummary
	if err := json.Unmarshal([]byte(usageRun.stdout), &usage); err != nil {
		t.Fatalf("decode usage: %v\n%s", err, usageRun.stdout)
	}
	if usage.Calls < 5 || usage.Usage.InputTokens == 0 || usage.Usage.OutputTokens == 0 {
		t.Errorf("usage summary = %+v, want tool/webhook/cron calls with tokens", usage)
	}

	cronRun := runE2EBinary(t, binary, home, "", "cron", "runs", "mvp-cron", "--limit", "10")
	if cronRun.code != 0 || !strings.Contains(cronRun.stdout, "success") ||
		!strings.Contains(cronRun.stdout, "cron ok") {
		t.Errorf("cron runs output = %q (code %d, stderr %s)", cronRun.stdout, cronRun.code, cronRun.stderr)
	}

	doctorRun := runE2EBinary(t, binary, home, "", "doctor", "--json")
	if doctorRun.code != 0 {
		t.Fatalf("doctor --json failed (%d):\n%s\n%s", doctorRun.code, doctorRun.stdout, doctorRun.stderr)
	}
	var report app.DoctorReport
	if err := json.Unmarshal([]byte(doctorRun.stdout), &report); err != nil {
		t.Fatalf("decode doctor: %v\n%s", err, doctorRun.stdout)
	}
	if report.HasErrors() {
		t.Errorf("doctor found errors after the demo: %+v", report.Checks)
	}

	assertM2Audit(t, home)
}

func freeLoopbackAddr(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	return addr
}

func waitTCP(t *testing.T, addr string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("tcp endpoint %s did not become reachable", addr)
}

func healthzOverUnix(t *testing.T, socket string) localapi.HealthReport {
	t.Helper()
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", socket)
		},
	}
	client := &http.Client{Transport: transport}
	response, err := client.Get("http://unix/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("/healthz status = %d, want 200", response.StatusCode)
	}
	var report localapi.HealthReport
	if err := json.NewDecoder(response.Body).Decode(&report); err != nil {
		t.Fatalf("decode /healthz: %v", err)
	}
	return report
}

func hasHealthCheck(report localapi.HealthReport, name, status string) bool {
	for _, check := range report.Checks {
		if check.Name == name {
			return check.Status == status
		}
	}
	return false
}

func lastM2Assistant(page localapi.Messages) string {
	for i := len(page.Messages) - 1; i >= 0; i-- {
		if page.Messages[i].Role == "assistant" {
			return page.Messages[i].Text
		}
	}
	return ""
}

// newM2DemoProvider scripts the model responses used by the demo. The same
// process serves the parent session, the cron run and the webhook session.
func newM2DemoProvider(t *testing.T) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read body", http.StatusBadRequest)
			return
		}
		var wire struct {
			Messages []m2WireMessage `json:"messages"`
		}
		if err := json.Unmarshal(body, &wire); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		lastRole := ""
		if len(wire.Messages) > 0 {
			lastRole = wire.Messages[len(wire.Messages)-1].Role
		}
		userText := lastUserText(wire.Messages)
		mu.Lock()
		requests = append(requests, userText)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(userText, "write the MVP note") && lastRole == "tool":
			_, _ = io.WriteString(w, m2CompletionJSON(t, "MVP note written to mvp-note.txt"))
		case strings.Contains(userText, "write the MVP note"):
			_, _ = io.WriteString(w, m2ToolCallJSON(t, "call-write", "write_file", map[string]any{
				"path":    "mvp-note.txt",
				"content": "shelton mvp demo\n",
			}))
		case strings.Contains(userText, "schedule the demo cron") && lastRole == "tool":
			_, _ = io.WriteString(w, m2CompletionJSON(t, "cron scheduled"))
		case strings.Contains(userText, "schedule the demo cron"):
			_, _ = io.WriteString(w, m2ToolCallJSON(t, "call-cron", "cronjob", map[string]any{
				"action":        "create",
				"name":          "mvp-cron",
				"schedule_kind": "at",
				"schedule_expr": time.Now().Add(3 * time.Second).UTC().Format(time.RFC3339),
				"prompt":        "cron check",
			}))
		case strings.Contains(userText, "hello from webhook"):
			_, _ = io.WriteString(w, m2CompletionJSON(t, "webhook reply"))
		case strings.Contains(userText, "cron check"):
			_, _ = io.WriteString(w, m2CompletionJSON(t, "cron ok"))
		default:
			_, _ = io.WriteString(w, m2CompletionJSON(t, "ok"))
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func lastUserText(messages []m2WireMessage) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" {
			return messages[i].Content
		}
	}
	return ""
}

func m2CompletionJSON(t *testing.T, content string) string {
	t.Helper()
	response, err := json.Marshal(map[string]any{
		"choices": []any{map[string]any{
			"index":         0,
			"message":       map[string]any{"role": "assistant", "content": content},
			"finish_reason": "stop",
		}},
		"usage": map[string]any{"prompt_tokens": 9, "completion_tokens": 3, "total_tokens": 12},
	})
	if err != nil {
		t.Fatalf("marshal completion: %v", err)
	}
	return string(response)
}

func m2ToolCallJSON(t *testing.T, id, name string, args map[string]any) string {
	t.Helper()
	arguments, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal tool arguments: %v", err)
	}
	response, err := json.Marshal(map[string]any{
		"choices": []any{map[string]any{
			"index": 0,
			"message": map[string]any{
				"role": "assistant",
				"tool_calls": []any{map[string]any{
					"id":   id,
					"type": "function",
					"function": map[string]any{
						"name":      name,
						"arguments": string(arguments),
					},
				}},
			},
			"finish_reason": "tool_calls",
		}},
		"usage": map[string]any{"prompt_tokens": 12, "completion_tokens": 5, "total_tokens": 17},
	})
	if err != nil {
		t.Fatalf("marshal tool call: %v", err)
	}
	return string(response)
}

func writeM2DemoConfig(t *testing.T, home, workspace, baseURL, webhookAddr, callbackURL string) {
	t.Helper()
	content := fmt.Sprintf(`config_version: 1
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
  level: info
  format: text
  file: '${SHELTON_HOME}/logs/shelton.log'
  audit_file: '${SHELTON_HOME}/logs/audit.jsonl'
gateway:
  enabled: true
  webhook:
    enabled: true
    listen: %q
    shared_secret_env: WEBHOOK_SECRET
    routes:
      - path: /hooks/mvp
        chat_id: mvp
        chat_type: private
        callback_url: %q
`, baseURL, workspace, webhookAddr, callbackURL)
	writeE2EFile(t, filepath.Join(home, "config.yaml"), content, 0o600)
	writeE2EFile(t, filepath.Join(home, ".env"),
		"E2E_API_KEY="+e2eAPIKey+"\nWEBHOOK_SECRET="+m2DemoSecret+"\n", 0o600)
}

func waitM2CronRun(t *testing.T, home, name string, timeout time.Duration) {
	t.Helper()
	store, err := sqlite.OpenReadOnly(context.Background(), filepath.Join(home, "state.db"))
	if err != nil {
		t.Fatalf("open read-only store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		job, err := store.GetCronJobByName(context.Background(), name)
		if err == nil {
			runs, runsErr := store.CronRuns(context.Background(), job.ID, 10)
			if runsErr == nil {
				for _, run := range runs {
					if m2CronRunTerminal(run.Status) {
						if run.Status != model.CronRunSuccess {
							t.Fatalf("cron run status = %q, error %q", run.Status, run.Error)
						}
						if !strings.Contains(run.Output, "cron ok") {
							t.Fatalf("cron output = %q, want cron ok", run.Output)
						}
						return
					}
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("cron job %q produced no terminal run within %s", name, timeout)
}

func m2CronRunTerminal(status model.CronRunStatus) bool {
	return status != model.CronRunRunning
}

func signM2Request(secret, timestamp, requestURI string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp + "\n" + requestURI + "\n"))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func verifyM2Signature(secret, timestamp, requestURI string, body []byte, header string) bool {
	const prefix = "sha256="
	if !strings.HasPrefix(header, prefix) {
		return false
	}
	expected := signM2Request(secret, timestamp, requestURI, body)
	return hmac.Equal([]byte(strings.TrimPrefix(header, prefix)), []byte(expected))
}

func assertM2Audit(t *testing.T, home string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(home, "logs", "audit-*.jsonl"))
	if err != nil || len(files) == 0 {
		t.Fatalf("audit files = %v (err %v), want at least one daily file", files, err)
	}
	types := map[string]int{}
	tools := map[string]int{}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read audit file: %v", err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			var event observability.AuditEvent
			if err := json.Unmarshal([]byte(line), &event); err != nil {
				t.Fatalf("decode audit line: %v\n%s", err, line)
			}
			types[event.Type]++
			if event.Type == "tool.call" {
				tools[event.ToolName]++
			}
		}
	}
	for _, want := range []string{"session.start", "turn.start", "turn.end", "tool.call"} {
		if types[want] == 0 {
			t.Errorf("audit is missing %s: %+v", want, types)
		}
	}
	for _, want := range []string{"write_file", "cronjob"} {
		if tools[want] == 0 {
			t.Errorf("audit is missing tool %s: %+v", want, tools)
		}
	}
}
