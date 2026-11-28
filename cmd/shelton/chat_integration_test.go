package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/store/sqlite"
)

// e2eAPIKey is a disposable test credential. The test verifies that it reaches
// the provider (via .env) but never appears in logs, the database, or output.
const e2eAPIKey = "sk-e2e-do-not-leak-7f3c1a9e"

var e2eSessionRE = regexp.MustCompile(`session: (sess-[0-9a-f]+)`)

type e2eWireMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type e2eChatServer struct {
	*httptest.Server
	mu           sync.Mutex
	requests     [][]e2eWireMessage
	streams      []bool
	unauthorized int
}

func newE2EChatServer(t *testing.T) *e2eChatServer {
	t.Helper()
	fake := &e2eChatServer{}
	fake.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+e2eAPIKey {
			fake.mu.Lock()
			fake.unauthorized++
			fake.mu.Unlock()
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
		fake.mu.Lock()
		fake.requests = append(fake.requests, wire.Messages)
		fake.streams = append(fake.streams, wire.Stream)
		index := len(fake.requests)
		fake.mu.Unlock()

		if wire.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"reply-\"}}]}\n\n")
			flusher.Flush()
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}]}\n\n", fmt.Sprint(index))
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":3,\"total_tokens\":14}}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			flusher.Flush()
			return
		}

		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{
			"id": "chatcmpl-e2e-%d",
			"model": "test-model",
			"choices": [{"index": 0, "message": {"role": "assistant", "content": "reply-%d"}, "finish_reason": "stop"}],
			"usage": {"prompt_tokens": 11, "completion_tokens": 3, "total_tokens": 14}
		}`, index, index)
	}))
	t.Cleanup(fake.Server.Close)
	return fake
}

func (f *e2eChatServer) snapshot() ([][]e2eWireMessage, []bool, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]e2eWireMessage, len(f.requests))
	copy(out, f.requests)
	streams := make([]bool, len(f.streams))
	copy(streams, f.streams)
	return out, streams, f.unauthorized
}

func conversationMessages(messages []e2eWireMessage) []e2eWireMessage {
	out := make([]e2eWireMessage, 0, len(messages))
	for _, message := range messages {
		if message.Role == "user" || message.Role == "assistant" {
			out = append(out, message)
		}
	}
	return out
}

func writeE2EFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func e2eHomeEnv(t *testing.T, home string) []string {
	t.Helper()
	env := make([]string, 0, len(os.Environ())+1)
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		// Keep the child fully isolated from the developer's Shelton
		// environment and from any real credential.
		upper := strings.ToUpper(key)
		if strings.HasPrefix(upper, "SHELTON_") ||
			strings.Contains(upper, "KEY") ||
			strings.Contains(upper, "TOKEN") ||
			strings.Contains(upper, "SECRET") {
			continue
		}
		env = append(env, entry)
	}
	return append(env, "SHELTON_HOME="+home)
}

func buildE2EBinary(t *testing.T) string {
	t.Helper()
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go tool not available; skipping CLI integration test")
	}
	name := "shelton"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	binary := filepath.Join(t.TempDir(), name)
	cmd := exec.Command(goTool, "build", "-buildvcs=false", "-trimpath", "-o", binary, ".")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v\n%s", err, out)
	}
	return binary
}

type e2eRun struct {
	stdout string
	stderr string
	code   int
}

func runE2EBinary(t *testing.T, binary, home, stdin string, args ...string) e2eRun {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = e2eHomeEnv(t, home)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	run := e2eRun{stdout: stdout.String(), stderr: stderr.String()}
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("run shelton %v: %v\nstdout:\n%s\nstderr:\n%s", args, err, run.stdout, run.stderr)
		}
		run.code = exitErr.ExitCode()
	}
	return run
}

func TestChatCLIEndToEndWithTemporaryHome(t *testing.T) {
	home := t.TempDir()
	server := newE2EChatServer(t)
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
  file: "${SHELTON_HOME}/logs/shelton.log"
`, server.URL)
	writeE2EFile(t, filepath.Join(home, "config.yaml"), config, 0o600)
	envFile := filepath.Join(home, ".env")
	writeE2EFile(t, envFile, "E2E_API_KEY="+e2eAPIKey+"\n", 0o600)

	binary := buildE2EBinary(t)

	first := runE2EBinary(t, binary, home, "first integration turn\n/exit\n", "chat")
	if first.code != 0 {
		t.Fatalf("first chat exit code = %d\nstdout:\n%s\nstderr:\n%s", first.code, first.stdout, first.stderr)
	}
	if !strings.Contains(first.stdout, "reply-1") {
		t.Errorf("first stdout = %q, want reply-1", first.stdout)
	}
	matches := e2eSessionRE.FindAllStringSubmatch(first.stdout, -1)
	if len(matches) != 1 {
		t.Fatalf("first stdout session banners = %v, want exactly one\nstdout:\n%s", matches, first.stdout)
	}
	sessionID := matches[0][1]

	second := runE2EBinary(t, binary, home, "second integration turn\n", "chat", "--resume", sessionID, "-q")
	if second.code != 0 {
		t.Fatalf("resume exit code = %d\nstdout:\n%s\nstderr:\n%s", second.code, second.stdout, second.stderr)
	}
	if !strings.Contains(second.stdout, "reply-2") {
		t.Errorf("resume stdout = %q, want reply-2", second.stdout)
	}
	if !strings.Contains(second.stderr, "session: "+sessionID) {
		t.Errorf("resume stderr = %q, want resumed session id", second.stderr)
	}
	if info, err := os.Stat(envFile); err != nil {
		t.Fatalf("stat .env: %v", err)
	} else if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		t.Errorf(".env permissions = %04o, want 0600", info.Mode().Perm())
	}

	requests, streams, unauthorized := server.snapshot()
	if unauthorized != 0 {
		t.Errorf("provider saw %d requests without the .env API key", unauthorized)
	}
	if len(requests) != 2 {
		t.Fatalf("provider requests = %d, want 2", len(requests))
	}
	for i, stream := range streams {
		if !stream {
			t.Errorf("provider request %d stream = false, want true", i)
		}
	}
	secondConversation := conversationMessages(requests[1])
	wantTexts := []string{"first integration turn", "reply-1", "second integration turn"}
	if len(secondConversation) != len(wantTexts) {
		t.Fatalf("resumed request conversation = %#v, want %d messages", secondConversation, len(wantTexts))
	}
	for i, want := range wantTexts {
		if secondConversation[i].Content != want {
			t.Errorf("request message[%d] = %q, want %q", i, secondConversation[i].Content, want)
		}
	}

	for _, output := range []string{first.stdout, first.stderr, second.stdout, second.stderr} {
		if strings.Contains(output, e2eAPIKey) {
			t.Errorf("API key leaked to CLI output: %q", output)
		}
	}
	scanE2EPathsForSecret(t, e2eAPIKey, []string{
		filepath.Join(home, "logs"),
		filepath.Join(home, "state.db"),
		filepath.Join(home, "state.db-wal"),
		filepath.Join(home, "state.db-shm"),
	})

	store, err := sqlite.Open(context.Background(), filepath.Join(home, "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = store.Close() }()
	messages, err := store.Messages(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	wantStored := []string{"first integration turn", "reply-1", "second integration turn", "reply-2"}
	if len(messages) != len(wantStored) {
		t.Fatalf("stored messages = %d, want %d", len(messages), len(wantStored))
	}
	for i, want := range wantStored {
		if messages[i].Text() != want {
			t.Errorf("stored message[%d] = %q, want %q", i, messages[i].Text(), want)
		}
	}
}

func scanE2EPathsForSecret(t *testing.T, secret string, paths []string) {
	t.Helper()
	secretBytes := []byte(secret)
	for _, root := range paths {
		info, err := os.Stat(root)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			t.Fatalf("stat %s: %v", root, err)
		}
		if !info.IsDir() {
			checkE2EFileForSecret(t, root, secretBytes)
			continue
		}
		err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return nil
			}
			checkE2EFileForSecret(t, path, secretBytes)
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
}

func checkE2EFileForSecret(t *testing.T, path string, secret []byte) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if bytes.Contains(data, secret) {
		t.Errorf("API key leaked to %s", path)
	}
}
