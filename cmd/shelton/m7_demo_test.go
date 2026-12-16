package main

// M7 gate demo: one real `serve` process (TCP + bearer token) exercises the
// v1.3 reliability surface without external services.
//
//	Budget          token warning at 80%, hard stop before tools run, CANCELED
//	                history, deterministic summary, process counters and audit
//	Subagent budget an independent child turn stops at the same limit and the
//	                parent receives the "[budget reached]" notice
//	Cron budget     a run-now cron job stops at the limit and stores the summary
//	                as its run output
//	Metrics         bearer authentication, exposition format and live counters
//	Session admin   list/search/dry-run/delete offline, FTS cleanup afterwards
//	Zero migration  schema 5; a v1.2.2 binary opens the same profile
//
// Everything runs on a temporary home/workspace and a loopback listener.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"shelton/internal/app"
	"shelton/internal/localapi"
	"shelton/internal/model"
)

const (
	m7Key          = "web:local:m7-gate"
	m7WarnPrompt   = "warn-gate prompt"
	m7BoomPrompt   = "boom-tool prompt"
	m7DelegPrompt  = "delegate-budget prompt"
	m7FollowPrompt = "follow-up"
	m7CronPrompt   = "run-cron-budget prompt"
	m7CronName     = "budget-cron"
	m7CronTask     = "cron-budget"
	m7TokenLimit   = 1000
)

// m7Reply is the scripted model response for one request.
type m7Reply struct {
	text             string
	toolName         string
	toolArgs         string
	toolID           string
	promptTokens     int
	completionTokens int
}

func (r m7Reply) hasTool() bool { return r.toolName != "" }

// m7Provider scripts responses from the last user message. Usage numbers are
// what drive the budget: 820 crosses the 80% warning line, 1010 crosses the
// 1000-token hard limit.
type m7Provider struct {
	*httptest.Server

	mu       sync.Mutex
	requests [][]e2eWireMessage
}

func newM7Provider(t *testing.T) *m7Provider {
	t.Helper()
	provider := &m7Provider{}
	provider.Server = httptest.NewServer(http.HandlerFunc(provider.handle))
	t.Cleanup(provider.Server.Close)
	return provider
}

func (p *m7Provider) handle(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+e2eAPIKey {
		http.Error(w, "missing test API key", http.StatusUnauthorized)
		return
	}
	var wire struct {
		Messages []e2eWireMessage `json:"messages"`
		Stream   bool             `json:"stream"`
	}
	if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
		http.Error(w, "bad request body", http.StatusBadRequest)
		return
	}
	p.mu.Lock()
	p.requests = append(p.requests, wire.Messages)
	index := len(p.requests)
	p.mu.Unlock()

	reply := m7ReplyFor(wire.Messages, index)
	writeM7Response(w, wire.Stream, reply)
}

func (p *m7Provider) requestCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.requests)
}

func (p *m7Provider) lastRequest() []e2eWireMessage {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.requests) == 0 {
		return nil
	}
	return p.requests[len(p.requests)-1]
}

// m7ReplyFor decides one response. The tool-result check is scoped to after the
// last user message so history from earlier turns cannot turn every later call
// into a continuation.
func m7ReplyFor(messages []e2eWireMessage, index int) m7Reply {
	lastUser := ""
	lastUserIndex := -1
	for i, message := range messages {
		if message.Role == "user" {
			lastUser = message.Content
			lastUserIndex = i
		}
	}
	sawToolAfterUser := false
	for _, message := range messages[lastUserIndex+1:] {
		if message.Role == "tool" {
			sawToolAfterUser = true
		}
	}
	if sawToolAfterUser {
		return m7Reply{text: fmt.Sprintf("tool-done-%d", index), promptTokens: 40, completionTokens: 10}
	}
	trimmed := strings.TrimSpace(lastUser)
	switch {
	case strings.HasPrefix(trimmed, "You are a subagent executing one delegated task."):
		return m7Reply{
			toolName:         "write_file",
			toolArgs:         `{"path":"blocked-subagent.txt","content":"should not exist"}`,
			toolID:           fmt.Sprintf("call-m7-sub-%d", index),
			promptTokens:     950,
			completionTokens: 60,
		}
	case trimmed == m7CronTask:
		return m7Reply{
			toolName:         "write_file",
			toolArgs:         `{"path":"blocked-cron.txt","content":"should not exist"}`,
			toolID:           fmt.Sprintf("call-m7-cron-%d", index),
			promptTokens:     950,
			completionTokens: 60,
		}
	case strings.Contains(trimmed, m7BoomPrompt):
		return m7Reply{
			toolName:         "write_file",
			toolArgs:         `{"path":"blocked.txt","content":"should not exist"}`,
			toolID:           fmt.Sprintf("call-m7-boom-%d", index),
			promptTokens:     950,
			completionTokens: 60,
		}
	case strings.Contains(trimmed, m7WarnPrompt):
		return m7Reply{text: "warn-ok", promptTokens: 800, completionTokens: 20}
	case strings.Contains(trimmed, m7DelegPrompt):
		return m7Reply{
			toolName:         "delegate_task",
			toolArgs:         `{"goal":"sub-budget task","context":"budget gate"}`,
			toolID:           fmt.Sprintf("call-m7-deleg-%d", index),
			promptTokens:     40,
			completionTokens: 10,
		}
	case strings.Contains(trimmed, m7CronPrompt):
		return m7Reply{
			toolName:         "cronjob",
			toolArgs:         `{"action":"run","job":"` + m7CronName + `"}`,
			toolID:           fmt.Sprintf("call-m7-run-%d", index),
			promptTokens:     40,
			completionTokens: 10,
		}
	default:
		return m7Reply{text: fmt.Sprintf("ack-%d", index), promptTokens: 40, completionTokens: 10}
	}
}

func writeM7Response(w http.ResponseWriter, stream bool, reply m7Reply) {
	usage := fmt.Sprintf(`"usage":{"prompt_tokens":%d,"completion_tokens":%d,"total_tokens":%d}`,
		reply.promptTokens, reply.completionTokens, reply.promptTokens+reply.completionTokens)
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		if reply.hasTool() {
			tool := map[string]any{
				"id":   reply.toolID,
				"type": "function",
				"function": map[string]any{
					"name":      reply.toolName,
					"arguments": reply.toolArgs,
				},
			}
			body, _ := json.Marshal(map[string]any{
				"id":    "chatcmpl-m7-tool",
				"model": "test-model",
				"choices": []any{map[string]any{
					"index":         0,
					"message":       map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{tool}},
					"finish_reason": "tool_calls",
				}},
				"usage": map[string]any{
					"prompt_tokens": reply.promptTokens, "completion_tokens": reply.completionTokens,
					"total_tokens": reply.promptTokens + reply.completionTokens,
				},
			})
			_, _ = w.Write(body)
			return
		}
		body, _ := json.Marshal(map[string]any{
			"id":    "chatcmpl-m7",
			"model": "test-model",
			"choices": []any{map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": reply.text},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{
				"prompt_tokens": reply.promptTokens, "completion_tokens": reply.completionTokens,
				"total_tokens": reply.promptTokens + reply.completionTokens,
			},
		})
		_, _ = w.Write(body)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	flusher := w.(http.Flusher)
	if reply.hasTool() {
		tool := map[string]any{
			"index": 0,
			"id":    reply.toolID,
			"type":  "function",
			"function": map[string]any{
				"name":      reply.toolName,
				"arguments": reply.toolArgs,
			},
		}
		payload, _ := json.Marshal(map[string]any{
			"choices": []any{map[string]any{
				"index": 0,
				"delta": map[string]any{"role": "assistant", "tool_calls": []any{tool}},
			}},
		})
		fmt.Fprintf(w, "data: %s\n\n", payload)
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
	} else {
		payload, _ := json.Marshal(map[string]any{
			"choices": []any{map[string]any{
				"index": 0,
				"delta": map[string]any{"role": "assistant", "content": reply.text},
			}},
		})
		fmt.Fprintf(w, "data: %s\n\n", payload)
		flusher.Flush()
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
	}
	fmt.Fprintf(w, "data: {\"choices\":[],%s}\n\n", usage)
	fmt.Fprint(w, "data: [DONE]\n\n")
	flusher.Flush()
}

// m7WriteConfig writes a v1.3 profile with a 1000-token turn budget. New v1.3
// keys are omitted from the interop profile; this one is only used by the
// current binary.
func m7WriteConfig(t *testing.T, home, workspace, providerURL string) {
	t.Helper()
	config := fmt.Sprintf(`config_version: 1
agent:
  workspace: %q
  max_tokens_per_turn: %d
server:
  session_cache_size: 8
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: %q
    api_key_env: E2E_API_KEY
gateway:
  control_plane:
    enabled: true
logging:
  level: warn
  format: text
  file: '${SHELTON_HOME}/logs/shelton.log'
`, workspace, m7TokenLimit, providerURL)
	writeE2EFile(t, filepath.Join(home, "config.yaml"), config, 0o600)
	writeE2EFile(t, filepath.Join(home, ".env"), "E2E_API_KEY="+e2eAPIKey+"\n", 0o600)
}

func m7FreePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve TCP port: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatalf("release TCP port: %v", err)
	}
	return port
}

// startM7Serve starts `serve --listen` and waits for /local/health, returning
// the process, base URL and bearer token.
func startM7Serve(t *testing.T, binary, home string) (*crashProcess, string, string) {
	t.Helper()
	port := m7FreePort(t)
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	cmd := exec.Command(binary, "serve", "--listen", fmt.Sprintf("tcp://127.0.0.1:%d", port))
	cmd.Env = e2eHomeEnv(t, home)
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	cmd.Stdout = stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start serve: %v", err)
	}
	process := &crashProcess{cmd: cmd, stderr: stderr}
	t.Cleanup(func() {
		if process.cmd.Process != nil {
			_ = process.cmd.Process.Kill()
		}
	})

	tokenPath := filepath.Join(home, "run", "api.token")
	var token string
	m7WaitFor(t, 15*time.Second, "TCP token file", func() bool {
		data, err := os.ReadFile(tokenPath)
		if err != nil {
			return false
		}
		token = strings.TrimSpace(string(data))
		return token != ""
	})
	client, err := localapi.NewTCPClient(baseURL, token)
	if err != nil {
		t.Fatalf("new TCP client: %v", err)
	}
	m7WaitFor(t, 15*time.Second, "serve health", func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, err := client.Health(ctx)
		return err == nil
	})
	return process, baseURL, token
}

func m7MetricsRequest(t *testing.T, baseURL, token string) (int, string, string) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, baseURL+"/local/metrics", nil)
	if err != nil {
		t.Fatalf("new metrics request: %v", err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := (&http.Client{Timeout: 10 * time.Second}).Do(request)
	if err != nil {
		t.Fatalf("GET /local/metrics: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read metrics: %v", err)
	}
	return response.StatusCode, response.Header.Get("Content-Type"), string(body)
}

func m7MetricValue(t *testing.T, body, name string) float64 {
	t.Helper()
	pattern := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(name) + ` ([0-9.eE+-]+)$`)
	match := pattern.FindStringSubmatch(body)
	if len(match) != 2 {
		t.Fatalf("metric %s missing from exposition:\n%s", name, body)
	}
	value, err := strconv.ParseFloat(match[1], 64)
	if err != nil {
		t.Fatalf("parse metric %s=%q: %v", name, match[1], err)
	}
	return value
}

func m7MetricWithLabel(t *testing.T, body, name, labels string) float64 {
	t.Helper()
	return m7MetricValue(t, body, name+"{"+labels+"}")
}

func m7WaitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// m7TurnResult captures one completed turn observed on the SSE stream.
type m7TurnResult struct {
	text   string
	events []model.Event
}

func (r m7TurnResult) has(event model.EventType) bool {
	for _, ev := range r.events {
		if ev.Type == event {
			return true
		}
	}
	return false
}

func m7AwaitTurn(t *testing.T, stream *localapi.Subscription, timeout time.Duration) m7TurnResult {
	t.Helper()
	var (
		text   strings.Builder
		events []model.Event
	)
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case event, ok := <-stream.Events():
			if !ok {
				t.Fatalf("event stream closed: %v", stream.Err())
			}
			events = append(events, event)
			if event.Type == model.EventModelDelta {
				text.WriteString(event.Text)
			}
			if event.Type == model.EventTurnFinished {
				return m7TurnResult{text: text.String(), events: events}
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for turn.finished")
		}
	}
}

func m7Submit(t *testing.T, ctx context.Context, client *localapi.Client, stream *localapi.Subscription, prompt string) m7TurnResult {
	t.Helper()
	response, err := client.Command(ctx, m7Key, prompt, false)
	if err != nil {
		t.Fatalf("Command(%q) error = %v", prompt, err)
	}
	if response.Outcome != localapi.CommandOutcomeMessage {
		t.Fatalf("Command(%q) outcome = %q", prompt, response.Outcome)
	}
	return m7AwaitTurn(t, stream, 60*time.Second)
}

func m7Messages(t *testing.T, ctx context.Context, client *localapi.Client) []localapi.Message {
	t.Helper()
	history, err := client.Messages(ctx, m7Key, 100)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	return history.Messages
}

func m7HasMessage(messages []localapi.Message, role, substring string) bool {
	for _, message := range messages {
		if message.Role == role && strings.Contains(message.Text, substring) {
			return true
		}
	}
	return false
}

// m7AuditText concatenates every daily audit file. Audit writes are
// synchronous, so the files reflect everything each turn recorded.
func m7AuditText(t *testing.T, home string) string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(home, "logs", "audit-*.jsonl"))
	if err != nil {
		t.Fatalf("glob audit files: %v", err)
	}
	sort.Strings(paths)
	var builder strings.Builder
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		builder.Write(data)
	}
	return builder.String()
}

func TestM7GateDemo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("M7 gate demo uses a loopback TCP listener and Unix signals")
	}
	if testing.Short() {
		t.Skip("M7 gate demo builds and runs the real binary")
	}

	home := t.TempDir()
	workspace := t.TempDir()
	provider := newM7Provider(t)
	m7WriteConfig(t, home, workspace, provider.URL)
	binary := buildE2EBinary(t)

	// Create the cron job offline; the scheduler will run it on demand later.
	add := runE2EBinary(t, binary, home, "", "cron", "add", m7CronName,
		"--schedule-kind", "every", "--schedule", "every 1h",
		"--prompt", m7CronTask, "--home", home)
	if add.code != 0 {
		t.Fatalf("cron add exit = %d\nstdout:\n%s\nstderr:\n%s", add.code, add.stdout, add.stderr)
	}

	serve, baseURL, token := startM7Serve(t, binary, home)
	client, err := localapi.NewTCPClient(baseURL, token)
	if err != nil {
		t.Fatalf("new TCP client: %v", err)
	}
	ctx := context.Background()

	// --- Metrics: bearer authentication and exposition format -------------
	if status, _, body := m7MetricsRequest(t, baseURL, ""); status != http.StatusUnauthorized {
		t.Fatalf("anonymous /local/metrics status = %d body=%s", status, body)
	}
	if status, _, _ := m7MetricsRequest(t, baseURL, "wrong-token"); status != http.StatusUnauthorized {
		t.Fatalf("wrong-token /local/metrics status = %d", status)
	}
	status, contentType, metricsBody := m7MetricsRequest(t, baseURL, token)
	if status != http.StatusOK {
		t.Fatalf("/local/metrics status = %d body=%s", status, metricsBody)
	}
	if !strings.HasPrefix(contentType, "text/plain; version=0.0.4") {
		t.Fatalf("/local/metrics content type = %q", contentType)
	}
	for _, needle := range []string{
		"# TYPE shelton_build_info gauge",
		"# TYPE shelton_uptime_seconds gauge",
		"# TYPE shelton_sessions_active gauge",
		"# TYPE shelton_budget_exceeded_total counter",
		"# TYPE shelton_gateway_inbox_messages gauge",
		"# TYPE shelton_cron_jobs gauge",
	} {
		if !strings.Contains(metricsBody, needle) {
			t.Fatalf("/local/metrics missing %q\n%s", needle, metricsBody)
		}
	}
	if strings.Contains(metricsBody, m7Key) || strings.Contains(metricsBody, m7WarnPrompt) {
		t.Fatalf("/local/metrics leaks session identifiers or prompt text:\n%s", metricsBody)
	}

	streamCtx, streamCancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer streamCancel()
	stream, err := client.Subscribe(streamCtx, m7Key)
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer stream.Close()
	initialStatus, err := client.SessionStatus(ctx, m7Key)
	if err != nil {
		t.Fatalf("SessionStatus() error = %v", err)
	}
	m7StableID := initialStatus.SessionID

	// --- Budget warning at 80% --------------------------------------------
	warnTurn := m7Submit(t, ctx, client, stream, m7WarnPrompt)
	if !strings.Contains(warnTurn.text, "warn-ok") {
		t.Fatalf("warning turn text = %q", warnTurn.text)
	}
	if !warnTurn.has(model.EventBudgetWarning) {
		t.Fatalf("warning turn did not emit budget.warning: %+v", warnTurn.events)
	}
	if warnTurn.has(model.EventBudgetExceeded) {
		t.Fatalf("warning turn must not exceed the budget: %+v", warnTurn.events)
	}
	m7WaitFor(t, 10*time.Second, "warning metric", func() bool {
		_, _, body := m7MetricsRequest(t, baseURL, token)
		return m7MetricValue(t, body, "shelton_budget_warnings_total") == 1
	})

	// --- Hard stop before tools -------------------------------------------
	boomTurn := m7Submit(t, ctx, client, stream, m7BoomPrompt)
	if !boomTurn.has(model.EventBudgetExceeded) {
		t.Fatalf("tool turn did not emit budget.exceeded: %+v", boomTurn.events)
	}
	if _, err := os.Stat(filepath.Join(workspace, "blocked.txt")); !os.IsNotExist(err) {
		t.Fatalf("write_file ran despite the budget: stat err = %v", err)
	}
	m7WaitFor(t, 10*time.Second, "budget summary persisted", func() bool {
		return m7HasMessage(m7Messages(t, ctx, client), "assistant", "reached its token budget")
	})
	m7WaitFor(t, 10*time.Second, "exceeded metrics", func() bool {
		_, _, body := m7MetricsRequest(t, baseURL, token)
		return m7MetricValue(t, body, "shelton_budget_exceeded_total") == 1 &&
			m7MetricValue(t, body, "shelton_budget_warnings_total") == 2 &&
			m7MetricWithLabel(t, body, "shelton_turns_total", `status="budget_exceeded"`) == 1
	})

	// --- Subagent budget ---------------------------------------------------
	m7Submit(t, ctx, client, stream, m7DelegPrompt)
	m7WaitFor(t, 30*time.Second, "subagent budget", func() bool {
		_, _, body := m7MetricsRequest(t, baseURL, token)
		return m7MetricValue(t, body, "shelton_budget_exceeded_total") == 2
	})
	// The child summary reaches the parent as a notice before its next turn.
	// Retry a couple of turns in case the job completion lands just after the
	// first prompt build.
	noticeSeen := false
	for attempt := 1; attempt <= 3 && !noticeSeen; attempt++ {
		m7Submit(t, ctx, client, stream, fmt.Sprintf("%s-%d", m7FollowPrompt, attempt))
		noticeSeen = m7HasMessage(m7Messages(t, ctx, client), "user", "[budget reached]")
	}
	if !noticeSeen {
		t.Fatalf("parent never received the subagent budget notice")
	}

	// --- Cron budget -------------------------------------------------------
	m7Submit(t, ctx, client, stream, m7CronPrompt)
	m7WaitFor(t, 30*time.Second, "cron budget", func() bool {
		_, _, body := m7MetricsRequest(t, baseURL, token)
		if m7MetricValue(t, body, "shelton_budget_exceeded_total") != 3 {
			return false
		}
		return strings.Contains(m7AuditText(t, home), `"type":"cron.run.end"`)
	})

	// --- Graceful shutdown -------------------------------------------------
	if err := serve.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("SIGTERM serve: %v", err)
	}
	if code, err := waitCrashProcess(t, serve); err != nil || code != 0 {
		t.Fatalf("serve exit = %d err=%v\nstderr:\n%s", code, err, serve.stderr)
	}

	// --- Session list, dry-run, delete and FTS cleanup --------------------
	list := runE2EBinary(t, binary, home, "", "session", "list", "--home", home, "--json")
	if list.code != 0 {
		t.Fatalf("session list exit = %d\nstdout:\n%s\nstderr:\n%s", list.code, list.stdout, list.stderr)
	}
	var listed model.SessionListResult
	if err := json.Unmarshal([]byte(list.stdout), &listed); err != nil {
		t.Fatalf("decode session list: %v\n%s", err, list.stdout)
	}
	var target *model.SessionSummary
	for i := range listed.Sessions {
		if listed.Sessions[i].ID == m7StableID {
			target = &listed.Sessions[i]
		}
	}
	if target == nil {
		t.Fatalf("session list does not include stable session %s: %+v", m7StableID, listed.Sessions)
	}

	searchBefore := runE2EBinary(t, binary, home, "", "session", "search", m7WarnPrompt, "--home", home, "--json")
	if searchBefore.code != 0 {
		t.Fatalf("session search exit = %d\nstderr:\n%s", searchBefore.code, searchBefore.stderr)
	}
	var before model.SessionSearchResult
	if err := json.Unmarshal([]byte(searchBefore.stdout), &before); err != nil {
		t.Fatalf("decode search before delete: %v\n%s", err, searchBefore.stdout)
	}
	if len(before.Hits) == 0 {
		t.Fatalf("session search found no message before delete")
	}

	dry := runE2EBinary(t, binary, home, "", "session", "delete", "--session", m7Key, "--dry-run", "--json", "--home", home)
	if dry.code != 0 {
		t.Fatalf("session delete --dry-run exit = %d\nstdout:\n%s\nstderr:\n%s", dry.code, dry.stdout, dry.stderr)
	}
	var plan model.SessionDeletePlan
	if err := json.Unmarshal([]byte(dry.stdout), &plan); err != nil {
		t.Fatalf("decode dry-run plan: %v\n%s", err, dry.stdout)
	}
	if plan.Counts.Messages == 0 || plan.Counts.Sessions < 2 || plan.Counts.SubagentJobs == 0 {
		t.Fatalf("dry-run plan does not cover the conversation and descendants: %+v", plan.Counts)
	}
	if _, err := os.Stat(filepath.Join(workspace, "blocked-subagent.txt")); !os.IsNotExist(err) {
		t.Fatalf("subagent write_file ran despite the budget: stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(workspace, "blocked-cron.txt")); !os.IsNotExist(err) {
		t.Fatalf("cron write_file ran despite the budget: stat err = %v", err)
	}

	searchAfterDry := runE2EBinary(t, binary, home, "", "session", "search", m7WarnPrompt, "--home", home, "--json")
	if searchAfterDry.code != 0 {
		t.Fatalf("session search after dry-run exit = %d\nstderr:\n%s", searchAfterDry.code, searchAfterDry.stderr)
	}
	var afterDry model.SessionSearchResult
	if err := json.Unmarshal([]byte(searchAfterDry.stdout), &afterDry); err != nil {
		t.Fatalf("decode search after dry-run: %v\n%s", err, searchAfterDry.stdout)
	}
	if len(afterDry.Hits) == 0 {
		t.Fatalf("--dry-run deleted data")
	}

	deleted := runE2EBinary(t, binary, home, "", "session", "delete", "--session", m7Key, "--yes", "--json", "--home", home)
	if deleted.code != 0 {
		t.Fatalf("session delete exit = %d\nstdout:\n%s\nstderr:\n%s", deleted.code, deleted.stdout, deleted.stderr)
	}
	var actual model.SessionDeletePlan
	if err := json.Unmarshal([]byte(deleted.stdout), &actual); err != nil {
		t.Fatalf("decode delete result: %v\n%s", err, deleted.stdout)
	}
	if actual.Counts != plan.Counts {
		t.Fatalf("delete counts = %+v, dry-run = %+v", actual.Counts, plan.Counts)
	}

	searchAfter := runE2EBinary(t, binary, home, "", "session", "search", m7WarnPrompt, "--home", home, "--json")
	if searchAfter.code != 0 {
		t.Fatalf("session search after delete exit = %d\nstderr:\n%s", searchAfter.code, searchAfter.stderr)
	}
	var after model.SessionSearchResult
	if err := json.Unmarshal([]byte(searchAfter.stdout), &after); err != nil {
		t.Fatalf("decode search after delete: %v\n%s", err, searchAfter.stdout)
	}
	if len(after.Hits) != 0 {
		t.Fatalf("FTS still returns deleted messages: %+v", after.Hits)
	}

	// --- Cron run output and audit trail -----------------------------------
	cronRuns := runE2EBinary(t, binary, home, "", "cron", "runs", m7CronName, "--home", home)
	if cronRuns.code != 0 {
		t.Fatalf("cron runs exit = %d\nstdout:\n%s\nstderr:\n%s", cronRuns.code, cronRuns.stdout, cronRuns.stderr)
	}
	if !strings.Contains(cronRuns.stdout, "success") || !strings.Contains(cronRuns.stdout, "reached its token budget") {
		t.Fatalf("cron run output is not the budget summary:\n%s", cronRuns.stdout)
	}

	audit := m7AuditText(t, home)
	for _, needle := range []string{
		`"type":"budget.warning"`,
		`"type":"budget.exceeded"`,
		`"type":"subagent.completed"`,
		`"type":"cron.run.end"`,
		`"type":"session.deleted"`,
	} {
		if !strings.Contains(audit, needle) {
			t.Fatalf("audit trail missing %s:\n%s", needle, audit)
		}
	}
	for _, secret := range []string{m7WarnPrompt, m7BoomPrompt, m7DelegPrompt, m7CronPrompt, m7CronTask} {
		if strings.Contains(audit, secret) {
			t.Fatalf("audit trail contains prompt text %q:\n%s", secret, audit)
		}
	}

	// --- Zero migration ----------------------------------------------------
	doctor := runE2EBinary(t, binary, home, "", "doctor", "--home", home, "--json")
	if doctor.code != 0 {
		t.Fatalf("doctor exit = %d\nstdout:\n%s\nstderr:\n%s", doctor.code, doctor.stdout, doctor.stderr)
	}
	var report app.DoctorReport
	if err := json.Unmarshal([]byte(doctor.stdout), &report); err != nil {
		t.Fatalf("decode doctor report: %v\n%s", err, doctor.stdout)
	}
	if report.HasErrors() {
		t.Fatalf("doctor reported errors after the M7 demo: %+v", report.Checks)
	}
	schemaCurrent := false
	for _, check := range report.Checks {
		if check.Name == "migrations" && strings.Contains(check.Detail, currentSchemaDetail(t)) {
			schemaCurrent = true
		}
	}
	if !schemaCurrent {
		t.Fatalf("doctor does not report current schema: %+v", report.Checks)
	}
}

// TestM7VersionInterop verifies that the previous release (v1.2.2) can open a
// profile created by the current binary and that backup/restore keeps working
// with schema 5. The gate script builds the release tag and sets the env var;
// the test skips when it is unset so `make check` stays hermetic.
func TestM7VersionInterop(t *testing.T) {
	skipInteropForSchema(t)
	v12 := strings.TrimSpace(os.Getenv("SHELTON_M7_V12_BIN"))
	if v12 == "" {
		t.Skip("SHELTON_M7_V12_BIN not set")
	}
	home := t.TempDir()
	workspace := t.TempDir()
	server := newE2EChatServer(t)
	config := fmt.Sprintf(`config_version: 1
agent:
  workspace: %q
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: %q
    api_key_env: E2E_API_KEY
logging:
  level: warn
  format: text
  file: '${SHELTON_HOME}/logs/shelton.log'
`, workspace, server.URL)
	writeE2EFile(t, filepath.Join(home, "config.yaml"), config, 0o600)
	writeE2EFile(t, filepath.Join(home, ".env"), "E2E_API_KEY="+e2eAPIKey+"\n", 0o600)

	current := buildE2EBinary(t)
	const marker = "interop marker m7-041"
	run := runE2EBinary(t, current, home, marker+"\n", "chat", "-q", "--home", home)
	if run.code != 0 {
		t.Fatalf("current chat exit = %d\nstdout:\n%s\nstderr:\n%s", run.code, run.stdout, run.stderr)
	}

	doctor := runE2EBinary(t, v12, home, "", "doctor", "--home", home, "--json")
	if doctor.code != 0 {
		t.Fatalf("v1.2 doctor exit = %d\nstdout:\n%s\nstderr:\n%s", doctor.code, doctor.stdout, doctor.stderr)
	}
	var report app.DoctorReport
	if err := json.Unmarshal([]byte(doctor.stdout), &report); err != nil {
		t.Fatalf("decode v1.2 doctor report: %v\n%s", err, doctor.stdout)
	}
	if report.HasErrors() {
		t.Fatalf("v1.2 doctor reported errors on the v1.3 profile: %+v", report.Checks)
	}
	schemaCurrent := false
	for _, check := range report.Checks {
		if check.Name == "migrations" && strings.Contains(check.Detail, "schema 6 is current") {
			schemaCurrent = true
		}
	}
	if !schemaCurrent {
		t.Fatalf("v1.2 doctor does not see current schema: %+v", report.Checks)
	}

	search := runE2EBinary(t, v12, home, "", "session", "search", marker, "--home", home, "--json")
	if search.code != 0 {
		t.Fatalf("v1.2 search exit = %d\nstdout:\n%s\nstderr:\n%s", search.code, search.stdout, search.stderr)
	}
	var result model.SessionSearchResult
	if err := json.Unmarshal([]byte(search.stdout), &result); err != nil {
		t.Fatalf("decode v1.2 search: %v\n%s", err, search.stdout)
	}
	if len(result.Hits) == 0 {
		t.Fatalf("v1.2 could not read the v1.3 message: %+v", result.Hits)
	}

	archive := filepath.Join(t.TempDir(), "v12-backup.tar.gz")
	backup := runE2EBinary(t, v12, home, "", "backup", "--home", home, "--out", archive, "--json")
	if backup.code != 0 {
		t.Fatalf("v1.2 backup exit = %d\nstdout:\n%s\nstderr:\n%s", backup.code, backup.stdout, backup.stderr)
	}
	if info, err := os.Stat(archive); err != nil || info.Size() == 0 {
		t.Fatalf("v1.2 backup archive missing or empty: %v", err)
	}

	restore := runE2EBinary(t, current, home, "", "restore", "--from", archive, "--yes", "--json", "--home", home)
	if restore.code != 0 {
		t.Fatalf("v1.3 restore exit = %d\nstdout:\n%s\nstderr:\n%s", restore.code, restore.stdout, restore.stderr)
	}
	afterRestore := runE2EBinary(t, current, home, "", "session", "search", marker, "--home", home, "--json")
	if afterRestore.code != 0 {
		t.Fatalf("search after restore exit = %d\nstdout:\n%s\nstderr:\n%s", afterRestore.code, afterRestore.stdout, afterRestore.stderr)
	}
	var restored model.SessionSearchResult
	if err := json.Unmarshal([]byte(afterRestore.stdout), &restored); err != nil {
		t.Fatalf("decode search after restore: %v\n%s", err, afterRestore.stdout)
	}
	if len(restored.Hits) == 0 {
		t.Fatalf("restored profile lost the message: %+v", restored.Hits)
	}
	currentDoctor := runE2EBinary(t, current, home, "", "doctor", "--home", home, "--json")
	if currentDoctor.code != 0 {
		t.Fatalf("v1.3 doctor after restore exit = %d\nstdout:\n%s\nstderr:\n%s",
			currentDoctor.code, currentDoctor.stdout, currentDoctor.stderr)
	}
}
