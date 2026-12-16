package main

// M6 gate demo: one real `serve` process drives the v1.2 entry points without
// external services.
//
//	ACP bridge       initialize, session/new guard rails, multi-turn history,
//	                 terminal tool with approval, cancel, security rejects
//	Web chat surface /local/health, /commands and SSE (the exact endpoints the
//	                 embedded shell uses), plus anonymous safety
//	Event cursor     GET /local/gateway/events with the invariant projection
//	Session LRU      capacity eviction, /healthz counters, history reopen
//	Zero migration   doctor, backup, restore, schema 5, v1.1 interop hook
//
// The provider is a scripted OpenAI-compatible SSE endpoint. Everything runs
// on a temporary home/workspace and a private Unix socket.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"shelton/internal/app"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

const (
	m6WebKey     = "web:local:m6-gate"
	m6WebPrompt  = "hello from the web shell"
	m6ACPPrompt1 = "hello from acp"
	m6ACPPrompt2 = "second turn for history"
	m6ACPTool    = "please use tool"
	m6ACPSlow    = "slow turn please"
)

// m6Provider scripts the model by looking at the last user message and whether
// a tool result is already in the request.
type m6Provider struct {
	*httptest.Server

	mu           sync.Mutex
	requests     [][]e2eWireMessage
	streams      []bool
	toolCalls    int
	canceled     int
	unauthorized int
}

func newM6Provider(t *testing.T) *m6Provider {
	t.Helper()
	provider := &m6Provider{}
	provider.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+e2eAPIKey {
			provider.mu.Lock()
			provider.unauthorized++
			provider.mu.Unlock()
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

		lastUser := ""
		sawTool := false
		for _, message := range wire.Messages {
			if message.Role == "user" {
				lastUser = message.Content
			}
			if message.Role == "tool" {
				sawTool = true
			}
		}
		slow := strings.Contains(lastUser, m6ACPSlow)
		useTool := strings.Contains(lastUser, m6ACPTool)

		provider.mu.Lock()
		provider.requests = append(provider.requests, wire.Messages)
		provider.streams = append(provider.streams, wire.Stream)
		index := len(provider.requests)
		if useTool && !sawTool {
			provider.toolCalls++
		}
		provider.mu.Unlock()

		if !wire.Stream {
			text := fmt.Sprintf("reply-%d", index)
			if useTool && sawTool {
				text = "tool-done"
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"id":"chatcmpl-m6-%d","model":"test-model","choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":3,"total_tokens":13}}`, index, text)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		switch {
		case slow:
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"working-\"}}]}\n\n")
			flusher.Flush()
			// Hold the turn open until the editor's cancel closes the request.
			select {
			case <-r.Context().Done():
				provider.mu.Lock()
				provider.canceled++
				provider.mu.Unlock()
			case <-time.After(20 * time.Second):
			}
			return
		case useTool && !sawTool:
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"call-m6-1\",\"type\":\"function\",\"function\":{\"name\":\"terminal\",\"arguments\":\"{\\\"command\\\":\\\"chmod 700 .\\\"}\"}}]}}]}\n\n")
			flusher.Flush()
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
		default:
			text := fmt.Sprintf("reply-%d", index)
			if useTool && sawTool {
				text = "tool-done"
			}
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%q}}]}\n\n", text)
			flusher.Flush()
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		}
		fmt.Fprintf(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":%d,\"completion_tokens\":3,\"total_tokens\":%d}}\n\n", 10+index, 13+index)
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	t.Cleanup(provider.Server.Close)
	return provider
}

func (p *m6Provider) snapshot() (requests [][]e2eWireMessage, toolCalls, canceled, unauthorized int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	requests = make([][]e2eWireMessage, len(p.requests))
	copy(requests, p.requests)
	return requests, p.toolCalls, p.canceled, p.unauthorized
}

func (p *m6Provider) requestCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.requests)
}

// m6SessionUpdate is the subset of session/update payloads the demo inspects.
type m6SessionUpdate struct {
	SessionID string `json:"sessionId"`
	Update    struct {
		SessionUpdate string `json:"sessionUpdate"`
		ToolCallID    string `json:"toolCallId"`
		Title         string `json:"title"`
		Status        string `json:"status"`
		Content       struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"update"`
}

// m6AwaitPrompt reads frames until the JSON-RPC response for id arrives. Any
// request or notification is passed to handle first; that is where the editor
// answers session/request_permission and sends session/cancel.
func m6AwaitPrompt(t *testing.T, acp *acpProcess, id int, timeout time.Duration, handle func(acpWireFrame)) (acpWireFrame, []acpWireFrame) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var notifications []acpWireFrame
	for {
		frame := acp.nextFrame(t, time.Until(deadline))
		if frame.Method != "" {
			if handle != nil {
				handle(frame)
			}
			notifications = append(notifications, frame)
			continue
		}
		var got int
		if len(frame.ID) > 0 && json.Unmarshal(frame.ID, &got) == nil && got == id {
			return frame, notifications
		}
		notifications = append(notifications, frame)
	}
}

func m6PromptResult(t *testing.T, frame acpWireFrame) string {
	t.Helper()
	if frame.Error != nil {
		t.Fatalf("prompt failed: %+v", frame.Error)
	}
	var result struct {
		StopReason string `json:"stopReason"`
	}
	if err := json.Unmarshal(frame.Result, &result); err != nil {
		t.Fatalf("decode prompt result: %v", err)
	}
	return result.StopReason
}

func m6ContainsMessage(messages []e2eWireMessage, role, substring string) bool {
	for _, message := range messages {
		if message.Role == role && strings.Contains(message.Content, substring) {
			return true
		}
	}
	return false
}

func m6WaitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// m6UnixGet performs one GET against the runtime's Unix socket. The local
// transport is implicitly authenticated (filesystem permissions), which is how
// the web shell and ACP client reach the API.
func m6UnixGet(t *testing.T, socket, path string) (int, []byte) {
	t.Helper()
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			dialer := &net.Dialer{}
			return dialer.DialContext(ctx, "unix", socket)
		},
	}
	defer transport.CloseIdleConnections()
	httpClient := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	response, err := httpClient.Get("http://unix" + path)
	if err != nil {
		t.Fatalf("GET %s over %s: %v", path, socket, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return response.StatusCode, body
}

var m6EvictionsPattern = regexp.MustCompile(`evictions (\d+)`)

func m6Evictions(report localapi.HealthReport) int {
	for _, check := range report.Checks {
		if check.Name != "runtime" {
			continue
		}
		if matches := m6EvictionsPattern.FindStringSubmatch(check.Detail); len(matches) == 2 {
			count, _ := strconv.Atoi(matches[1])
			return count
		}
	}
	return 0
}

func m6WriteConfig(t *testing.T, home, workspace, providerURL string) {
	t.Helper()
	config := fmt.Sprintf(`config_version: 1
agent:
  workspace: %q
server:
  session_cache_size: 2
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
`, workspace, providerURL)
	writeE2EFile(t, filepath.Join(home, "config.yaml"), config, 0o600)
	writeE2EFile(t, filepath.Join(home, ".env"), "E2E_API_KEY="+e2eAPIKey+"\n", 0o600)
}

func TestM6GateDemo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("M6 gate demo uses a Unix socket and Unix signals")
	}
	if testing.Short() {
		t.Skip("M6 gate demo builds and runs the real binary")
	}

	home := t.TempDir()
	workspace := t.TempDir()
	socketDir, err := os.MkdirTemp("", "shelton-m6-")
	if err != nil {
		t.Fatalf("create socket dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	socket := filepath.Join(socketDir, "api.sock")

	provider := newM6Provider(t)
	m6WriteConfig(t, home, workspace, provider.URL)
	binary := buildE2EBinary(t)
	serve := startCrashServe(t, binary, home, socket)
	client := waitForCrashHealth(t, socket)
	ctx := context.Background()

	// --- Local API + Web chat surface -------------------------------------
	health, err := client.Health(ctx)
	if err != nil {
		t.Fatalf("Health() error = %v", err)
	}
	if !health.HasFeature(localapi.FeatureControlPlane) {
		t.Fatalf("health features = %v, want control_plane", health.Features)
	}
	resolvedWorkspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatalf("resolve workspace: %v", err)
	}
	if health.Workspace != resolvedWorkspace {
		t.Fatalf("health workspace = %q, want %q", health.Workspace, resolvedWorkspace)
	}

	streamCtx, streamCancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer streamCancel()
	stream, err := client.Subscribe(streamCtx, m6WebKey)
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer stream.Close()

	webRequestsBefore := provider.requestCount()
	command, err := client.Command(streamCtx, m6WebKey, m6WebPrompt, false)
	if err != nil {
		t.Fatalf("Command() error = %v", err)
	}
	if command.Outcome != localapi.CommandOutcomeMessage {
		t.Fatalf("command outcome = %q, want message", command.Outcome)
	}

	var webText strings.Builder
	webFinished := false
	for !webFinished {
		select {
		case event, ok := <-stream.Events():
			if !ok {
				t.Fatalf("event stream closed: %v", stream.Err())
			}
			switch event.Type {
			case model.EventModelDelta:
				webText.WriteString(event.Text)
			case model.EventTurnFinished:
				webFinished = true
			}
		case <-streamCtx.Done():
			t.Fatal("timed out waiting for the web turn")
		}
	}
	if !strings.Contains(webText.String(), "reply-") {
		t.Fatalf("web assistant text = %q", webText.String())
	}
	// A single /commands call must submit exactly one turn; the browser shell
	// no longer follows up with /messages.
	if got := provider.requestCount() - webRequestsBefore; got != 1 {
		t.Fatalf("web command produced %d provider requests, want 1", got)
	}
	m6WaitFor(t, 10*time.Second, "web history persistence", func() bool {
		history, err := client.Messages(ctx, m6WebKey, 20)
		if err != nil {
			return false
		}
		hasUser, hasReply := false, false
		for _, message := range history.Messages {
			if message.Role == string(model.RoleUser) && message.Text == m6WebPrompt {
				hasUser = true
			}
			if message.Role == string(model.RoleAssistant) && strings.Contains(message.Text, "reply-") {
				hasReply = true
			}
		}
		return hasUser && hasReply
	})
	// The browser tab closed: the actor is now idle and evictable. The deferred
	// Close below is a no-op after this call.
	stream.Close()

	// --- Gateway event cursor ---------------------------------------------
	eventsPath := "/local/gateway/events?session=" + url.QueryEscape(m6WebKey) + "&limit=100"
	status, body := m6UnixGet(t, socket, eventsPath)
	if status != http.StatusOK {
		t.Fatalf("gateway events status = %d body=%s", status, body)
	}
	var rawPage struct {
		Events  []map[string]json.RawMessage `json:"events"`
		Cursor  string                       `json:"cursor"`
		HasMore bool                         `json:"has_more"`
		Oldest  int64                        `json:"oldest_seq"`
		Latest  int64                        `json:"latest_seq"`
	}
	if err := json.Unmarshal(body, &rawPage); err != nil {
		t.Fatalf("decode gateway events: %v body=%s", err, body)
	}
	if len(rawPage.Events) == 0 {
		t.Fatalf("gateway events page is empty; body=%s", body)
	}
	allowed := map[string]bool{
		"seq": true, "event_id": true, "type": true, "channel": true,
		"session_key": true, "summary": true, "created_at": true,
	}
	for _, event := range rawPage.Events {
		for key := range event {
			if !allowed[key] {
				t.Fatalf("gateway event leaks field %q: %s", key, body)
			}
		}
	}
	if rawPage.Oldest <= 0 || rawPage.Latest < rawPage.Oldest {
		t.Fatalf("gateway event bounds = %d..%d", rawPage.Oldest, rawPage.Latest)
	}
	if !strings.HasPrefix(rawPage.Cursor, "evt_") {
		t.Fatalf("gateway event cursor = %q", rawPage.Cursor)
	}
	if page, err := client.GatewayEvents(ctx, m6WebKey, "", 100); err != nil || len(page.Events) == 0 {
		t.Fatalf("GatewayEvents() = %+v, %v", page, err)
	}

	// --- ACP bridge -------------------------------------------------------
	acp := startACPProcess(t, binary, home, socket)
	acp.request(t, 1, "initialize", map[string]any{"protocolVersion": 1})
	frame, _ := acp.response(t, 1, 20*time.Second)
	if frame.Error != nil {
		t.Fatalf("initialize error: %+v (stderr %s)", frame.Error, acp.stderr.String())
	}

	// Security guard rails: workspace must be the runtime workspace and ACP
	// does not accept client MCP servers.
	acp.request(t, 2, "session/new", map[string]any{"cwd": "relative", "mcpServers": []any{}})
	if frame, _ := acp.response(t, 2, 20*time.Second); frame.Error == nil {
		t.Fatal("session/new accepted a relative cwd")
	}
	otherWorkspace := t.TempDir()
	acp.request(t, 3, "session/new", map[string]any{"cwd": otherWorkspace, "mcpServers": []any{}})
	if frame, _ := acp.response(t, 3, 20*time.Second); frame.Error == nil {
		t.Fatal("session/new accepted a cwd outside the runtime workspace")
	}
	acp.request(t, 4, "session/new", map[string]any{
		"cwd":        workspace,
		"mcpServers": []any{map[string]any{"name": "untrusted", "command": "true"}},
	})
	if frame, _ := acp.response(t, 4, 20*time.Second); frame.Error == nil {
		t.Fatal("session/new accepted client MCP servers")
	}

	acp.request(t, 5, "session/new", map[string]any{"cwd": workspace, "mcpServers": []any{}})
	frame, _ = acp.response(t, 5, 20*time.Second)
	if frame.Error != nil {
		t.Fatalf("session/new error: %+v (stderr %s)", frame.Error, acp.stderr.String())
	}
	var created struct {
		SessionID string `json:"sessionId"`
		Meta      struct {
			SessionKey string `json:"shelton.sessionKey"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(frame.Result, &created); err != nil {
		t.Fatalf("decode session/new: %v", err)
	}
	if !strings.HasPrefix(created.SessionID, "acp_") || !strings.HasPrefix(created.Meta.SessionKey, "acp:local:") {
		t.Fatalf("session/new result = %+v", created)
	}
	// turn.finished reaches the editor before the actor's run loop flips back
	// to idle. The design requires the client to wait for idle (a prompt sent
	// immediately after end_turn may legitimately see -32000 busy), so each
	// follow-up prompt starts from an observed idle session.
	waitACPIdle := func(label string) {
		m6WaitFor(t, 10*time.Second, label, func() bool {
			statusCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			status, err := client.SessionStatus(statusCtx, created.Meta.SessionKey)
			if err != nil {
				return false
			}
			return status.State == "idle" && status.Queued == 0
		})
	}

	// ACP only accepts text prompt blocks.
	acp.request(t, 6, "session/prompt", map[string]any{
		"sessionId": created.SessionID,
		"prompt":    []map[string]any{{"type": "image", "mimeType": "image/png", "data": "AAAA"}},
	})
	if frame, _ := acp.response(t, 6, 20*time.Second); frame.Error == nil {
		t.Fatal("session/prompt accepted an image block")
	}

	// Turn 1: plain text over the resident runtime.
	acpRequestsBefore := provider.requestCount()
	acp.request(t, 7, "session/prompt", map[string]any{
		"sessionId": created.SessionID,
		"prompt":    []map[string]any{{"type": "text", "text": m6ACPPrompt1}},
	})
	frame, _ = acp.response(t, 7, 40*time.Second)
	if reason := m6PromptResult(t, frame); reason != "end_turn" {
		t.Fatalf("turn 1 stopReason = %q", reason)
	}
	if got := provider.requestCount() - acpRequestsBefore; got != 1 {
		t.Fatalf("ACP turn 1 produced %d provider requests, want 1", got)
	}

	// Force capacity eviction while the ACP request is no longer subscribed.
	// Each attempt acquires a fresh key, so every iteration exceeds the cap
	// once more and the least-recently-used idle actor is evicted.
	evictAttempt := 0
	m6WaitFor(t, 10*time.Second, "two LRU evictions", func() bool {
		evictAttempt++
		key := fmt.Sprintf("cli:local:m6-evict-%d", evictAttempt)
		statusCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := client.SessionStatus(statusCtx, key); err != nil {
			t.Fatalf("SessionStatus(%q) error = %v", key, err)
		}
		report, err := client.HealthReport(statusCtx)
		if err != nil {
			return false
		}
		return m6Evictions(report) >= 2
	})
	report, err := client.HealthReport(ctx)
	if err != nil {
		t.Fatalf("HealthReport() error = %v", err)
	}
	if evictions := m6Evictions(report); evictions < 2 {
		t.Fatalf("runtime evictions = %d, want >= 2", evictions)
	}
	for _, check := range report.Checks {
		if check.Name == "runtime" && !strings.Contains(check.Detail, "sessions 2/2") {
			t.Fatalf("runtime check = %q, want the cache at its limit", check.Detail)
		}
	}

	// Turn 2 runs on a reopened actor and still sees the persisted history.
	acp.request(t, 8, "session/prompt", map[string]any{
		"sessionId": created.SessionID,
		"prompt":    []map[string]any{{"type": "text", "text": m6ACPPrompt2}},
	})
	frame, _ = acp.response(t, 8, 40*time.Second)
	if reason := m6PromptResult(t, frame); reason != "end_turn" {
		t.Fatalf("turn 2 stopReason = %q", reason)
	}
	requests, _, _, _ := provider.snapshot()
	var turn2 []e2eWireMessage
	for _, request := range requests {
		if m6ContainsMessage(request, "user", m6ACPPrompt2) {
			turn2 = request
		}
	}
	if turn2 == nil {
		t.Fatal("provider never saw the second ACP turn")
	}
	if !m6ContainsMessage(turn2, "user", m6ACPPrompt1) ||
		!m6ContainsMessage(turn2, "assistant", "reply-") {
		t.Fatalf("reopened ACP history missing the first turn: %#v", turn2)
	}

	// Turn 3: terminal tool with an editor approval. The ACP bridge must relay
	// the approval as session/request_permission and apply allow_once.
	waitACPIdle("ACP session idle before the tool turn")
	acp.request(t, 9, "session/prompt", map[string]any{
		"sessionId": created.SessionID,
		"prompt":    []map[string]any{{"type": "text", "text": m6ACPTool}},
	})
	permissions := 0
	var toolText strings.Builder
	toolUpdates := 0
	frame, notifications := m6AwaitPrompt(t, acp, 9, 60*time.Second, func(notification acpWireFrame) {
		if notification.Method != "session/request_permission" {
			return
		}
		permissions++
		var request struct {
			SessionID string `json:"sessionId"`
			Options   []struct {
				OptionID string `json:"optionId"`
			} `json:"options"`
		}
		if err := json.Unmarshal(notification.Params, &request); err != nil {
			t.Fatalf("decode permission request: %v", err)
		}
		if request.SessionID != created.SessionID {
			t.Fatalf("permission sessionId = %q, want %q", request.SessionID, created.SessionID)
		}
		acp.send(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      notification.ID,
			"result": map[string]any{
				"outcome": map[string]any{"outcome": "selected", "optionId": "allow_once"},
			},
		})
	})
	if reason := m6PromptResult(t, frame); reason != "end_turn" {
		t.Fatalf("tool turn stopReason = %q", reason)
	}
	if permissions != 1 {
		t.Fatalf("permission requests = %d, want 1", permissions)
	}
	for _, notification := range notifications {
		if notification.Method != "session/update" {
			continue
		}
		var update m6SessionUpdate
		if err := json.Unmarshal(notification.Params, &update); err != nil {
			t.Fatalf("decode session/update: %v", err)
		}
		switch update.Update.SessionUpdate {
		case "agent_message_chunk":
			toolText.WriteString(update.Update.Content.Text)
		case "tool_call", "tool_call_update":
			toolUpdates++
		}
	}
	if toolUpdates == 0 {
		t.Fatal("tool turn produced no tool_call updates")
	}
	if !strings.Contains(toolText.String(), "tool-done") {
		t.Fatalf("tool turn assistant text = %q", toolText.String())
	}
	if _, toolCalls, _, _ := provider.snapshot(); toolCalls != 1 {
		t.Fatalf("provider tool calls = %d, want 1", toolCalls)
	}

	// Turn 4: cancel through session/cancel.
	waitACPIdle("ACP session idle before the cancel turn")
	acp.request(t, 10, "session/prompt", map[string]any{
		"sessionId": created.SessionID,
		"prompt":    []map[string]any{{"type": "text", "text": m6ACPSlow}},
	})
	cancelSent := false
	frame, _ = m6AwaitPrompt(t, acp, 10, 60*time.Second, func(notification acpWireFrame) {
		if notification.Method != "session/update" || cancelSent {
			return
		}
		var update m6SessionUpdate
		if err := json.Unmarshal(notification.Params, &update); err != nil {
			return
		}
		if update.Update.SessionUpdate == "agent_message_chunk" &&
			strings.Contains(update.Update.Content.Text, "working-") {
			cancelSent = true
			acp.send(t, map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/cancel",
				"params":  map[string]any{"sessionId": created.SessionID},
			})
		}
	})
	if !cancelSent {
		t.Fatalf("never saw the streaming chunk before cancelling (response error=%+v)", frame.Error)
	}
	if reason := m6PromptResult(t, frame); reason != "cancelled" {
		t.Fatalf("cancel stopReason = %q, want cancelled", reason)
	}
	m6WaitFor(t, 10*time.Second, "provider cancellation", func() bool {
		_, _, canceled, _ := provider.snapshot()
		return canceled >= 1
	})

	// The web session was evicted above; reading it back reopens the actor
	// from SQLite without losing history.
	reopened, err := client.Messages(ctx, m6WebKey, 20)
	if err != nil {
		t.Fatalf("Messages(web) after eviction error = %v", err)
	}
	foundWebHistory := false
	for _, message := range reopened.Messages {
		if message.Role == string(model.RoleUser) && message.Text == m6WebPrompt {
			foundWebHistory = true
		}
	}
	if !foundWebHistory {
		t.Fatalf("web history lost after eviction: %#v", reopened.Messages)
	}

	// ACP stdout carries protocol only; stderr must not leak prompts or keys.
	if strings.Contains(acp.stderr.String(), m6ACPPrompt1) || strings.Contains(acp.stderr.String(), e2eAPIKey) {
		t.Fatalf("ACP stderr leaked prompt or API key: %s", acp.stderr.String())
	}
	if _, _, _, unauthorized := provider.snapshot(); unauthorized != 0 {
		t.Fatalf("provider saw %d unauthorized requests", unauthorized)
	}
	if err := acp.shutdown(); err != nil {
		t.Fatalf("acp exited with %v; stderr: %s", err, acp.stderr.String())
	}
	if err := serve.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal serve: %v", err)
	}
	if code, waitErr := waitCrashProcess(t, serve); waitErr != nil || code != 0 {
		t.Fatalf("serve exit = code %d err %v; stderr: %s", code, waitErr, serve.stderr.String())
	}

	// --- Zero migration: doctor, backup, restore, schema ------------------
	latest, err := sqlite.LatestSchemaVersion()
	if err != nil {
		t.Fatalf("LatestSchemaVersion() error = %v", err)
	}
	if latest < 5 {
		t.Fatalf("latest schema = %d, want at least 5", latest)
	}

	doctorRun := runE2EBinary(t, binary, home, "", "doctor", "--home", home, "--json")
	if doctorRun.code != 0 {
		t.Fatalf("doctor exit = %d\nstdout:\n%s\nstderr:\n%s", doctorRun.code, doctorRun.stdout, doctorRun.stderr)
	}
	var doctorReport app.DoctorReport
	if err := json.Unmarshal([]byte(doctorRun.stdout), &doctorReport); err != nil {
		t.Fatalf("decode doctor report: %v\n%s", err, doctorRun.stdout)
	}
	if doctorReport.HasErrors() {
		t.Fatalf("doctor reported errors: %+v", doctorReport.Checks)
	}
	schemaCurrent := false
	for _, check := range doctorReport.Checks {
		if check.Name == "migrations" && strings.Contains(check.Detail, fmt.Sprintf("schema %d is current", latest)) {
			schemaCurrent = true
		}
	}
	if !schemaCurrent {
		t.Fatalf("doctor migrations check does not report current schema: %+v", doctorReport.Checks)
	}

	archive := filepath.Join(t.TempDir(), "m6-backup.tar.gz")
	backupRun := runE2EBinary(t, binary, home, "", "backup", "--home", home, "--out", archive, "--json")
	if backupRun.code != 0 {
		t.Fatalf("backup exit = %d\nstdout:\n%s\nstderr:\n%s", backupRun.code, backupRun.stdout, backupRun.stderr)
	}
	var backupResult app.BackupResult
	if err := json.Unmarshal([]byte(backupRun.stdout), &backupResult); err != nil {
		t.Fatalf("decode backup result: %v\n%s", err, backupRun.stdout)
	}
	if backupResult.SchemaVersion != latest {
		t.Fatalf("backup schema = %d, want %d", backupResult.SchemaVersion, latest)
	}

	restoreRun := runE2EBinary(t, binary, home, "", "restore", "--home", home, "--from", archive, "--yes", "--json")
	if restoreRun.code != 0 {
		t.Fatalf("restore exit = %d\nstdout:\n%s\nstderr:\n%s", restoreRun.code, restoreRun.stdout, restoreRun.stderr)
	}
	var restoreResult app.RestoreResult
	if err := json.Unmarshal([]byte(restoreRun.stdout), &restoreResult); err != nil {
		t.Fatalf("decode restore result: %v\n%s", err, restoreRun.stdout)
	}
	if restoreResult.SchemaVersion != latest {
		t.Fatalf("restored schema = %d, want %d", restoreResult.SchemaVersion, latest)
	}

	searchRun := runE2EBinary(t, binary, home, "", "session", "search", m6ACPPrompt1, "--home", home, "--json")
	if searchRun.code != 0 {
		t.Fatalf("session search exit = %d\nstdout:\n%s\nstderr:\n%s", searchRun.code, searchRun.stdout, searchRun.stderr)
	}
	var searchResult model.SessionSearchResult
	if err := json.Unmarshal([]byte(searchRun.stdout), &searchResult); err != nil {
		t.Fatalf("decode session search: %v\n%s", err, searchRun.stdout)
	}
	foundAfterRestore := false
	for _, hit := range searchResult.Hits {
		if strings.Contains(hit.Message.Text(), m6ACPPrompt1) {
			foundAfterRestore = true
		}
	}
	if !foundAfterRestore {
		t.Fatalf("restored profile lost the ACP turn: %+v", searchResult.Hits)
	}

	doctorRun = runE2EBinary(t, binary, home, "", "doctor", "--home", home, "--json")
	if doctorRun.code != 0 {
		t.Fatalf("doctor after restore exit = %d\nstdout:\n%s\nstderr:\n%s", doctorRun.code, doctorRun.stdout, doctorRun.stderr)
	}
}

// TestM6VersionInterop is a hook for the gate script: when SHELTON_M6_V11_BIN
// points at a v1.1 binary, this test creates a profile with the current binary,
// then opens it with v1.1 (doctor and session search). The script builds v1.1
// from the release tag; the test skips when the variable is unset so
// `make check` stays hermetic.
func TestM6VersionInterop(t *testing.T) {
	skipInteropForSchema(t)
	v11 := strings.TrimSpace(os.Getenv("SHELTON_M6_V11_BIN"))
	if v11 == "" {
		t.Skip("SHELTON_M6_V11_BIN not set")
	}
	home := t.TempDir()
	workspace := t.TempDir()
	provider := newM6Provider(t)
	// v1.1 has a strict config decoder, so the interop profile must not use
	// v1.2-only keys (for example server.session_cache_size). No migration was
	// added in v1.2, so the database itself is interchangeable.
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
`, workspace, provider.URL)
	writeE2EFile(t, filepath.Join(home, "config.yaml"), config, 0o600)
	writeE2EFile(t, filepath.Join(home, ".env"), "E2E_API_KEY="+e2eAPIKey+"\n", 0o600)

	current := buildE2EBinary(t)
	const interopPrompt = "remember the number 42"
	run := runE2EBinary(t, current, home, interopPrompt+"\n", "chat", "-q", "--home", home)
	if run.code != 0 {
		t.Fatalf("current chat exit = %d\nstdout:\n%s\nstderr:\n%s", run.code, run.stdout, run.stderr)
	}

	doctorRun := runE2EBinary(t, v11, home, "", "doctor", "--home", home, "--json")
	if doctorRun.code != 0 {
		t.Fatalf("v1.1 doctor exit = %d\nstdout:\n%s\nstderr:\n%s", doctorRun.code, doctorRun.stdout, doctorRun.stderr)
	}
	var report app.DoctorReport
	if err := json.Unmarshal([]byte(doctorRun.stdout), &report); err != nil {
		t.Fatalf("decode v1.1 doctor report: %v\n%s", err, doctorRun.stdout)
	}
	if report.HasErrors() {
		t.Fatalf("v1.1 doctor reported errors on the v1.2 profile: %+v", report.Checks)
	}
	schemaCurrent := false
	for _, check := range report.Checks {
		if check.Name == "migrations" && strings.Contains(check.Detail, "schema 6 is current") {
			schemaCurrent = true
		}
	}
	if !schemaCurrent {
		t.Fatalf("v1.1 doctor does not see current schema: %+v", report.Checks)
	}

	searchRun := runE2EBinary(t, v11, home, "", "session", "search", interopPrompt, "--home", home, "--json")
	if searchRun.code != 0 {
		t.Fatalf("v1.1 search exit = %d\nstdout:\n%s\nstderr:\n%s", searchRun.code, searchRun.stdout, searchRun.stderr)
	}
	var searchResult model.SessionSearchResult
	if err := json.Unmarshal([]byte(searchRun.stdout), &searchResult); err != nil {
		t.Fatalf("decode v1.1 search: %v\n%s", err, searchRun.stdout)
	}
	found := false
	for _, hit := range searchResult.Hits {
		if strings.Contains(hit.Message.Text(), interopPrompt) {
			found = true
		}
	}
	if !found {
		t.Fatalf("v1.1 could not read the v1.2 message: %+v", searchResult.Hits)
	}
}
