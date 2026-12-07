package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

type wireMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type fakeChatServer struct {
	*httptest.Server
	mu        sync.Mutex
	requests  [][]wireMessage
	models    []string
	toolNames [][]string
}

func newFakeChatServer(t *testing.T) *fakeChatServer {
	t.Helper()
	fake := &fakeChatServer{}
	fake.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read body", http.StatusBadRequest)
			return
		}
		var wire struct {
			Model    string        `json:"model"`
			Messages []wireMessage `json:"messages"`
			Tools    []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(body, &wire); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		names := make([]string, 0, len(wire.Tools))
		for _, item := range wire.Tools {
			names = append(names, item.Function.Name)
		}

		fake.mu.Lock()
		fake.requests = append(fake.requests, wire.Messages)
		fake.models = append(fake.models, wire.Model)
		fake.toolNames = append(fake.toolNames, names)
		index := len(fake.requests)
		fake.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{
			"id": "chatcmpl-%d",
			"model": "test-model",
			"choices": [{"index": 0, "message": {"role": "assistant", "content": "reply-%d"}, "finish_reason": "stop"}],
			"usage": {"prompt_tokens": 5, "completion_tokens": 2, "total_tokens": 7}
		}`, index, index)
	}))
	t.Cleanup(fake.Server.Close)
	return fake
}

func (f *fakeChatServer) captured() [][]wireMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]wireMessage, len(f.requests))
	copy(out, f.requests)
	return out
}

func (f *fakeChatServer) capturedToolNames() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]string, len(f.toolNames))
	for index := range f.toolNames {
		out[index] = append([]string(nil), f.toolNames[index]...)
	}
	return out
}

func (f *fakeChatServer) capturedModels() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.models))
	copy(out, f.models)
	return out
}

func conversationOnly(messages []wireMessage) []wireMessage {
	out := make([]wireMessage, 0, len(messages))
	for _, message := range messages {
		if message.Role == "user" || message.Role == "assistant" {
			out = append(out, message)
		}
	}
	return out
}

func writeChatConfig(t *testing.T, home, baseURL string) {
	t.Helper()
	content := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: %q
`, baseURL)
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

func writeChatConfigWithWeb(t *testing.T, home, baseURL string, enabled bool) {
	t.Helper()
	content := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: %q
web:
  enabled: %t
  search:
    provider: searxng
    base_url: http://127.0.0.1:1
`, baseURL, enabled)
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

// writeChatConfigWithControlPlane writes the minimal chat config and sets the
// v1.1 gateway switch explicitly. The rollback test uses enabled=false to keep
// the v1.0 slash-command path under test after the release default flipped.
func writeChatConfigWithControlPlane(t *testing.T, home, baseURL string, enabled bool) {
	t.Helper()
	content := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: %q
gateway:
  control_plane:
    enabled: %t
`, baseURL, enabled)
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

func openChatStore(t *testing.T, home string) *sqlite.Store {
	t.Helper()
	store, err := sqlite.Open(context.Background(), filepath.Join(home, "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestChatOneShotPersistsTurnAndUsage(t *testing.T) {
	home := t.TempDir()
	server := newFakeChatServer(t)
	writeChatConfig(t, home, server.URL)

	var out, errOut bytes.Buffer
	result, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		OneShot: true,
		Version: "test",
		In:      strings.NewReader("hello there"),
		Out:     &out,
		Err:     &errOut,
	})
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	if result.Turns != 1 || result.SessionID == "" {
		t.Fatalf("result = %#v", result)
	}
	if !strings.Contains(out.String(), "reply-1") {
		t.Errorf("stdout = %q, want assistant reply", out.String())
	}
	if !strings.Contains(errOut.String(), "session: "+result.SessionID) {
		t.Errorf("stderr = %q, want session id", errOut.String())
	}
	if !strings.Contains(errOut.String(), "usage: input=5 output=2") {
		t.Errorf("stderr = %q, want usage", errOut.String())
	}

	requests := server.captured()
	if len(requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(requests))
	}
	conversation := conversationOnly(requests[0])
	if len(conversation) != 1 || conversation[0].Role != "user" || conversation[0].Content != "hello there" {
		t.Errorf("request conversation = %#v", conversation)
	}

	store := openChatStore(t, home)
	session, err := store.GetSession(context.Background(), result.SessionID)
	if err != nil {
		t.Fatalf("GetSession() error = %v", err)
	}
	if session.MessageCount != 2 {
		t.Errorf("message count = %d, want 2", session.MessageCount)
	}
	if session.Usage.InputTokens != 5 || session.Usage.OutputTokens != 2 {
		t.Errorf("session usage = %#v", session.Usage)
	}

	messages, err := store.Messages(context.Background(), result.SessionID)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if len(messages) != 2 || messages[0].Text() != "hello there" || messages[1].Text() != "reply-1" {
		t.Fatalf("messages = %#v", messages)
	}
}

func TestChatWebToolsFollowConfig(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("enabled=%t", enabled), func(t *testing.T) {
			home := t.TempDir()
			server := newFakeChatServer(t)
			writeChatConfigWithWeb(t, home, server.URL, enabled)
			var out, errOut bytes.Buffer
			if _, err := Chat(context.Background(), ChatOptions{
				Home: home, OneShot: true, Version: "test",
				In: strings.NewReader("hello"), Out: &out, Err: &errOut,
			}); err != nil {
				t.Fatalf("Chat: %v", err)
			}
			captured := server.capturedToolNames()
			if len(captured) != 1 {
				t.Fatalf("tool snapshots = %d, want 1", len(captured))
			}
			names := make(map[string]bool, len(captured[0]))
			for _, name := range captured[0] {
				names[name] = true
			}
			if enabled {
				if !names["web_extract"] || !names["web_search"] {
					t.Fatalf("enabled web tools missing: %v", captured[0])
				}
			} else if names["web_extract"] || names["web_search"] {
				t.Fatalf("disabled web tools were registered: %v", captured[0])
			}
		})
	}
}

func TestChatOneShotStreamsDeltasWithoutDuplicatingFinalText(t *testing.T) {
	home := t.TempDir()
	var streamMu sync.Mutex
	streamRequests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var wire struct {
			Stream bool `json:"stream"`
		}
		if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		if !wire.Stream {
			http.Error(w, "expected a streaming request", http.StatusBadRequest)
			return
		}
		streamMu.Lock()
		streamRequests++
		streamMu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hel\"}}]}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"lo\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer server.Close()
	writeChatConfig(t, home, server.URL)

	var out, errOut bytes.Buffer
	result, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		OneShot: true,
		Version: "test",
		In:      strings.NewReader("hello there"),
		Out:     &out,
		Err:     &errOut,
	})
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	streamMu.Lock()
	requests := streamRequests
	streamMu.Unlock()
	if requests != 1 {
		t.Errorf("streaming requests = %d, want 1", requests)
	}
	if got := out.String(); got != "hello\n" {
		t.Errorf("stdout = %q, want exactly the streamed answer", got)
	}
	if !strings.Contains(errOut.String(), "usage: input=5 output=2") {
		t.Errorf("stderr = %q, want usage", errOut.String())
	}

	store := openChatStore(t, home)
	messages, err := store.Messages(context.Background(), result.SessionID)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if len(messages) != 2 || messages[1].Text() != "hello" {
		t.Fatalf("persisted messages = %#v, want user + hello", messages)
	}
}

func TestChatResumeRestoresHistory(t *testing.T) {
	home := t.TempDir()
	server := newFakeChatServer(t)
	writeChatConfig(t, home, server.URL)

	first, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		OneShot: true,
		Version: "test",
		In:      strings.NewReader("first message"),
		Out:     io.Discard,
		Err:     io.Discard,
	})
	if err != nil {
		t.Fatalf("first Chat() error = %v", err)
	}

	var out bytes.Buffer
	second, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		Resume:  first.SessionID,
		OneShot: true,
		Version: "test",
		In:      strings.NewReader("second message"),
		Out:     &out,
		Err:     io.Discard,
	})
	if err != nil {
		t.Fatalf("resumed Chat() error = %v", err)
	}
	if second.SessionID != first.SessionID {
		t.Errorf("resumed session = %q, want %q", second.SessionID, first.SessionID)
	}
	if !strings.Contains(out.String(), "reply-2") {
		t.Errorf("stdout = %q, want second reply", out.String())
	}

	requests := server.captured()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
	conversation := conversationOnly(requests[1])
	want := []string{"first message", "reply-1", "second message"}
	if len(conversation) != len(want) {
		t.Fatalf("resumed request conversation = %#v, want %d messages", conversation, len(want))
	}
	for i, text := range want {
		if conversation[i].Content != text {
			t.Errorf("message[%d] = %q, want %q", i, conversation[i].Content, text)
		}
	}

	store := openChatStore(t, home)
	messages, err := store.Messages(context.Background(), first.SessionID)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if len(messages) != 4 {
		t.Fatalf("persisted messages = %d, want 4", len(messages))
	}
	wantTexts := []string{"first message", "reply-1", "second message", "reply-2"}
	for i, text := range wantTexts {
		if messages[i].Text() != text {
			t.Errorf("persisted message[%d] = %q, want %q", i, messages[i].Text(), text)
		}
	}
	session, err := store.GetSession(context.Background(), first.SessionID)
	if err != nil {
		t.Fatalf("GetSession() error = %v", err)
	}
	if session.MessageCount != 4 || session.Usage.InputTokens != 10 || session.Usage.OutputTokens != 4 {
		t.Errorf("session = count %d usage %#v", session.MessageCount, session.Usage)
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(data)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func waitForOutput(t *testing.T, buffer *syncBuffer, substr string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if strings.Contains(buffer.String(), substr) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %q in output: %q", substr, buffer.String())
}

func TestChatInteractiveSlashCommands(t *testing.T) {
	home := t.TempDir()
	server := newFakeChatServer(t)
	writeChatConfig(t, home, server.URL)

	input := strings.Join([]string{
		"first turn",
		"/help",
		"/unknown-command",
		"/new",
		"second turn",
		"/compact",
		"/exit",
		"",
	}, "\n")

	var out, errOut bytes.Buffer
	result, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		Version: "test",
		In:      strings.NewReader(input),
		Out:     &out,
		Err:     &errOut,
	})
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	if result.Turns != 2 {
		t.Errorf("turns = %d, want 2 (one per session)", result.Turns)
	}
	if !strings.Contains(out.String(), "Shelton commands:") || !strings.Contains(out.String(), "/compact") {
		t.Errorf("stdout missing /help output: %q", out.String())
	}
	if !strings.Contains(out.String(), "nothing to compact") {
		t.Errorf("stdout missing /compact no-op message: %q", out.String())
	}
	if !strings.Contains(errOut.String(), "Unknown command /unknown-command.") {
		t.Errorf("stderr missing unknown command hint: %q", errOut.String())
	}
	if !strings.Contains(errOut.String(), "usage: input=5 output=2") {
		t.Errorf("stderr missing usage: %q", errOut.String())
	}

	sessionRE := regexp.MustCompile(`session: (sess-[0-9a-f]+)`)
	matches := sessionRE.FindAllStringSubmatch(out.String(), -1)
	if len(matches) != 2 {
		t.Fatalf("session banners = %v, want 2", matches)
	}
	firstSession := matches[0][1]
	if result.SessionID != matches[1][1] {
		t.Errorf("final session = %q, want %q", result.SessionID, matches[1][1])
	}
	if firstSession == result.SessionID {
		t.Fatal("/new did not switch sessions")
	}

	store := openChatStore(t, home)
	for _, sessionID := range []string{firstSession, result.SessionID} {
		messages, err := store.Messages(context.Background(), sessionID)
		if err != nil {
			t.Fatalf("Messages(%s) error = %v", sessionID, err)
		}
		if len(messages) != 2 {
			t.Errorf("session %s has %d messages, want 2", sessionID, len(messages))
		}
	}
	if requests := server.captured(); len(requests) != 2 {
		t.Errorf("provider requests = %d, want 2 (slash commands must not call the model)", len(requests))
	}
}

// TestChatLegacyRollbackSlashCommands pins the v1.0 rollback path: with
// gateway.control_plane.enabled=false standalone chat keeps its original slash
// parser and messages, independent of the v1.1 release default.
func TestChatLegacyRollbackSlashCommands(t *testing.T) {
	home := t.TempDir()
	server := newFakeChatServer(t)
	writeChatConfigWithControlPlane(t, home, server.URL, false)

	input := strings.Join([]string{
		"/help",
		"/definitely-not-a-command",
		"/exit",
	}, "\n") + "\n"

	var out, errOut bytes.Buffer
	result, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		Version: "test",
		In:      strings.NewReader(input),
		Out:     &out,
		Err:     &errOut,
	})
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	if result.Turns != 0 {
		t.Errorf("turns = %d, want 0", result.Turns)
	}
	if !strings.Contains(out.String(), "Commands:") || strings.Contains(out.String(), "Shelton commands:") {
		t.Errorf("stdout = %q, want the v1.0 help text", out.String())
	}
	if !strings.Contains(errOut.String(), `unknown command "/definitely-not-a-command"`) {
		t.Errorf("stderr = %q, want the v1.0 unknown-command text", errOut.String())
	}
	if requests := server.captured(); len(requests) != 0 {
		t.Errorf("provider requests = %d, want 0", len(requests))
	}
}

func TestChatRejectsLockedProfile(t *testing.T) {
	home := t.TempDir()
	server := newFakeChatServer(t)
	writeChatConfig(t, home, server.URL)

	paths := config.Paths{BaseHome: home, HomeDir: home, Profile: "default"}
	lock, err := acquireProfileLock(paths, "other-process")
	if err != nil {
		t.Fatalf("acquire lock: %v", err)
	}
	defer func() { _ = lock.Close() }()

	_, err = Chat(context.Background(), ChatOptions{
		Home:    home,
		OneShot: true,
		In:      strings.NewReader("hello"),
		Out:     io.Discard,
		Err:     io.Discard,
	})
	if !model.IsCode(err, model.CodeConflict) {
		t.Fatalf("Chat() error = %v, want conflict", err)
	}
	if requests := server.captured(); len(requests) != 0 {
		t.Errorf("provider requests = %d, want 0 while the profile is locked", len(requests))
	}
}

func TestChatRequiresConfiguredModel(t *testing.T) {
	home := t.TempDir()
	_, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		OneShot: true,
		In:      strings.NewReader("hello"),
		Out:     io.Discard,
		Err:     io.Discard,
	})
	if !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("Chat() error = %v, want invalid input", err)
	}
	if !strings.Contains(err.Error(), "model.default") {
		t.Errorf("error = %v, want actionable model.default hint", err)
	}
}

func TestChatOneShotRejectsEmptyInput(t *testing.T) {
	home := t.TempDir()
	server := newFakeChatServer(t)
	writeChatConfig(t, home, server.URL)

	_, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		OneShot: true,
		In:      strings.NewReader("  \n"),
		Out:     io.Discard,
		Err:     io.Discard,
	})
	if !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("Chat() error = %v, want invalid input", err)
	}
	if !strings.Contains(err.Error(), "no input") {
		t.Errorf("error = %v, want no-input hint", err)
	}
	if requests := server.captured(); len(requests) != 0 {
		t.Errorf("provider requests = %d, want 0", len(requests))
	}
}

func TestChatPropagatesProviderError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":{"message":"upstream exploded"}}`)
	}))
	defer server.Close()

	home := t.TempDir()
	writeChatConfig(t, home, server.URL)
	var errOut bytes.Buffer
	_, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		OneShot: true,
		Version: "test",
		In:      strings.NewReader("hello"),
		Out:     io.Discard,
		Err:     &errOut,
	})
	if !model.IsCode(err, model.CodeProvider) {
		t.Fatalf("Chat() error = %v, want provider error", err)
	}
	if !strings.Contains(err.Error(), "upstream exploded") {
		t.Errorf("error = %v, want provider detail", err)
	}
	if !strings.Contains(errOut.String(), "session: ") {
		t.Errorf("stderr = %q, want the session id even after a failed turn", errOut.String())
	}
}

func TestChatCancellationReturnsCanceled(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(started) })
		<-release
	}))
	defer server.Close()
	defer close(release)

	home := t.TempDir()
	writeChatConfig(t, home, server.URL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	type outcome struct {
		result ChatResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := Chat(ctx, ChatOptions{
			Home:    home,
			OneShot: true,
			Version: "test",
			In:      strings.NewReader("cancel me"),
			Out:     io.Discard,
			Err:     io.Discard,
		})
		done <- outcome{result: result, err: err}
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("provider request did not start")
	}
	cancel()

	var got outcome
	select {
	case got = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Chat did not return after cancellation")
	}
	if !model.IsCode(got.err, model.CodeCanceled) {
		t.Fatalf("Chat() error = %v, want canceled", got.err)
	}

	store := openChatStore(t, home)
	messages, err := store.Messages(context.Background(), got.result.SessionID)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if len(messages) != 1 || messages[0].Role != model.RoleUser || messages[0].Text() != "cancel me" {
		t.Fatalf("persisted messages = %#v, want the interrupted user message", messages)
	}
}

type blockingReader struct {
	started chan struct{}
	release chan struct{}
}

func (r *blockingReader) Read(p []byte) (int, error) {
	close(r.started)
	<-r.release
	return 0, io.EOF
}

func TestChatCancellationDuringInput(t *testing.T) {
	home := t.TempDir()
	server := newFakeChatServer(t)
	writeChatConfig(t, home, server.URL)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reader := &blockingReader{started: make(chan struct{}), release: make(chan struct{})}
	defer close(reader.release)

	done := make(chan error, 1)
	go func() {
		_, err := Chat(ctx, ChatOptions{
			Home:    home,
			OneShot: true,
			Version: "test",
			In:      reader,
			Out:     io.Discard,
			Err:     io.Discard,
		})
		done <- err
	}()

	select {
	case <-reader.started:
	case <-time.After(5 * time.Second):
		t.Fatal("stdin read did not start")
	}
	cancel()

	select {
	case err := <-done:
		if !model.IsCode(err, model.CodeCanceled) {
			t.Fatalf("Chat() error = %v, want canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Chat did not return after cancellation")
	}
	if requests := server.captured(); len(requests) != 0 {
		t.Errorf("provider requests = %d, want 0", len(requests))
	}
}

func TestChatResumeMissingSession(t *testing.T) {
	home := t.TempDir()
	server := newFakeChatServer(t)
	writeChatConfig(t, home, server.URL)

	_, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		Resume:  "sess-does-not-exist",
		OneShot: true,
		In:      strings.NewReader("hello"),
		Out:     io.Discard,
		Err:     io.Discard,
	})
	if !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("Chat() error = %v, want not found", err)
	}
	if requests := server.captured(); len(requests) != 0 {
		t.Errorf("provider requests = %d, want 0", len(requests))
	}
}

func TestChatInjectsMemoryFilesIntoNewSession(t *testing.T) {
	home := t.TempDir()
	server := newFakeChatServer(t)
	writeChatConfig(t, home, server.URL)

	memoriesDir := filepath.Join(home, "memories")
	if err := os.MkdirAll(memoriesDir, 0o700); err != nil {
		t.Fatalf("mkdir memories: %v", err)
	}
	if err := os.WriteFile(filepath.Join(memoriesDir, "MEMORY.md"), []byte(
		"User's project is a Go service at ~/code/api.\n§\n"+
			"Staging SSH uses port 2222 and key ~/.ssh/staging_ed25519.\n"), 0o600); err != nil {
		t.Fatalf("write MEMORY.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(memoriesDir, "USER.md"),
		[]byte("Prefers concise answers.\n"), 0o600); err != nil {
		t.Fatalf("write USER.md: %v", err)
	}

	var out, errOut bytes.Buffer
	result, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		OneShot: true,
		Version: "test",
		In:      strings.NewReader("hello"),
		Out:     &out,
		Err:     &errOut,
	})
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	if result.Turns != 1 {
		t.Fatalf("result = %#v", result)
	}

	requests := server.captured()
	if len(requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(requests))
	}
	var system string
	for _, message := range requests[0] {
		if message.Role == "system" {
			system = message.Content
			break
		}
	}
	if system == "" {
		t.Fatal("request has no system message")
	}
	for _, want := range []string{
		"MEMORY (your personal notes)",
		"User's project is a Go service at ~/code/api.",
		"Staging SSH uses port 2222 and key ~/.ssh/staging_ed25519.",
		"USER PROFILE",
		"Prefers concise answers.",
	} {
		if !strings.Contains(system, want) {
			t.Errorf("system prompt is missing %q", want)
		}
	}
}

func writeLocalSkill(t *testing.T, home, name, description, body string) {
	t.Helper()
	dir := filepath.Join(home, "skills", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir skill: %v", err)
	}
	content := "---\nname: " + name + "\ndescription: " + description + "\n---\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o600); err != nil {
		t.Fatalf("write skill: %v", err)
	}
}

func systemMessage(t *testing.T, messages []wireMessage) string {
	t.Helper()
	for _, message := range messages {
		if message.Role == "system" {
			return message.Content
		}
	}
	t.Fatal("request has no system message")
	return ""
}

func TestChatInjectsSkillIndexAndExpandsSlashCommand(t *testing.T) {
	home := t.TempDir()
	server := newFakeChatServer(t)
	writeChatConfig(t, home, server.URL)
	writeLocalSkill(t, home, "review", "Review code changes", "## Procedure\nRead the diff.")

	first, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		OneShot: true,
		Version: "test",
		In:      strings.NewReader("hello"),
		Out:     io.Discard,
		Err:     io.Discard,
	})
	if err != nil {
		t.Fatalf("first Chat() error = %v", err)
	}
	requests := server.captured()
	if len(requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(requests))
	}
	system := systemMessage(t, requests[0])
	for _, want := range []string{"Available skills", "- review: Review code changes"} {
		if !strings.Contains(system, want) {
			t.Errorf("system prompt is missing %q", want)
		}
	}
	if strings.Contains(system, "Read the diff.") {
		t.Fatal("system prompt contains the skill body instead of only the index")
	}

	second, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		Resume:  first.SessionID,
		OneShot: true,
		Version: "test",
		In:      strings.NewReader("/review check auth"),
		Out:     io.Discard,
		Err:     io.Discard,
	})
	if err != nil {
		t.Fatalf("second Chat() error = %v", err)
	}
	if second.SessionID != first.SessionID {
		t.Fatalf("session = %q, want %q", second.SessionID, first.SessionID)
	}
	requests = server.captured()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
	if got := systemMessage(t, requests[1]); got != system {
		t.Fatalf("slash command changed the system prompt")
	}
	conversation := conversationOnly(requests[1])
	last := conversation[len(conversation)-1]
	for _, want := range []string{
		`<skill name="review">`,
		"## Procedure",
		"Read the diff.",
		"User arguments: check auth",
	} {
		if !strings.Contains(last.Content, want) {
			t.Errorf("expanded user message is missing %q: %q", want, last.Content)
		}
	}

	store := openChatStore(t, home)
	messages, err := store.Messages(context.Background(), first.SessionID)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if got := messages[len(messages)-2].Text(); got != last.Content {
		t.Errorf("persisted user message = %q, want the expanded skill text", got)
	}
}

func TestChatInteractiveSlashSkill(t *testing.T) {
	home := t.TempDir()
	server := newFakeChatServer(t)
	writeChatConfig(t, home, server.URL)
	writeLocalSkill(t, home, "review", "Review code changes", "## Procedure\nRead the diff.")

	input := strings.Join([]string{"/review check auth", "/exit", ""}, "\n")
	var out bytes.Buffer
	result, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		Version: "test",
		In:      strings.NewReader(input),
		Out:     &out,
		Err:     io.Discard,
	})
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	if result.Turns != 1 {
		t.Fatalf("turns = %d, want 1", result.Turns)
	}
	if !strings.Contains(out.String(), "reply-1") {
		t.Errorf("stdout = %q", out.String())
	}
	requests := server.captured()
	if len(requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(requests))
	}
	conversation := conversationOnly(requests[0])
	if len(conversation) != 1 || !strings.Contains(conversation[0].Content, "User arguments: check auth") {
		t.Fatalf("conversation = %#v", conversation)
	}
}

func TestChatNewSkillAppearsInNextSessionIndex(t *testing.T) {
	home := t.TempDir()
	server := newFakeChatServer(t)
	writeChatConfig(t, home, server.URL)

	if _, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		OneShot: true,
		Version: "test",
		In:      strings.NewReader("first"),
		Out:     io.Discard,
		Err:     io.Discard,
	}); err != nil {
		t.Fatalf("first Chat() error = %v", err)
	}
	requests := server.captured()
	if len(requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(requests))
	}
	if system := systemMessage(t, requests[0]); strings.Contains(system, "Available skills") {
		t.Fatalf("empty skills directory produced an index: %q", system)
	}

	writeLocalSkill(t, home, "fresh", "Freshly added skill", "# Fresh")

	if _, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		OneShot: true,
		Version: "test",
		In:      strings.NewReader("second"),
		Out:     io.Discard,
		Err:     io.Discard,
	}); err != nil {
		t.Fatalf("second Chat() error = %v", err)
	}
	requests = server.captured()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
	if system := systemMessage(t, requests[1]); !strings.Contains(system, "- fresh: Freshly added skill") {
		t.Fatalf("new session is missing the new skill: %q", system)
	}
}

func TestResolveChatSessionFollowsCompressedSegment(t *testing.T) {
	ctx := context.Background()
	store := openChatStore(t, t.TempDir())
	parentID, err := newChatSession(ctx, store, "test-model")
	if err != nil {
		t.Fatalf("newChatSession() error = %v", err)
	}
	parent, err := store.GetSession(ctx, parentID)
	if err != nil {
		t.Fatalf("GetSession(parent) error = %v", err)
	}
	childID := "sess-compressed-child"
	if _, err := store.CompactSession(ctx, parentID, model.Session{
		ID:              childID,
		ConversationID:  parent.ConversationID,
		ParentSessionID: parentID,
		Source:          model.SourceCLI,
		Status:          model.SessionActive,
	}, []model.Message{model.UserMessage("recent goal")}); err != nil {
		t.Fatalf("CompactSession() error = %v", err)
	}

	resolved, resumed, err := resolveChatSession(ctx, store, parentID, "test-model")
	if err != nil {
		t.Fatalf("resolveChatSession() error = %v", err)
	}
	if resolved != childID || !resumed {
		t.Fatalf("resolved = %q resumed=%v, want %q/true", resolved, resumed, childID)
	}
}
