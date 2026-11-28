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
	"strings"
	"sync"
	"testing"
	"time"
)

func writeChatConfigWithWorkspace(t *testing.T, home, baseURL, workspace string) {
	t.Helper()
	content := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: %q
agent:
  workspace: %q
`, baseURL, workspace)
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

func writeAppSkill(t *testing.T, home, name, description, body string) string {
	t.Helper()
	dir := filepath.Join(home, "skills", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir skill: %v", err)
	}
	content := fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n%s\n", name, description, body)
	path := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write skill: %v", err)
	}
	return path
}

func writeAppMemory(t *testing.T, home, file, content string) {
	t.Helper()
	dir := filepath.Join(home, "memories")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir memories: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", file, err)
	}
}

func TestChatInteractiveApprovalDoesNotBlockActor(t *testing.T) {
	home := t.TempDir()
	workspace := t.TempDir()
	notes := filepath.Join(workspace, "notes.txt")
	if err := os.WriteFile(notes, []byte("private notes"), 0o644); err != nil {
		t.Fatalf("write notes: %v", err)
	}

	var mu sync.Mutex
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		index := requests
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if index == 1 {
			fmt.Fprint(w, `{
				"choices": [{"index": 0, "message": {
					"role": "assistant",
					"tool_calls": [{"id": "call-chmod", "type": "function",
						"function": {"name": "terminal", "arguments": "{\"command\":\"chmod 600 notes.txt\"}"}}]
				}, "finish_reason": "tool_calls"}]
			}`)
			return
		}
		fmt.Fprint(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"approved and done"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	writeChatConfigWithWorkspace(t, home, server.URL, workspace)

	input, writer := io.Pipe()
	defer func() { _ = writer.Close() }()
	var out, errOut syncBuffer
	done := startAsyncChat(t, home, input, &out, &errOut)

	if _, err := io.WriteString(writer, "make notes private\n"); err != nil {
		t.Fatalf("write input: %v", err)
	}
	waitForOutput(t, &errOut, "approval required:", 5*time.Second)
	waitForOutput(t, &errOut, "command: chmod 600 notes.txt", 5*time.Second)

	// /status must run while the terminal tool is blocked on approval.
	if _, err := io.WriteString(writer, "/status\n"); err != nil {
		t.Fatalf("write status: %v", err)
	}
	waitForOutput(t, &out, "state: running", 5*time.Second)
	waitForOutput(t, &out, "pending approvals: 1", 5*time.Second)

	// Idle-only commands must be rejected without disturbing the turn.
	if _, err := io.WriteString(writer, "/model local/other-model\n"); err != nil {
		t.Fatalf("write model: %v", err)
	}
	waitForOutput(t, &errOut, "only available while idle", 5*time.Second)

	if _, err := io.WriteString(writer, "/approve\n"); err != nil {
		t.Fatalf("write approve: %v", err)
	}
	waitForOutput(t, &errOut, ": once", 5*time.Second)
	waitForOutput(t, &out, "approved and done", 5*time.Second)

	info, err := os.Stat(notes)
	if err != nil {
		t.Fatalf("stat notes: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("notes mode = %o, want 600 after approval", info.Mode().Perm())
	}

	if _, err := io.WriteString(writer, "/exit\n"); err != nil {
		t.Fatalf("write exit: %v", err)
	}
	got := waitChat(t, done)
	if got.err != nil {
		t.Fatalf("Chat() error = %v", got.err)
	}
	if got.result.Turns != 1 {
		t.Errorf("turns = %d, want 1", got.result.Turns)
	}
	mu.Lock()
	total := requests
	mu.Unlock()
	if total != 2 {
		t.Errorf("provider requests = %d, want 2", total)
	}
}

func TestChatNewCancelsRunningTurnAndSwitchesSession(t *testing.T) {
	home := t.TempDir()
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		index := requests
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if index == 1 {
			once.Do(func() { close(started) })
			select {
			case <-release:
				fmt.Fprint(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"late reply"},"finish_reason":"stop"}]}`)
			case <-r.Context().Done():
				return
			}
			return
		}
		fmt.Fprintf(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"reply-%d"},"finish_reason":"stop"}]}`, index)
	}))
	defer server.Close()
	defer close(release)
	writeChatConfig(t, home, server.URL)

	input, writer := io.Pipe()
	defer func() { _ = writer.Close() }()
	var out, errOut syncBuffer
	done := startAsyncChat(t, home, input, &out, &errOut)

	if _, err := io.WriteString(writer, "first turn\n"); err != nil {
		t.Fatalf("write first turn: %v", err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("provider request did not start")
	}
	initialSession := sessionIDFromText(t, out.String())
	if _, err := io.WriteString(writer, "/new\n"); err != nil {
		t.Fatalf("write new: %v", err)
	}
	if _, err := io.WriteString(writer, "second turn\n"); err != nil {
		t.Fatalf("write second turn: %v", err)
	}
	waitForOutput(t, &out, "reply-2", 5*time.Second)
	if _, err := io.WriteString(writer, "/exit\n"); err != nil {
		t.Fatalf("write exit: %v", err)
	}
	got := waitChat(t, done)
	if got.err != nil {
		t.Fatalf("Chat() error = %v", got.err)
	}
	if got.result.Turns != 1 {
		t.Errorf("turns = %d, want 1", got.result.Turns)
	}
	if strings.Contains(out.String(), "late reply") {
		t.Errorf("stdout contains a reply that should have been canceled: %q", out.String())
	}
	if got.result.SessionID == initialSession {
		t.Errorf("session = %q, want /new to switch to a different session", got.result.SessionID)
	}

	store := openChatStore(t, home)
	oldMessages, err := store.Messages(context.Background(), initialSession)
	if err != nil {
		t.Fatalf("Messages(old) error = %v", err)
	}
	if len(oldMessages) != 1 || oldMessages[0].Text() != "first turn" {
		t.Errorf("old session messages = %#v, want only the canceled user turn", oldMessages)
	}
	newMessages, err := store.Messages(context.Background(), got.result.SessionID)
	if err != nil {
		t.Fatalf("Messages(new) error = %v", err)
	}
	wantNew := []string{"second turn", "reply-2"}
	if len(newMessages) != len(wantNew) {
		t.Fatalf("new session messages = %d, want %d: %#v", len(newMessages), len(wantNew), newMessages)
	}
	for i, text := range wantNew {
		if newMessages[i].Text() != text {
			t.Errorf("new message[%d] = %q, want %q", i, newMessages[i].Text(), text)
		}
	}
}

func sessionIDFromText(t *testing.T, text string) string {
	t.Helper()
	const marker = "session: sess-"
	index := strings.LastIndex(text, marker)
	if index < 0 {
		t.Fatalf("output has no session line: %q", text)
	}
	line := text[index+len("session: "):]
	if end := strings.IndexByte(line, '\n'); end >= 0 {
		line = line[:end]
	}
	return strings.TrimSpace(line)
}

func TestChatInteractiveDenyKeepsCommandUnrun(t *testing.T) {
	home := t.TempDir()
	workspace := t.TempDir()
	notes := filepath.Join(workspace, "notes.txt")
	if err := os.WriteFile(notes, []byte("private notes"), 0o644); err != nil {
		t.Fatalf("write notes: %v", err)
	}

	var mu sync.Mutex
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		index := requests
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if index == 1 {
			fmt.Fprint(w, `{
				"choices": [{"index": 0, "message": {
					"role": "assistant",
					"tool_calls": [{"id": "call-chmod", "type": "function",
						"function": {"name": "terminal", "arguments": "{\"command\":\"chmod 600 notes.txt\"}"}}]
				}, "finish_reason": "tool_calls"}]
			}`)
			return
		}
		fmt.Fprint(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"denied and done"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	writeChatConfigWithWorkspace(t, home, server.URL, workspace)

	input, writer := io.Pipe()
	defer func() { _ = writer.Close() }()
	var out, errOut syncBuffer
	done := startAsyncChat(t, home, input, &out, &errOut)

	if _, err := io.WriteString(writer, "make notes private\n"); err != nil {
		t.Fatalf("write input: %v", err)
	}
	waitForOutput(t, &errOut, "approval required:", 5*time.Second)
	if _, err := io.WriteString(writer, "/deny\n"); err != nil {
		t.Fatalf("write deny: %v", err)
	}
	waitForOutput(t, &errOut, ": deny", 5*time.Second)
	waitForOutput(t, &out, "denied and done", 5*time.Second)

	info, err := os.Stat(notes)
	if err != nil {
		t.Fatalf("stat notes: %v", err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Errorf("notes mode = %o, want 644 after denial", info.Mode().Perm())
	}

	if _, err := io.WriteString(writer, "/exit\n"); err != nil {
		t.Fatalf("write exit: %v", err)
	}
	got := waitChat(t, done)
	if got.err != nil {
		t.Fatalf("Chat() error = %v", got.err)
	}
	mu.Lock()
	total := requests
	mu.Unlock()
	if total != 2 {
		t.Errorf("provider requests = %d, want 2", total)
	}
}

func TestChatSequentialStatusMemoryAndSkills(t *testing.T) {
	home := t.TempDir()
	server := newFakeChatServer(t)
	writeChatConfig(t, home, server.URL)
	writeAppMemory(t, home, "MEMORY.md", "remembered fact for status\n§\nsecond remembered fact\n")
	writeAppMemory(t, home, "USER.md", "name: Test User\n")
	writeAppSkill(t, home, "alpha", "status helper skill", "Use alpha when asked.")

	input := strings.Join([]string{"/status", "/memory", "/skills", "hello", "/exit", ""}, "\n")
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
	if result.Turns != 1 {
		t.Errorf("turns = %d, want 1", result.Turns)
	}
	output := out.String()
	for _, want := range []string{
		"state: idle",
		"queue mode: off",
		"pending approvals: 0",
		"model: local/test-model",
		"remembered fact for status",
		"second remembered fact",
		"name: Test User",
		"skills: 1 active",
		"alpha - status helper skill",
		"reply-1",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("stdout is missing %q:\n%s", want, output)
		}
	}
}

func TestChatSkillsReloadRebuildsPrompt(t *testing.T) {
	home := t.TempDir()
	skillPath := writeAppSkill(t, home, "alpha", "snapshotone description", "Use alpha.")

	type capturedRequest struct {
		Model    string        `json:"model"`
		Messages []wireMessage `json:"messages"`
	}
	var mu sync.Mutex
	var captured []capturedRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read body", http.StatusBadRequest)
			return
		}
		var request capturedRequest
		if err := json.Unmarshal(body, &request); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		mu.Lock()
		captured = append(captured, request)
		index := len(captured)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"reply-%d"},"finish_reason":"stop"}]}`, index)
	}))
	defer server.Close()
	writeChatConfig(t, home, server.URL)

	input, writer := io.Pipe()
	defer func() { _ = writer.Close() }()
	var out, errOut syncBuffer
	done := make(chan chatOutcome, 1)
	go func() {
		result, err := Chat(context.Background(), ChatOptions{
			Home:    home,
			Version: "test",
			In:      input,
			Out:     &out,
			Err:     &errOut,
		})
		done <- chatOutcome{result: result, err: err}
	}()

	if _, err := io.WriteString(writer, "first turn\n"); err != nil {
		t.Fatalf("write first turn: %v", err)
	}
	waitForOutput(t, &out, "reply-1", 5*time.Second)

	if err := os.WriteFile(skillPath,
		[]byte("---\nname: alpha\ndescription: snapshottwo description\n---\nUse alpha.\n"), 0o600); err != nil {
		t.Fatalf("update skill: %v", err)
	}
	if _, err := io.WriteString(writer, "/skills reload\n"); err != nil {
		t.Fatalf("write skills reload: %v", err)
	}
	waitForOutput(t, &out, "skills reloaded", 5*time.Second)
	if _, err := io.WriteString(writer, "second turn\n"); err != nil {
		t.Fatalf("write second turn: %v", err)
	}
	waitForOutput(t, &out, "reply-2", 5*time.Second)
	if _, err := io.WriteString(writer, "/exit\n"); err != nil {
		t.Fatalf("write exit: %v", err)
	}
	got := waitChat(t, done)
	if got.err != nil {
		t.Fatalf("Chat() error = %v", got.err)
	}

	mu.Lock()
	requests := append([]capturedRequest(nil), captured...)
	mu.Unlock()
	if len(requests) != 2 {
		t.Fatalf("provider requests = %d, want 2", len(requests))
	}
	system := func(request capturedRequest) string {
		for _, message := range request.Messages {
			if message.Role == "system" {
				return message.Content
			}
		}
		return ""
	}
	first := system(requests[0])
	second := system(requests[1])
	if !strings.Contains(first, "snapshotone") || strings.Contains(first, "snapshottwo") {
		t.Errorf("first system prompt has the wrong skill snapshot: %q", first)
	}
	if !strings.Contains(second, "snapshottwo") || strings.Contains(second, "snapshotone") {
		t.Errorf("second system prompt did not use the reloaded skill: %q", second)
	}
}

func TestChatSequentialModelSwitch(t *testing.T) {
	home := t.TempDir()

	var mu sync.Mutex
	var models []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		mu.Lock()
		models = append(models, request.Model)
		index := len(models)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"reply-%d"},"finish_reason":"stop"}]}`, index)
	}))
	defer server.Close()
	content := fmt.Sprintf(`config_version: 1
model:
  default: local/alpha
providers:
  local:
    type: openai_chat
    base_url: %q
`, server.URL)
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	input := strings.Join([]string{"first turn", "/model local/beta", "second turn", "/exit", ""}, "\n")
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
		t.Errorf("turns = %d, want 2", result.Turns)
	}
	if !strings.Contains(out.String(), "model: local/beta") {
		t.Errorf("stdout missing model switch confirmation: %q", out.String())
	}
	if !strings.Contains(out.String(), "reply-2") {
		t.Errorf("stdout missing second reply: %q", out.String())
	}
	mu.Lock()
	gotModels := append([]string(nil), models...)
	mu.Unlock()
	want := []string{"alpha", "beta"}
	if len(gotModels) != len(want) {
		t.Fatalf("requested models = %v, want %v", gotModels, want)
	}
	for i := range want {
		if gotModels[i] != want[i] {
			t.Errorf("requested models = %v, want %v", gotModels, want)
		}
	}
}

func TestChatResumeCommandSwitchesSession(t *testing.T) {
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

	input := strings.Join([]string{
		"/resume " + first.SessionID,
		"third message",
		"/exit",
		"",
	}, "\n")
	var out, errOut bytes.Buffer
	second, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		Version: "test",
		In:      strings.NewReader(input),
		Out:     &out,
		Err:     &errOut,
	})
	if err != nil {
		t.Fatalf("second Chat() error = %v", err)
	}
	if second.SessionID != first.SessionID {
		t.Errorf("final session = %q, want resumed %q", second.SessionID, first.SessionID)
	}
	if !strings.Contains(out.String(), "session: "+first.SessionID+" (resumed)") {
		t.Errorf("stdout missing resume confirmation: %q", out.String())
	}
	if second.Turns != 1 {
		t.Errorf("turns = %d, want 1", second.Turns)
	}

	store := openChatStore(t, home)
	messages, err := store.Messages(context.Background(), first.SessionID)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	want := []string{"first message", "reply-1", "third message", "reply-2"}
	if len(messages) != len(want) {
		t.Fatalf("persisted messages = %d, want %d: %#v", len(messages), len(want), messages)
	}
	for i, text := range want {
		if messages[i].Text() != text {
			t.Errorf("message[%d] = %q, want %q", i, messages[i].Text(), text)
		}
	}
}
