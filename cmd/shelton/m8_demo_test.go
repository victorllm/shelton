package main

// M8 gate demo: one real `serve` process (loopback TCP + bearer token), a
// scripted provider and the webhook gateway exercise the v1.4 continuity
// surface without external services.
//
//	Read-only       `session list/search/show` work while serve holds the
//	                profile lock and never write to the database.
//	Attach resume   `attach --resume` resolves a persisted session id and
//	                `/model`, `/skills reload` and `/memory` run through the
//	                shared command plane.
//	Model switch    `/model` persists to the active segment and survives a
//	                serve restart; the next provider request uses it.
//	Private-only    external group chats are rejected for /memory, /skills,
//	                /skills reload and /model while private chats pass.
//	Online delete   dry-run is zero-write, subscribers conflict, the real
//	                cascade clears transcript/FTS and a new message creates a
//	                new session.
//	Gateway SSE     bearer auth, replay, follow, reset and a redacted
//	                projection.
//	Titles          deterministic fallback once per conversation, visible in
//	                session list/show and the Dashboard.
//	Zero migration  schema still v5; a v1.3.0 binary opens the same profile.
//
// Everything runs on a temporary home/workspace and loopback listeners.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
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
)

const (
	m8Key          = "cli:local:m8-gate"
	m8DeleteKey    = "cli:local:m8-delete"
	m8Secret       = "m8-demo-webhook-secret-0123456789"
	m8TitlePrompt  = "m8 title seed"
	m8SecondPrompt = "m8 second turn"
	m8ModelPrompt  = "m8 model turn"
	m8OtherModel   = "local/other-model"
	m8DeleteMarker = "m8-delete-marker"
	m8GroupKey     = "gw:webhook:group:m8group"
)

// m8Request is one provider request captured by the fake server.
type m8Request struct {
	model    string
	messages []e2eWireMessage
}

// m8Provider scripts a plain text answer for every request and records the
// requested model so the gate can observe /model taking effect.
type m8Provider struct {
	*httptest.Server

	mu       sync.Mutex
	requests []m8Request
}

func newM8Provider(t *testing.T) *m8Provider {
	t.Helper()
	provider := &m8Provider{}
	provider.Server = httptest.NewServer(http.HandlerFunc(provider.handle))
	t.Cleanup(provider.Server.Close)
	return provider
}

func (p *m8Provider) handle(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+e2eAPIKey {
		http.Error(w, "missing test API key", http.StatusUnauthorized)
		return
	}
	var wire struct {
		Model    string           `json:"model"`
		Messages []e2eWireMessage `json:"messages"`
		Stream   bool             `json:"stream"`
	}
	if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
		http.Error(w, "bad request body", http.StatusBadRequest)
		return
	}
	p.mu.Lock()
	p.requests = append(p.requests, m8Request{model: wire.Model, messages: wire.Messages})
	index := len(p.requests)
	p.mu.Unlock()
	writeM8Response(w, wire.Stream, fmt.Sprintf("m8-reply-%d", index))
}

func (p *m8Provider) lastModel() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.requests) == 0 {
		return ""
	}
	return p.requests[len(p.requests)-1].model
}

func writeM8Response(w http.ResponseWriter, stream bool, content string) {
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		body, _ := json.Marshal(map[string]any{
			"id":    "chatcmpl-m8",
			"model": "test-model",
			"choices": []any{map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": content},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{
				"prompt_tokens": 20, "completion_tokens": 5, "total_tokens": 25,
			},
		})
		_, _ = w.Write(body)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	flusher := w.(http.Flusher)
	payload, _ := json.Marshal(map[string]any{
		"choices": []any{map[string]any{
			"index": 0,
			"delta": map[string]any{"role": "assistant", "content": content},
		}},
	})
	fmt.Fprintf(w, "data: %s\n\n", payload)
	flusher.Flush()
	fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
	fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":20,\"completion_tokens\":5,\"total_tokens\":25}}\n\n")
	fmt.Fprint(w, "data: [DONE]\n\n")
	flusher.Flush()
}

type m8Callback struct {
	ChatID    string `json:"chat_id"`
	Text      string `json:"text"`
	Signature bool
}

// m8WriteConfig writes a v1.4 profile with the webhook gateway enabled and one
// private and one group route. The control plane stays on its default (true).
func m8WriteConfig(t *testing.T, home, workspace, providerURL, webhookAddr, callbackBase string) {
	t.Helper()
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
server:
  session_cache_size: 8
gateway:
  enabled: true
  webhook:
    enabled: true
    listen: %q
    shared_secret_env: WEBHOOK_SECRET
    routes:
      - path: /hooks/private
        chat_id: m8private
        chat_type: private
        callback_url: %q
      - path: /hooks/group
        chat_id: m8group
        chat_type: group
        callback_url: %q
logging:
  level: warn
  format: text
  file: '${SHELTON_HOME}/logs/shelton.log'
`, providerURL, workspace, webhookAddr, callbackBase+"/private", callbackBase+"/group")
	writeE2EFile(t, filepath.Join(home, "config.yaml"), config, 0o600)
	writeE2EFile(t, filepath.Join(home, ".env"),
		"E2E_API_KEY="+e2eAPIKey+"\nWEBHOOK_SECRET="+m8Secret+"\n", 0o600)
}

func m8PostWebhook(t *testing.T, addr, route, messageID, text string) {
	t.Helper()
	body := fmt.Sprintf(`{"message_id":%q,"text":%q}`, messageID, text)
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	signature := signM2Request(m8Secret, timestamp, route, []byte(body))
	request, err := http.NewRequest(http.MethodPost, "http://"+addr+route, strings.NewReader(body))
	if err != nil {
		t.Fatalf("build webhook request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Shelton-Timestamp", timestamp)
	request.Header.Set("X-Shelton-Signature", "sha256="+signature)
	response, err := (&http.Client{Timeout: 10 * time.Second}).Do(request)
	if err != nil {
		t.Fatalf("webhook request %s: %v", route, err)
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("webhook status for %s = %d, want 202", route, response.StatusCode)
	}
}

func m8WaitCallback(t *testing.T, callbacks <-chan m8Callback, chatID string, timeout time.Duration) m8Callback {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case callback := <-callbacks:
			if callback.ChatID != chatID {
				continue
			}
			return callback
		case <-timer.C:
			t.Fatalf("timed out waiting for a webhook callback for %s", chatID)
			return m8Callback{}
		}
	}
}

func m8Client(t *testing.T, baseURL, token string) *localapi.Client {
	t.Helper()
	client, err := localapi.NewTCPClient(baseURL, token)
	if err != nil {
		t.Fatalf("new TCP client: %v", err)
	}
	return client
}

func m8SubmitTurn(t *testing.T, client *localapi.Client, stream *localapi.Subscription,
	key, prompt string) m7TurnResult {
	t.Helper()
	response, err := client.Command(context.Background(), key, prompt, false)
	if err != nil {
		t.Fatalf("Command(%q) error = %v", prompt, err)
	}
	if response.Outcome != localapi.CommandOutcomeMessage {
		t.Fatalf("Command(%q) outcome = %q", prompt, response.Outcome)
	}
	return m7AwaitTurn(t, stream, 60*time.Second)
}

func m8SessionList(t *testing.T, binary, home string) model.SessionListResult {
	t.Helper()
	run := runE2EBinary(t, binary, home, "", "session", "list", "--limit", "200", "--json", "--home", home)
	if run.code != 0 {
		t.Fatalf("session list exit = %d\nstdout:\n%s\nstderr:\n%s", run.code, run.stdout, run.stderr)
	}
	var listed model.SessionListResult
	if err := json.Unmarshal([]byte(run.stdout), &listed); err != nil {
		t.Fatalf("decode session list: %v\n%s", err, run.stdout)
	}
	return listed
}

func m8FindSession(list model.SessionListResult, id string) *model.SessionSummary {
	for i := range list.Sessions {
		if list.Sessions[i].ID == id {
			return &list.Sessions[i]
		}
	}
	return nil
}

func m8Search(t *testing.T, binary, home, query string) model.SessionSearchResult {
	t.Helper()
	run := runE2EBinary(t, binary, home, "", "session", "search", query, "--home", home, "--json")
	if run.code != 0 {
		t.Fatalf("session search exit = %d\nstdout:\n%s\nstderr:\n%s", run.code, run.stdout, run.stderr)
	}
	var result model.SessionSearchResult
	if err := json.Unmarshal([]byte(run.stdout), &result); err != nil {
		t.Fatalf("decode session search: %v\n%s", err, run.stdout)
	}
	return result
}

// m8GatewayEvents fetches the REST projection page, which the SSE stream shares.
func m8GatewayEvents(t *testing.T, client *localapi.Client, key string) localapi.GatewayEventPage {
	t.Helper()
	page, err := client.GatewayEvents(context.Background(), key, "", 100)
	if err != nil {
		t.Fatalf("GatewayEvents(%q) error = %v", key, err)
	}
	return page
}

// m8SSEFrame is one parsed `id`/`event`/`data` frame.
type m8SSEFrame struct {
	ID    int64
	Event string
	Data  string
}

// m8OpenStream opens the SSE endpoint with a bounded context. The caller must
// close the body; the context deadline also unblocks a stuck read.
func m8OpenStream(t *testing.T, baseURL, token, key, cursor string) *http.Response {
	t.Helper()
	query := "session=" + url.QueryEscape(key)
	if cursor != "" {
		query += "&cursor=" + url.QueryEscape(cursor)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet,
		baseURL+"/local/gateway/events/stream?"+query, nil)
	if err != nil {
		cancel()
		t.Fatalf("build SSE request: %v", err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		cancel()
		t.Fatalf("open SSE stream: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		cancel()
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		t.Fatalf("SSE status = %d body=%s", response.StatusCode, body)
	}
	t.Cleanup(func() {
		_ = response.Body.Close()
		cancel()
	})
	return response
}

func m8ReadFrame(t *testing.T, reader *bufio.Reader) m8SSEFrame {
	t.Helper()
	frame := m8SSEFrame{}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read SSE frame: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if frame.Event != "" || frame.Data != "" {
				return frame
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, _ := strings.Cut(line, ": ")
		switch field {
		case "id":
			seq, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("SSE id %q is not a sequence: %v", value, err)
			}
			frame.ID = seq
		case "event":
			frame.Event = value
		case "data":
			frame.Data = value
		}
	}
}

// m8ReadGatewayEvent returns the next gateway.event frame for key. Frames for
// other sessions (or reset frames) are skipped.
func m8ReadGatewayEvent(t *testing.T, reader *bufio.Reader, key string) localapi.GatewayEvent {
	t.Helper()
	for {
		frame := m8ReadFrame(t, reader)
		if frame.Event == "reset" {
			t.Fatalf("unexpected reset frame: %s", frame.Data)
		}
		if frame.Event != "gateway.event" {
			t.Fatalf("unexpected SSE event %q", frame.Event)
		}
		var event localapi.GatewayEvent
		if err := json.Unmarshal([]byte(frame.Data), &event); err != nil {
			t.Fatalf("decode gateway event: %v\n%s", err, frame.Data)
		}
		if event.SessionKey != key {
			continue
		}
		if frame.ID != event.Seq {
			t.Fatalf("SSE id %d != event seq %d", frame.ID, event.Seq)
		}
		return event
	}
}

func TestM8GateDemo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("M8 gate demo uses loopback TCP listeners and Unix signals")
	}
	if testing.Short() {
		t.Skip("M8 gate demo builds and runs the real binary")
	}

	home := t.TempDir()
	workspace := t.TempDir()
	provider := newM8Provider(t)
	webhookAddr := freeLoopbackAddr(t)
	callbacks := make(chan m8Callback, 64)
	callbackServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read body", http.StatusBadRequest)
			return
		}
		signatureOK := verifyM2Signature(m8Secret, r.Header.Get("X-Shelton-Timestamp"),
			r.URL.RequestURI(), body, r.Header.Get("X-Shelton-Signature"))
		var payload struct {
			ChatID string `json:"chat_id"`
			Text   string `json:"text"`
		}
		_ = json.Unmarshal(body, &payload)
		callbacks <- m8Callback{ChatID: payload.ChatID, Text: payload.Text, Signature: signatureOK}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"message_id":"m8-callback-ok"}`)
	}))
	t.Cleanup(callbackServer.Close)
	m8WriteConfig(t, home, workspace, provider.URL, webhookAddr, callbackServer.URL)

	binary := buildE2EBinary(t)
	serve, baseURL, token := startM7Serve(t, binary, home)
	client := m8Client(t, baseURL, token)
	waitTCP(t, webhookAddr, 15*time.Second)

	streamCtx, streamCancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer streamCancel()
	stream, err := client.Subscribe(streamCtx, m8Key)
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer stream.Close()
	initialStatus, err := client.SessionStatus(context.Background(), m8Key)
	if err != nil {
		t.Fatalf("SessionStatus() error = %v", err)
	}
	m8StableID := initialStatus.SessionID

	// --- First turn and the deterministic title ---------------------------
	if turn := m8SubmitTurn(t, client, stream, m8Key, m8TitlePrompt); !strings.Contains(turn.text, "m8-reply") {
		t.Fatalf("first turn text = %q", turn.text)
	}
	m7WaitFor(t, 15*time.Second, "conversation title", func() bool {
		summary := m8FindSession(m8SessionList(t, binary, home), m8StableID)
		return summary != nil && summary.Title == m8TitlePrompt
	})
	listed := m8SessionList(t, binary, home)
	mainSession := m8FindSession(listed, m8StableID)
	if mainSession == nil {
		t.Fatalf("session list does not include %s: %+v", m8StableID, listed.Sessions)
	}
	if mainSession.ID == "" {
		t.Fatalf("session list returned an empty session id: %+v", mainSession)
	}

	// --- A second turn never overwrites the title -------------------------
	m8SubmitTurn(t, client, stream, m8Key, m8SecondPrompt)
	if summary := m8FindSession(m8SessionList(t, binary, home), m8StableID); summary == nil ||
		summary.Title != m8TitlePrompt {
		t.Fatalf("title changed after the second turn: %+v", summary)
	}

	// --- Read-only list/show/search while serve holds the lock ------------
	show := runE2EBinary(t, binary, home, "", "session", "show", mainSession.ID, "--json", "--home", home)
	if show.code != 0 {
		t.Fatalf("session show exit = %d\nstdout:\n%s\nstderr:\n%s", show.code, show.stdout, show.stderr)
	}
	var detail model.SessionDetail
	if err := json.Unmarshal([]byte(show.stdout), &detail); err != nil {
		t.Fatalf("decode session show: %v\n%s", err, show.stdout)
	}
	if detail.Conversation.Title != m8TitlePrompt {
		t.Fatalf("session show title = %q, want %q", detail.Conversation.Title, m8TitlePrompt)
	}
	if hits := m8Search(t, binary, home, m8TitlePrompt); len(hits.Hits) == 0 {
		t.Fatalf("session search found nothing while serve is running")
	}

	// --- Dashboard shows the conversation title ---------------------------
	dashboardRequest, err := http.NewRequest(http.MethodGet, baseURL+"/local/dashboard/sessions?limit=50", nil)
	if err != nil {
		t.Fatalf("build dashboard request: %v", err)
	}
	dashboardRequest.Header.Set("Authorization", "Bearer "+token)
	dashboardResponse, err := (&http.Client{Timeout: 10 * time.Second}).Do(dashboardRequest)
	if err != nil {
		t.Fatalf("GET dashboard sessions: %v", err)
	}
	dashboardBody, err := io.ReadAll(dashboardResponse.Body)
	_ = dashboardResponse.Body.Close()
	if err != nil || dashboardResponse.StatusCode != http.StatusOK {
		t.Fatalf("dashboard sessions status = %d err=%v body=%s",
			dashboardResponse.StatusCode, err, dashboardBody)
	}
	var rows []struct {
		ID                string `json:"id"`
		ConversationTitle string `json:"conversation_title"`
		SessionKey        string `json:"session_key"`
	}
	if err := json.Unmarshal(dashboardBody, &rows); err != nil {
		t.Fatalf("decode dashboard sessions: %v\n%s", err, dashboardBody)
	}
	dashboardTitle := ""
	for _, row := range rows {
		if row.SessionKey == m8Key || row.ID == mainSession.ID {
			dashboardTitle = row.ConversationTitle
		}
	}
	if dashboardTitle != m8TitlePrompt {
		t.Fatalf("dashboard conversation_title = %q, want %q\n%s", dashboardTitle, m8TitlePrompt, dashboardBody)
	}

	// --- attach --resume and the shared command plane ---------------------
	attach := runE2EBinary(t, binary, home,
		"/status\n/model\n/model "+m8OtherModel+"\n/skills reload\n/memory\n/exit\n",
		"attach", "--server", baseURL, "--token", token, "--resume", mainSession.ID, "--home", home)
	if attach.code != 0 {
		t.Fatalf("attach exit = %d\nstdout:\n%s\nstderr:\n%s", attach.code, attach.stdout, attach.stderr)
	}
	for _, needle := range []string{
		"session: " + m8Key,
		"model: local/test-model",
		"model: " + m8OtherModel,
		"skills reloaded",
		"chars (",
	} {
		if !strings.Contains(attach.stdout, needle) {
			t.Fatalf("attach output is missing %q:\nstdout:\n%s\nstderr:\n%s",
				needle, attach.stdout, attach.stderr)
		}
	}

	// The next turn must use the switched model.
	m8SubmitTurn(t, client, stream, m8Key, m8ModelPrompt)
	if got := provider.lastModel(); got != "other-model" {
		t.Fatalf("provider model after /model = %q, want other-model", got)
	}

	// --- Webhook group/private command policy -----------------------------
	for index, command := range []string{"/memory", "/skills", "/skills reload", "/model"} {
		m8PostWebhook(t, webhookAddr, "/hooks/group",
			fmt.Sprintf("m8-group-%d", index), command)
		callback := m8WaitCallback(t, callbacks, "m8group", 20*time.Second)
		if !callback.Signature {
			t.Fatalf("group callback signature did not verify for %s", command)
		}
		if !strings.Contains(callback.Text, "only available in private chats") {
			t.Fatalf("group %s reply = %q, want the private-only rejection", command, callback.Text)
		}
	}
	m8PostWebhook(t, webhookAddr, "/hooks/private", "m8-private-memory", "/memory")
	if callback := m8WaitCallback(t, callbacks, "m8private", 20*time.Second); !callback.Signature ||
		!strings.Contains(callback.Text, "chars (") {
		t.Fatalf("private /memory callback = %+v", callback)
	}
	m8PostWebhook(t, webhookAddr, "/hooks/private", "m8-private-model", "/model")
	if callback := m8WaitCallback(t, callbacks, "m8private", 20*time.Second); !callback.Signature ||
		!strings.Contains(callback.Text, "model: local/test-model") {
		t.Fatalf("private /model callback = %+v", callback)
	}

	// --- Gateway event SSE: auth, replay, follow and reset -----------------
	anonymous, err := (&http.Client{Timeout: 10 * time.Second}).Get(
		baseURL + "/local/gateway/events/stream?session=" + url.QueryEscape(m8GroupKey))
	if err != nil {
		t.Fatalf("anonymous SSE request: %v", err)
	}
	_ = anonymous.Body.Close()
	if anonymous.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous SSE status = %d, want 401", anonymous.StatusCode)
	}

	replay := m8OpenStream(t, baseURL, token, m8GroupKey, "")
	replayEvent := m8ReadGatewayEvent(t, bufio.NewReader(replay.Body), m8GroupKey)
	_ = replay.Body.Close()
	if replayEvent.Type == "" || replayEvent.Channel == "" {
		t.Fatalf("replayed gateway event is incomplete: %+v", replayEvent)
	}
	if !strings.Contains(replayEvent.SessionKey, "webhook") {
		t.Fatalf("replayed event session key = %q", replayEvent.SessionKey)
	}
	if strings.Contains(replayEvent.Summary, "/memory") {
		t.Fatalf("replayed event summary leaks command text: %+v", replayEvent)
	}

	page := m8GatewayEvents(t, client, m8GroupKey)
	follow := m8OpenStream(t, baseURL, token, m8GroupKey, page.Cursor)
	followReader := bufio.NewReader(follow.Body)
	m8PostWebhook(t, webhookAddr, "/hooks/group", "m8-group-follow", "/status")
	followEvent := m8ReadGatewayEvent(t, followReader, m8GroupKey)
	for followEvent.Seq <= page.LatestSeq {
		followEvent = m8ReadGatewayEvent(t, followReader, m8GroupKey)
	}
	_ = follow.Body.Close()
	if callback := m8WaitCallback(t, callbacks, "m8group", 20*time.Second); !callback.Signature {
		t.Fatalf("follow-up group callback signature did not verify")
	}

	reset := m8OpenStream(t, baseURL, token, m8GroupKey, "evt_999999")
	resetFrame := m8ReadFrame(t, bufio.NewReader(reset.Body))
	_ = reset.Body.Close()
	if resetFrame.Event != "reset" {
		t.Fatalf("ahead cursor produced %q, want reset", resetFrame.Event)
	}
	var resetData struct {
		OldestSeq int64 `json:"oldest_seq"`
		LatestSeq int64 `json:"latest_seq"`
	}
	if err := json.Unmarshal([]byte(resetFrame.Data), &resetData); err != nil || resetData.LatestSeq == 0 {
		t.Fatalf("reset frame = %q (err %v)", resetFrame.Data, err)
	}

	// --- Restart: /model persists on the active segment -------------------
	if err := serve.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("SIGTERM serve: %v", err)
	}
	if code, waitErr := waitCrashProcess(t, serve); waitErr != nil || code != 0 {
		t.Fatalf("serve exit = %d err=%v\nstderr:\n%s", code, waitErr, serve.stderr)
	}
	// The token file survives the process; remove it so the helper waits for
	// the replacement token instead of reusing the old one.
	if err := os.Remove(filepath.Join(home, "run", "api.token")); err != nil && !os.IsNotExist(err) {
		t.Fatalf("remove stale token: %v", err)
	}
	serve, baseURL, token = startM7Serve(t, binary, home)
	client = m8Client(t, baseURL, token)
	status, err := client.SessionStatus(context.Background(), m8Key)
	if err != nil {
		t.Fatalf("SessionStatus after restart: %v", err)
	}
	if status.Model != m8OtherModel {
		t.Fatalf("model after restart = %q, want %q", status.Model, m8OtherModel)
	}
	resumed := runE2EBinary(t, binary, home, "/model\n/exit\n",
		"attach", "--server", baseURL, "--token", token, "--resume", mainSession.ID, "--home", home)
	if resumed.code != 0 || !strings.Contains(resumed.stdout, "model: "+m8OtherModel) {
		t.Fatalf("attach after restart = %d\nstdout:\n%s\nstderr:\n%s",
			resumed.code, resumed.stdout, resumed.stderr)
	}

	// --- Online delete: dry-run, subscriber conflict, cascade -------------
	deleteCtx, deleteCancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer deleteCancel()
	deleteStream, err := client.Subscribe(deleteCtx, m8DeleteKey)
	if err != nil {
		t.Fatalf("Subscribe(%s) error = %v", m8DeleteKey, err)
	}
	m8SubmitTurn(t, client, deleteStream, m8DeleteKey, m8DeleteMarker)
	deleteStream.Close()

	oldStatus, err := client.SessionStatus(context.Background(), m8DeleteKey)
	if err != nil {
		t.Fatalf("SessionStatus(%s) error = %v", m8DeleteKey, err)
	}
	var dry localapi.SessionDeleteResult
	var dryErr error
	dryDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(dryDeadline) {
		dry, dryErr = client.DeleteSession(context.Background(), m8DeleteKey,
			localapi.SessionDeleteRequest{DryRun: true})
		if dryErr == nil {
			break
		}
		var apiErr *localapi.APIError
		if !errors.As(dryErr, &apiErr) || apiErr.StatusCode != http.StatusConflict {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if dryErr != nil {
		t.Fatalf("DeleteSession(dry-run) error = %v", dryErr)
	}
	if !dry.DryRun || dry.Deleted || dry.Counts.Messages == 0 {
		t.Fatalf("dry-run result = %+v", dry)
	}
	if hits := m8Search(t, binary, home, m8DeleteMarker); len(hits.Hits) == 0 {
		t.Fatalf("session search lost the marker after the dry-run")
	}

	subscriber, err := client.Subscribe(context.Background(), m8DeleteKey)
	if err != nil {
		t.Fatalf("Subscribe(%s) error = %v", m8DeleteKey, err)
	}
	conflicted := false
	conflictDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(conflictDeadline) {
		_, err := client.DeleteSession(context.Background(), m8DeleteKey,
			localapi.SessionDeleteRequest{Confirm: true})
		if err == nil {
			t.Fatalf("delete succeeded while a subscriber was attached")
		}
		var apiErr *localapi.APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict {
			conflicted = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !conflicted {
		t.Fatalf("delete with a subscriber never returned 409")
	}
	subscriber.Close()

	var deleted localapi.SessionDeleteResult
	deleteDeadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deleteDeadline) {
		deleted, err = client.DeleteSession(context.Background(), m8DeleteKey,
			localapi.SessionDeleteRequest{Confirm: true})
		if err == nil {
			break
		}
		var apiErr *localapi.APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusConflict {
			t.Fatalf("DeleteSession(confirm) error = %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("DeleteSession(confirm) never succeeded: %v", err)
	}
	if !deleted.Deleted || deleted.DryRun || deleted.Counts != dry.Counts {
		t.Fatalf("delete result = %+v, dry-run = %+v", deleted, dry)
	}
	if hits := m8Search(t, binary, home, m8DeleteMarker); len(hits.Hits) != 0 {
		t.Fatalf("FTS still returns deleted messages: %+v", hits.Hits)
	}

	afterStream, err := client.Subscribe(deleteCtx, m8DeleteKey)
	if err != nil {
		t.Fatalf("Subscribe(%s) after delete error = %v", m8DeleteKey, err)
	}
	m8SubmitTurn(t, client, afterStream, m8DeleteKey, "m8-delete-after")
	afterStream.Close()
	newStatus, err := client.SessionStatus(context.Background(), m8DeleteKey)
	if err != nil {
		t.Fatalf("SessionStatus(%s) after delete error = %v", m8DeleteKey, err)
	}
	if newStatus.SessionID == "" || newStatus.SessionID == oldStatus.SessionID {
		t.Fatalf("new session id = %q, old = %q", newStatus.SessionID, oldStatus.SessionID)
	}

	// --- Graceful shutdown, audit and zero migration ----------------------
	if err := serve.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("SIGTERM serve: %v", err)
	}
	if code, waitErr := waitCrashProcess(t, serve); waitErr != nil || code != 0 {
		t.Fatalf("serve exit = %d err=%v\nstderr:\n%s", code, waitErr, serve.stderr)
	}

	audit := m7AuditText(t, home)
	for _, needle := range []string{
		`"type":"session.model.changed"`,
		`"type":"session.deleted"`,
	} {
		if !strings.Contains(audit, needle) {
			t.Fatalf("audit trail missing %s:\n%s", needle, audit)
		}
	}
	for _, secret := range []string{m8TitlePrompt, m8SecondPrompt, m8DeleteMarker} {
		if strings.Contains(audit, secret) {
			t.Fatalf("audit trail contains prompt text %q:\n%s", secret, audit)
		}
	}

	doctor := runE2EBinary(t, binary, home, "", "doctor", "--home", home, "--json")
	if doctor.code != 0 {
		t.Fatalf("doctor exit = %d\nstdout:\n%s\nstderr:\n%s", doctor.code, doctor.stdout, doctor.stderr)
	}
	var report app.DoctorReport
	if err := json.Unmarshal([]byte(doctor.stdout), &report); err != nil {
		t.Fatalf("decode doctor report: %v\n%s", err, doctor.stdout)
	}
	if report.HasErrors() {
		t.Fatalf("doctor reported errors after the M8 demo: %+v", report.Checks)
	}
	schemaCurrent := false
	for _, check := range report.Checks {
		if check.Name == "migrations" && strings.Contains(check.Detail, "schema 8 is current") {
			schemaCurrent = true
		}
	}
	if !schemaCurrent {
		t.Fatalf("doctor does not report current schema: %+v", report.Checks)
	}
}

// TestM8VersionInterop verifies that v1.3.0 can open a v1.4 profile (titles are
// metadata it ignores) and that backup/restore keeps working with schema 5. The
// gate script builds the release tag and sets the env var; the test skips when
// it is unset so `make check` stays hermetic.
func TestM8VersionInterop(t *testing.T) {
	skipInteropForSchema(t)
	v13 := strings.TrimSpace(os.Getenv("SHELTON_M8_V13_BIN"))
	if v13 == "" {
		t.Skip("SHELTON_M8_V13_BIN not set")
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
	const marker = "interop marker m8 041"
	run := runE2EBinary(t, current, home, marker+"\n/exit\n", "chat", "--home", home)
	if run.code != 0 {
		t.Fatalf("current chat exit = %d\nstdout:\n%s\nstderr:\n%s", run.code, run.stdout, run.stderr)
	}

	doctor := runE2EBinary(t, v13, home, "", "doctor", "--home", home, "--json")
	if doctor.code != 0 {
		t.Fatalf("v1.3 doctor exit = %d\nstdout:\n%s\nstderr:\n%s", doctor.code, doctor.stdout, doctor.stderr)
	}
	var report app.DoctorReport
	if err := json.Unmarshal([]byte(doctor.stdout), &report); err != nil {
		t.Fatalf("decode v1.3 doctor report: %v\n%s", err, doctor.stdout)
	}
	if report.HasErrors() {
		t.Fatalf("v1.3 doctor reported errors on the v1.4 profile: %+v", report.Checks)
	}
	schemaCurrent := false
	for _, check := range report.Checks {
		if check.Name == "migrations" && strings.Contains(check.Detail, "schema 6 is current") {
			schemaCurrent = true
		}
	}
	if !schemaCurrent {
		t.Fatalf("v1.3 doctor does not see current schema: %+v", report.Checks)
	}

	search := runE2EBinary(t, v13, home, "", "session", "search", marker, "--home", home, "--json")
	if search.code != 0 {
		t.Fatalf("v1.3 search exit = %d\nstdout:\n%s\nstderr:\n%s", search.code, search.stdout, search.stderr)
	}
	var result model.SessionSearchResult
	if err := json.Unmarshal([]byte(search.stdout), &result); err != nil {
		t.Fatalf("decode v1.3 search: %v\n%s", err, search.stdout)
	}
	if len(result.Hits) == 0 {
		t.Fatalf("v1.3 could not read the v1.4 message: %+v", result.Hits)
	}

	// v1.3 ignores the title metadata: its session list must still decode.
	list := runE2EBinary(t, v13, home, "", "session", "list", "--json", "--home", home)
	if list.code != 0 {
		t.Fatalf("v1.3 session list exit = %d\nstdout:\n%s\nstderr:\n%s", list.code, list.stdout, list.stderr)
	}

	archive := filepath.Join(t.TempDir(), "v13-backup.tar.gz")
	backup := runE2EBinary(t, v13, home, "", "backup", "--home", home, "--out", archive, "--json")
	if backup.code != 0 {
		t.Fatalf("v1.3 backup exit = %d\nstdout:\n%s\nstderr:\n%s", backup.code, backup.stdout, backup.stderr)
	}
	if info, err := os.Stat(archive); err != nil || info.Size() == 0 {
		t.Fatalf("v1.3 backup archive missing or empty: %v", err)
	}

	restore := runE2EBinary(t, current, home, "", "restore", "--from", archive, "--yes", "--json", "--home", home)
	if restore.code != 0 {
		t.Fatalf("v1.4 restore exit = %d\nstdout:\n%s\nstderr:\n%s", restore.code, restore.stdout, restore.stderr)
	}
	afterRestore := runE2EBinary(t, current, home, "", "session", "search", marker, "--home", home, "--json")
	if afterRestore.code != 0 {
		t.Fatalf("search after restore exit = %d\nstdout:\n%s\nstderr:\n%s",
			afterRestore.code, afterRestore.stdout, afterRestore.stderr)
	}
	var restored model.SessionSearchResult
	if err := json.Unmarshal([]byte(afterRestore.stdout), &restored); err != nil {
		t.Fatalf("decode search after restore: %v\n%s", err, afterRestore.stdout)
	}
	if len(restored.Hits) == 0 {
		t.Fatalf("restored profile lost the message: %+v", restored.Hits)
	}
}
