package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"shelton/internal/config"
	"shelton/internal/localapi"
	"shelton/internal/localapi/localapitest"
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

// providerMode selects the fault the fake provider injects for one request.
type providerMode int32

const (
	providerOK providerMode = iota
	providerRateLimit
	providerDropConnection
)

// faultProvider is an OpenAI-compatible endpoint that can switch between
// healthy replies, HTTP 429 and abrupt connection loss at runtime.
type faultProvider struct {
	*httptest.Server
	mode  atomic.Int32
	calls atomic.Int32
}

func newFaultProvider(t *testing.T) *faultProvider {
	t.Helper()
	fake := &faultProvider{}
	fake.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch providerMode(fake.mode.Load()) {
		case providerRateLimit:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"error":{"message":"slow down","type":"rate_limit"}}`)
			return
		case providerDropConnection:
			hijacker, ok := w.(http.Hijacker)
			if !ok {
				http.Error(w, "hijacking unsupported", http.StatusInternalServerError)
				return
			}
			conn, _, err := hijacker.Hijack()
			if err != nil {
				return
			}
			_ = conn.Close()
			return
		}
		call := fake.calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{
			"id": "chatcmpl-fault-%d",
			"model": "test-model",
			"choices": [{"index": 0, "message": {"role": "assistant", "content": "recovered-%d"}, "finish_reason": "stop"}],
			"usage": {"prompt_tokens": 5, "completion_tokens": 2, "total_tokens": 7}
		}`, call, call)
	}))
	t.Cleanup(fake.Server.Close)
	return fake
}

func (p *faultProvider) set(mode providerMode) { p.mode.Store(int32(mode)) }

// waitTurnOutcome waits for turn.finished and tolerates failed turns; the
// normal test helper treats session.error as fatal, which is not what a fault
// injection test wants to observe.
func waitTurnOutcome(t *testing.T, stream *localapi.Subscription, timeout time.Duration) model.Event {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case event, ok := <-stream.Events():
			if !ok {
				t.Fatalf("event stream closed before turn.finished")
			}
			switch event.Type {
			case model.EventTurnFinished:
				return event
			case model.EventSessionError:
				// Some runtimes report a failed turn as session.error before
				// turn.finished; keep waiting but remember the error below.
			}
		case <-deadline:
			t.Fatalf("timed out waiting for turn.finished")
		}
	}
}

func getHealthz(t *testing.T, baseURL string) (int, localapi.HealthReport) {
	t.Helper()
	response, err := http.Get(baseURL + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	var report localapi.HealthReport
	if err := json.NewDecoder(response.Body).Decode(&report); err != nil {
		t.Fatalf("decode /healthz: %v", err)
	}
	return response.StatusCode, report
}

// TestRuntimeRecoversFromProviderRateLimitAndNetworkLoss injects the two
// provider faults that happen in production and verifies the resident runtime
// keeps serving, closes failed turns, and repairs the persisted history before
// the next user message.
func TestRuntimeRecoversFromProviderRateLimitAndNetworkLoss(t *testing.T) {
	home := t.TempDir()
	provider := newFaultProvider(t)
	writeChatConfig(t, home, provider.URL)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	runtime := openTestRuntime(t, home)
	api, err := localapitest.NewLegacyServer(localapitest.Options{
		Runtime: runtime,
		Version: "test",
		Logger:  runtime.Logger(),
		Health:  healthReporter{runtime: runtime},
	})
	if err != nil {
		t.Fatalf("localapitest.NewLegacyServer() error = %v", err)
	}
	server := httptest.NewServer(api.Handler())
	t.Cleanup(server.Close)
	client, err := localapi.NewTCPClient(server.URL, "")
	if err != nil {
		t.Fatalf("NewTCPClient() error = %v", err)
	}

	stream, err := client.Subscribe(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer stream.Close()

	submit := func(text string) {
		t.Helper()
		if _, err := client.Submit(ctx, runtimeTestKey, text, false); err != nil {
			t.Fatalf("Submit(%q) error = %v", text, err)
		}
	}

	submit("first")
	if event := waitTurnOutcome(t, stream, 15*time.Second); event.Status != "completed" {
		t.Fatalf("first turn status = %q, want completed", event.Status)
	}

	provider.set(providerRateLimit)
	submit("rate limited")
	event := waitTurnOutcome(t, stream, 15*time.Second)
	if event.Status != "failed" || event.Error == nil || event.Error.Code != model.CodeRateLimited {
		t.Fatalf("429 turn = status %q error %+v, want failed with rate limit", event.Status, event.Error)
	}
	if code, report := getHealthz(t, server.URL); code != http.StatusOK || report.Status != localapi.HealthOK {
		t.Fatalf("/healthz after 429 = %d %+v, want 200 ok", code, report)
	}

	provider.set(providerDropConnection)
	submit("network down")
	event = waitTurnOutcome(t, stream, 15*time.Second)
	if event.Status != "failed" || event.Error == nil || event.Error.Code != model.CodeUnavailable {
		t.Fatalf("network-down turn = status %q error %+v, want failed with unavailable", event.Status, event.Error)
	}

	provider.set(providerOK)
	submit("recovered")
	if event := waitTurnOutcome(t, stream, 15*time.Second); event.Status != "completed" {
		t.Fatalf("recovery turn status = %q, want completed", event.Status)
	}

	if code, report := getHealthz(t, server.URL); code != http.StatusOK || report.Status != localapi.HealthOK {
		t.Fatalf("/healthz after recovery = %d %+v, want 200 ok", code, report)
	}

	page, err := client.Messages(ctx, runtimeTestKey, 50)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	// The two failed turns leave user messages behind. The runner must close
	// them with synthetic notices so the next turn sees a strict alternation.
	if len(page.Messages) != 8 {
		t.Fatalf("messages = %d, want 8 (4 user, 2 real replies, 2 notices): %+v",
			len(page.Messages), page.Messages)
	}
	for i, message := range page.Messages {
		want := "user"
		if i%2 == 1 {
			want = "assistant"
		}
		if message.Role != want {
			t.Fatalf("messages[%d].role = %q, want %q", i, message.Role, want)
		}
	}
	if got := page.Messages[len(page.Messages)-1].Text; !strings.Contains(got, "recovered-") {
		t.Errorf("last assistant text = %q, want recovered reply", got)
	}

	if status := waitSessionIdle(t, client, runtimeTestKey); status.State != "idle" {
		t.Errorf("session state = %q, want idle", status.State)
	}
}

// TestParallelSubagentsStayIsolatedFromParent runs a two-task batch with both
// children in flight at once, then verifies that only ordered summaries reach
// the parent history and each child session keeps its own goal.
func TestParallelSubagentsStayIsolatedFromParent(t *testing.T) {
	home := t.TempDir()
	workspace := t.TempDir()
	extra := `delegation:
  enabled: true
  max_concurrent_children: 2
  max_iterations: 10
  max_spawn_depth: 1
`
	readStore := openChatStore(t, home)

	childStarted := make(chan string, 2)
	releaseChildren := make(chan struct{})
	var releaseOnce sync.Once
	go func() {
		seen := 0
		deadline := time.After(15 * time.Second)
		for seen < 2 {
			select {
			case <-childStarted:
				seen++
			case <-deadline:
				t.Errorf("only %d of 2 child agents started before the deadline", seen)
				releaseOnce.Do(func() { close(releaseChildren) })
				return
			}
		}
		// Both child requests are parked here, proving the worker pool ran
		// them in parallel rather than serially.
		releaseOnce.Do(func() { close(releaseChildren) })
	}()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request capturedWireRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		var joined strings.Builder
		for _, message := range request.Messages {
			joined.WriteString(message.Content)
			joined.WriteByte('\n')
		}
		text := joined.String()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(text, "You are a subagent executing one delegated task"):
			switch {
			case strings.Contains(text, "inspect alpha"):
				childStarted <- "alpha"
				<-releaseChildren
				_, _ = fmt.Fprint(w, m1CompletionJSON(t, "alpha summary"))
			case strings.Contains(text, "inspect beta"):
				childStarted <- "beta"
				<-releaseChildren
				_, _ = fmt.Fprint(w, m1CompletionJSON(t, "beta summary"))
			default:
				t.Errorf("child request has an unexpected goal: %q", text)
				_, _ = fmt.Fprint(w, m1CompletionJSON(t, "unexpected child"))
			}
		case strings.Contains(text, "[subagent completion]"):
			_, _ = fmt.Fprint(w, m1CompletionJSON(t, "parent saw both summaries"))
		case len(request.Messages) > 0 && request.Messages[len(request.Messages)-1].Role == "tool":
			batchID := batchIDFromToolMessages(request.Messages)
			if batchID == "" {
				t.Error("parent tool request has no batch id")
			} else {
				waitForTerminalSubagentBatch(t, readStore, batchID, 2)
			}
			_, _ = fmt.Fprint(w, m1CompletionJSON(t, "parent turn done"))
		default:
			_, _ = fmt.Fprint(w, m1ToolCallJSON(t, "call-delegate-batch", "delegate_task",
				map[string]any{
					"tasks": []map[string]any{
						{"goal": "inspect alpha"},
						{"goal": "inspect beta"},
					},
				}))
		}
	}))
	t.Cleanup(server.Close)

	writeM1Config(t, home, server.URL, workspace, extra)
	var out, errOut bytes.Buffer
	result, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		Version: "test",
		In:      strings.NewReader("please delegate two jobs\nnext\n"),
		Out:     &out,
		Err:     &errOut,
	})
	if err != nil {
		t.Fatalf("Chat() error = %v\nstderr: %s", err, errOut.String())
	}
	if result.Turns != 2 {
		t.Fatalf("turns = %d, want 2", result.Turns)
	}
	if !strings.Contains(out.String(), "parent saw both summaries") {
		t.Fatalf("stdout = %q", out.String())
	}

	ctx := context.Background()
	parentMessages, err := readStore.Messages(ctx, result.SessionID)
	if err != nil {
		t.Fatalf("parent messages: %v", err)
	}
	noticeText := ""
	noticeCount := 0
	for _, message := range parentMessages {
		text := message.Text()
		if strings.Contains(text, "[subagent completion]") {
			noticeCount++
			noticeText = text
		}
		if strings.Contains(text, "You are a subagent executing one delegated task") ||
			text == "alpha summary" || text == "beta summary" {
			t.Errorf("child transcript leaked into parent history: %q", text)
		}
	}
	if noticeCount != 1 {
		t.Fatalf("parent notices = %d, want exactly one: %+v", noticeCount, parentMessages)
	}
	alphaIndex := strings.Index(noticeText, "alpha summary")
	betaIndex := strings.Index(noticeText, "beta summary")
	if alphaIndex < 0 || betaIndex < 0 || alphaIndex > betaIndex {
		t.Fatalf("notice does not contain ordered summaries: %q", noticeText)
	}

	var batchID string
	for _, message := range parentMessages {
		if message.Role != model.RoleTool {
			continue
		}
		var payload struct {
			BatchID string `json:"batch_id"`
		}
		if err := json.Unmarshal([]byte(message.Text()), &payload); err == nil && payload.BatchID != "" {
			batchID = payload.BatchID
		}
	}
	if batchID == "" {
		t.Fatal("parent history has no delegate_task batch result")
	}
	jobs, err := readStore.SubagentBatchJobs(ctx, batchID)
	if err != nil {
		t.Fatalf("SubagentBatchJobs() error = %v", err)
	}
	if len(jobs) != 2 {
		t.Fatalf("jobs = %d, want 2", len(jobs))
	}
	summaries := map[string]string{"inspect alpha": "alpha summary", "inspect beta": "beta summary"}
	for _, job := range jobs {
		if job.Status != model.SubagentDone {
			t.Errorf("job %s status = %q, want done", job.ID, job.Status)
		}
		child, err := readStore.ActiveSession(ctx, job.ChildConversationID)
		if err != nil {
			t.Fatalf("child active session: %v", err)
		}
		if child.Source != model.SourceSubagent || child.ParentSessionID != result.SessionID {
			t.Errorf("child session = %+v", child)
		}
		messages, err := readStore.Messages(ctx, child.ID)
		if err != nil {
			t.Fatalf("child messages: %v", err)
		}
		if len(messages) != 2 || messages[0].Role != model.RoleUser {
			t.Fatalf("child messages = %+v, want user goal + assistant summary", messages)
		}
		goal := messages[0].Text()
		var task string
		for prefix := range summaries {
			if strings.Contains(goal, prefix) {
				task = prefix
				break
			}
		}
		if task == "" {
			t.Errorf("child goal %q is not one of the delegated goals", goal)
			continue
		}
		if got, want := messages[1].Text(), summaries[task]; got != want {
			t.Errorf("child summary = %q, want %q", got, want)
		}
		other := "inspect alpha"
		if task == "inspect alpha" {
			other = "inspect beta"
		}
		if strings.Contains(goal+messages[1].Text(), other) {
			t.Errorf("child %q saw the other task %q", task, other)
		}
	}
}

// waitForTerminalSubagentBatch waits until every job in a batch is terminal.
func waitForTerminalSubagentBatch(t *testing.T, store *sqlite.Store, batchID string, want int) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		jobs, err := store.SubagentBatchJobs(context.Background(), batchID)
		if err == nil && len(jobs) == want {
			terminal := true
			for _, job := range jobs {
				if !job.Status.Terminal() {
					terminal = false
					break
				}
			}
			if terminal {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Errorf("subagent batch %s did not reach a terminal state", batchID)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestAuditWriteFailureIsBestEffort simulates a full/unwritable audit volume
// and verifies tool execution keeps its SQLite audit row without panicking or
// blocking the caller.
func TestAuditWriteFailureIsBestEffort(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits are required to make the directory unwritable")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	home := t.TempDir()
	store, err := sqlite.Open(context.Background(), filepath.Join(home, "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	logsDir := filepath.Join(home, "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatalf("create logs dir: %v", err)
	}
	var logged bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logged, nil))
	sink, err := newAuditSink(filepath.Join(logsDir, "audit.jsonl"), configPathsForHome(t, home), store, logger)
	if err != nil {
		t.Fatalf("newAuditSink() error = %v", err)
	}
	if err := os.Chmod(logsDir, 0o500); err != nil {
		t.Fatalf("make logs dir read-only: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(logsDir, 0o700) })

	sink.RecordTool(context.Background(), model.ToolAuditRecord{
		SessionID:  "sess-audit",
		ToolCallID: "call-audit",
		ToolName:   "terminal",
		Status:     "ok",
		CreatedAt:  time.Now().UTC(),
	})

	if !strings.Contains(logged.String(), "audit log write failed") {
		t.Errorf("logger = %q, want a best-effort audit warning", logged.String())
	}
	rows, err := store.ToolAuditRecords(context.Background(), "sess-audit")
	if err != nil {
		t.Fatalf("ToolAuditRecords() error = %v", err)
	}
	if len(rows) != 1 || rows[0].ToolCallID != "call-audit" {
		t.Errorf("SQLite audit rows = %+v, want the tool call persisted", rows)
	}
}

// configPathsForHome resolves the profile paths used by audit tests.
func configPathsForHome(t *testing.T, home string) config.Paths {
	t.Helper()
	paths, err := config.ResolvePaths(config.PathOptions{Home: home})
	if err != nil {
		t.Fatalf("resolve paths: %v", err)
	}
	return paths
}
