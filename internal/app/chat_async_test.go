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

	"shelton/internal/model"
)

type chatOutcome struct {
	result ChatResult
	err    error
}

func startAsyncChat(t *testing.T, home string, input *io.PipeReader, out, errOut *syncBuffer) <-chan chatOutcome {
	t.Helper()
	done := make(chan chatOutcome, 1)
	go func() {
		result, err := Chat(context.Background(), ChatOptions{
			Home:     home,
			Version:  "test",
			In:       input,
			Out:      out,
			Err:      errOut,
			forceTTY: true,
		})
		done <- chatOutcome{result: result, err: err}
	}()
	return done
}

func waitChat(t *testing.T, done <-chan chatOutcome) chatOutcome {
	t.Helper()
	select {
	case outcome := <-done:
		return outcome
	case <-time.After(10 * time.Second):
		t.Fatal("Chat did not return")
		return chatOutcome{}
	}
}

func TestChatInteractiveStopCancelsTurnWithoutAssistant(t *testing.T) {
	home := t.TempDir()
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(started) })
		select {
		case <-release:
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"late reply"},"finish_reason":"stop"}]}`)
		case <-r.Context().Done():
			return
		}
	}))
	defer server.Close()
	defer close(release)
	writeChatConfig(t, home, server.URL)

	input, writer := io.Pipe()
	defer func() { _ = writer.Close() }()
	var out, errOut syncBuffer
	done := startAsyncChat(t, home, input, &out, &errOut)

	if _, err := io.WriteString(writer, "first turn\n"); err != nil {
		t.Fatalf("write input: %v", err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("provider request did not start")
	}
	if _, err := io.WriteString(writer, "/stop\n"); err != nil {
		t.Fatalf("write stop: %v", err)
	}
	waitForOutput(t, &errOut, "turn canceled", 5*time.Second)

	if _, err := io.WriteString(writer, "/exit\n"); err != nil {
		t.Fatalf("write exit: %v", err)
	}
	got := waitChat(t, done)
	if got.err != nil {
		t.Fatalf("Chat() error = %v", got.err)
	}
	if got.result.Turns != 0 {
		t.Errorf("turns = %d, want 0", got.result.Turns)
	}
	if strings.Contains(out.String(), "late reply") {
		t.Errorf("stdout contains a reply that should have been canceled: %q", out.String())
	}

	store := openChatStore(t, home)
	messages, err := store.Messages(context.Background(), got.result.SessionID)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if len(messages) != 1 || messages[0].Role != model.RoleUser || messages[0].Text() != "first turn" {
		t.Fatalf("persisted messages = %#v, want only the interrupted user message", messages)
	}
}

func TestChatInteractiveQueueRunsAfterCurrentTurn(t *testing.T) {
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
		if index == 1 {
			once.Do(func() { close(started) })
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"reply-%d"},"finish_reason":"stop"}]}`, index)
	}))
	defer server.Close()
	writeChatConfig(t, home, server.URL)

	input, writer := io.Pipe()
	defer func() { _ = writer.Close() }()
	var out, errOut syncBuffer
	done := startAsyncChat(t, home, input, &out, &errOut)

	if _, err := io.WriteString(writer, "first turn\n"); err != nil {
		t.Fatalf("write input: %v", err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("provider request did not start")
	}
	if _, err := io.WriteString(writer, "/queue second turn\n"); err != nil {
		t.Fatalf("write queued turn: %v", err)
	}
	waitForOutput(t, &out, "queued (1 pending)", 5*time.Second)
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	pendingRequests := requests
	mu.Unlock()
	if pendingRequests != 1 {
		t.Fatalf("provider requests before release = %d, want 1 (queued message must wait)", pendingRequests)
	}
	close(release)
	waitForOutput(t, &out, "reply-2", 5*time.Second)

	if _, err := io.WriteString(writer, "/exit\n"); err != nil {
		t.Fatalf("write exit: %v", err)
	}
	got := waitChat(t, done)
	if got.err != nil {
		t.Fatalf("Chat() error = %v", got.err)
	}
	if got.result.Turns != 2 {
		t.Errorf("turns = %d, want 2", got.result.Turns)
	}

	store := openChatStore(t, home)
	messages, err := store.Messages(context.Background(), got.result.SessionID)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	want := []string{"first turn", "reply-1", "second turn", "reply-2"}
	if len(messages) != len(want) {
		t.Fatalf("persisted messages = %d, want %d: %#v", len(messages), len(want), messages)
	}
	for index, text := range want {
		if messages[index].Text() != text {
			t.Errorf("message[%d] = %q, want %q", index, messages[index].Text(), text)
		}
	}
}

func TestChatAdvertisesToolsAndExecutesToolCalls(t *testing.T) {
	home := t.TempDir()
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "notes.txt"), []byte("tool-ok"), 0o600); err != nil {
		t.Fatalf("write workspace file: %v", err)
	}
	var mu sync.Mutex
	var requests []json.RawMessage
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read body", http.StatusBadRequest)
			return
		}
		mu.Lock()
		requests = append(requests, append(json.RawMessage(nil), body...))
		index := len(requests)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if index == 1 {
			fmt.Fprint(w, `{
				"choices": [{"index": 0, "message": {
					"role": "assistant",
					"tool_calls": [{"id": "call-read-1", "type": "function",
						"function": {"name": "read_file", "arguments": "{\"path\":\"notes.txt\"}"}}]
				}, "finish_reason": "tool_calls"}]
			}`)
			return
		}
		fmt.Fprint(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"tool done"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	configContent := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: %q
agent:
  workspace: %q
`, server.URL, workspace)
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(configContent), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	var out, errOut bytes.Buffer
	_, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		OneShot: true,
		Version: "test",
		In:      strings.NewReader("read the notes"),
		Out:     &out,
		Err:     &errOut,
	})
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	if !strings.Contains(out.String(), "tool done") {
		t.Errorf("stdout = %q, want the final assistant message", out.String())
	}

	mu.Lock()
	recorded := append([]json.RawMessage(nil), requests...)
	mu.Unlock()
	if len(recorded) != 2 {
		t.Fatalf("provider requests = %d, want 2", len(recorded))
	}
	var first struct {
		Tools []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(recorded[0], &first); err != nil {
		t.Fatalf("decode first request: %v", err)
	}
	names := make(map[string]bool)
	for _, item := range first.Tools {
		names[item.Function.Name] = true
	}
	for _, want := range []string{"read_file", "terminal", "memory", "skills_list"} {
		if !names[want] {
			t.Errorf("advertised tools are missing %q: %v", want, names)
		}
	}
	var second struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(recorded[1], &second); err != nil {
		t.Fatalf("decode second request: %v", err)
	}
	foundToolResult := false
	for _, message := range second.Messages {
		if message.Role == "tool" && strings.Contains(message.Content, "tool-ok") {
			foundToolResult = true
			break
		}
	}
	if !foundToolResult {
		t.Fatalf("second request has no tool result: %#v", second.Messages)
	}
}
