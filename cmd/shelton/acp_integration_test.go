package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// acpWireFrame is the subset of the ACP wire format the integration test
// inspects. Frames are newline-delimited JSON-RPC 2.0.
type acpWireFrame struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// syncBuffer lets the test read child stderr while os/exec is still copying
// into it.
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

type acpProcess struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	frames chan acpWireFrame
	stderr *syncBuffer
	done   chan error

	stopOnce sync.Once
	exitErr  error
}

func startACPProcess(t *testing.T, binary, home, socket string) *acpProcess {
	t.Helper()
	cmd := exec.Command(binary, "acp", "--home", home, "--socket", socket)
	cmd.Env = e2eHomeEnv(t, home)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("acp stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("acp stdout pipe: %v", err)
	}
	stderr := &syncBuffer{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start acp: %v", err)
	}

	process := &acpProcess{
		cmd:    cmd,
		in:     stdin,
		frames: make(chan acpWireFrame, 64),
		stderr: stderr,
		done:   make(chan error, 1),
	}
	readerDone := make(chan struct{})
	go func() {
		process.readFrames(stdout)
		close(readerDone)
	}()
	go func() {
		process.done <- cmd.Wait()
		<-readerDone
		close(process.frames)
	}()

	t.Cleanup(func() { _ = process.shutdown() })
	return process
}

func (p *acpProcess) shutdown() error {
	p.stopOnce.Do(func() {
		_ = p.in.Close()
		select {
		case p.exitErr = <-p.done:
		case <-time.After(10 * time.Second):
			_ = p.cmd.Process.Kill()
			p.exitErr = <-p.done
		}
	})
	return p.exitErr
}

func (p *acpProcess) readFrames(out io.Reader) {
	reader := bufio.NewReaderSize(out, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			var frame acpWireFrame
			if json.Unmarshal(bytes.TrimSpace(line), &frame) == nil {
				p.frames <- frame
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *acpProcess) send(t *testing.T, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	if _, err := p.in.Write(append(data, '\n')); err != nil {
		t.Fatalf("write request: %v", err)
	}
}

func (p *acpProcess) request(t *testing.T, id int, method string, params any) {
	t.Helper()
	p.send(t, map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
}

func (p *acpProcess) nextFrame(t *testing.T, timeout time.Duration) acpWireFrame {
	t.Helper()
	select {
	case frame, ok := <-p.frames:
		if !ok {
			t.Fatalf("acp exited before replying; stderr: %s", p.stderr.String())
		}
		return frame
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for an acp frame; stderr: %s", p.stderr.String())
		return acpWireFrame{}
	}
}

func (p *acpProcess) response(t *testing.T, id int, timeout time.Duration) (acpWireFrame, []acpWireFrame) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var notifications []acpWireFrame
	for {
		frame := p.nextFrame(t, time.Until(deadline))
		if frame.Method != "" || len(frame.ID) == 0 {
			notifications = append(notifications, frame)
			continue
		}
		var got int
		if err := json.Unmarshal(frame.ID, &got); err == nil && got == id {
			return frame, notifications
		}
		notifications = append(notifications, frame)
	}
}

func TestACPStdioBridgeEndToEnd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the end-to-end test uses a Unix socket")
	}
	home := t.TempDir()
	workspace := t.TempDir()
	socketDir, err := os.MkdirTemp("", "shelton-acp-")
	if err != nil {
		t.Fatalf("create socket dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	socket := filepath.Join(socketDir, "api.sock")

	provider := newE2EChatServer(t)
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
  level: info
  format: text
  file: '${SHELTON_HOME}/logs/shelton.log'
`, workspace, provider.URL)
	writeE2EFile(t, filepath.Join(home, "config.yaml"), config, 0o600)
	writeE2EFile(t, filepath.Join(home, ".env"), "E2E_API_KEY="+e2eAPIKey+"\n", 0o600)

	binary := buildE2EBinary(t)
	serve := startCrashServe(t, binary, home, socket)
	client := waitForCrashHealth(t, socket)

	acp := startACPProcess(t, binary, home, socket)

	// initialize
	acp.request(t, 1, "initialize", map[string]any{"protocolVersion": 1})
	frame, _ := acp.response(t, 1, 20*time.Second)
	if frame.Error != nil {
		t.Fatalf("initialize error: %+v (stderr %s)", frame.Error, acp.stderr.String())
	}
	var initialized struct {
		ProtocolVersion int `json:"protocolVersion"`
		AgentInfo       struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"agentInfo"`
		AgentCapabilities struct {
			LoadSession bool `json:"loadSession"`
		} `json:"agentCapabilities"`
	}
	if err := json.Unmarshal(frame.Result, &initialized); err != nil {
		t.Fatalf("decode initialize: %v", err)
	}
	if initialized.ProtocolVersion != 1 || initialized.AgentInfo.Name != "Shelton" {
		t.Fatalf("initialize result = %+v", initialized)
	}
	if !initialized.AgentCapabilities.LoadSession {
		t.Fatalf("loadSession must be advertised")
	}

	// session/new
	acp.request(t, 2, "session/new", map[string]any{"cwd": workspace, "mcpServers": []any{}})
	frame, _ = acp.response(t, 2, 20*time.Second)
	if frame.Error != nil {
		t.Fatalf("session/new error: %+v (stderr %s)", frame.Error, acp.stderr.String())
	}
	var created struct {
		SessionID string `json:"sessionId"`
		Meta      struct {
			SessionKey string `json:"shelton.sessionKey"`
			Workspace  string `json:"shelton.workspace"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(frame.Result, &created); err != nil {
		t.Fatalf("decode session/new: %v", err)
	}
	if !strings.HasPrefix(created.SessionID, "acp_") || len(created.SessionID) != len("acp_")+32 {
		t.Fatalf("sessionId = %q", created.SessionID)
	}
	if !strings.HasPrefix(created.Meta.SessionKey, "acp:local:") {
		t.Fatalf("session key = %q", created.Meta.SessionKey)
	}

	// session/prompt streams chunks and ends the turn.
	const promptText = "hello from the acp integration test"
	acp.request(t, 3, "session/prompt", map[string]any{
		"sessionId": created.SessionID,
		"prompt":    []map[string]any{{"type": "text", "text": promptText}},
	})
	frame, notifications := acp.response(t, 3, 40*time.Second)
	if frame.Error != nil {
		t.Fatalf("session/prompt error: %+v (stderr %s)", frame.Error, acp.stderr.String())
	}
	var result struct {
		StopReason string `json:"stopReason"`
	}
	if err := json.Unmarshal(frame.Result, &result); err != nil {
		t.Fatalf("decode prompt result: %v", err)
	}
	if result.StopReason != "end_turn" {
		t.Fatalf("stopReason = %q", result.StopReason)
	}
	text := ""
	updates := 0
	for _, notification := range notifications {
		if notification.Method != "session/update" {
			continue
		}
		updates++
		var params struct {
			SessionID string `json:"sessionId"`
			Update    struct {
				SessionUpdate string `json:"sessionUpdate"`
				Content       struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"update"`
		}
		if err := json.Unmarshal(notification.Params, &params); err != nil {
			t.Fatalf("decode update: %v", err)
		}
		if params.SessionID != created.SessionID {
			t.Fatalf("update sessionId = %q, want %q", params.SessionID, created.SessionID)
		}
		if params.Update.SessionUpdate == "agent_message_chunk" {
			text += params.Update.Content.Text
		}
	}
	if updates == 0 {
		t.Fatalf("no session/update notifications; stderr: %s", acp.stderr.String())
	}
	if !strings.Contains(text, "reply-") {
		t.Fatalf("streamed assistant text = %q", text)
	}

	// The prompt reached the provider through the resident runtime.
	requests, _, unauthorized := provider.snapshot()
	if unauthorized != 0 {
		t.Fatalf("provider saw %d unauthorized requests", unauthorized)
	}
	if len(requests) == 0 {
		t.Fatal("provider never received a model request")
	}
	foundPrompt := false
	for _, message := range requests[len(requests)-1] {
		if message.Role == "user" && strings.Contains(message.Content, promptText) {
			foundPrompt = true
		}
	}
	if !foundPrompt {
		t.Fatalf("provider did not receive the prompt: %#v", requests[len(requests)-1])
	}

	// The ACP session key addresses the same conversation through the local
	// API, so attach or a later editor session can continue the history.
	messagesCtx, cancelMessages := context.WithTimeout(context.Background(), 10*time.Second)
	history, err := client.Messages(messagesCtx, created.Meta.SessionKey, 20)
	cancelMessages()
	if err != nil {
		t.Fatalf("Messages(%q): %v", created.Meta.SessionKey, err)
	}
	foundUser := false
	for _, message := range history.Messages {
		if message.Role == "user" && message.Text == promptText {
			foundUser = true
		}
	}
	if !foundUser {
		t.Fatalf("session history = %#v, want the ACP prompt", history.Messages)
	}

	// stdout carries protocol only and stderr carries no prompt or secret.
	if strings.Contains(acp.stderr.String(), promptText) {
		t.Fatalf("prompt text leaked to stderr: %s", acp.stderr.String())
	}
	if strings.Contains(acp.stderr.String(), e2eAPIKey) {
		t.Fatalf("API key leaked to stderr: %s", acp.stderr.String())
	}

	if err := acp.shutdown(); err != nil {
		t.Fatalf("acp exited with %v; stderr: %s", err, acp.stderr.String())
	}

	// A fresh ACP process restores the same editor session from the persisted
	// runtime history, which is what an editor does after it restarts.
	restored := startACPProcess(t, binary, home, socket)
	restored.request(t, 1, "initialize", map[string]any{"protocolVersion": 1})
	if frame, _ := restored.response(t, 1, 20*time.Second); frame.Error != nil {
		t.Fatalf("restored initialize error: %+v (stderr %s)", frame.Error, restored.stderr.String())
	}
	restored.request(t, 2, "session/load", map[string]any{
		"sessionId":  created.SessionID,
		"cwd":        workspace,
		"mcpServers": []any{},
	})
	frame, notifications = restored.response(t, 2, 20*time.Second)
	if frame.Error != nil {
		t.Fatalf("session/load error: %+v (stderr %s)", frame.Error, restored.stderr.String())
	}
	var replayedUser, replayedAssistant string
	for _, notification := range notifications {
		if notification.Method != "session/update" {
			continue
		}
		var params struct {
			SessionID string `json:"sessionId"`
			Update    struct {
				SessionUpdate string `json:"sessionUpdate"`
				Content       struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"update"`
		}
		if err := json.Unmarshal(notification.Params, &params); err != nil {
			t.Fatalf("decode replayed update: %v", err)
		}
		if params.SessionID != created.SessionID {
			t.Fatalf("replayed sessionId = %q, want %q", params.SessionID, created.SessionID)
		}
		switch params.Update.SessionUpdate {
		case "user_message_chunk":
			replayedUser += params.Update.Content.Text
		case "agent_message_chunk":
			replayedAssistant += params.Update.Content.Text
		}
	}
	if !strings.Contains(replayedUser, promptText) {
		t.Fatalf("replayed user text = %q, want the prompt", replayedUser)
	}
	if !strings.Contains(replayedAssistant, "reply-") {
		t.Fatalf("replayed assistant text = %q", replayedAssistant)
	}
	if strings.Contains(restored.stderr.String(), promptText) {
		t.Fatalf("prompt text leaked to restored stderr: %s", restored.stderr.String())
	}
	if err := restored.shutdown(); err != nil {
		t.Fatalf("restored acp exited with %v; stderr: %s", err, restored.stderr.String())
	}

	if err := serve.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal serve: %v", err)
	}
	if code, waitErr := waitCrashProcess(t, serve); waitErr != nil || code != 0 {
		t.Fatalf("serve exit = code %d err %v; stderr: %s", code, waitErr, serve.stderr.String())
	}
}

func TestACPMultiEntrySessionLifecycleEndToEnd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the end-to-end test uses a Unix socket")
	}
	home := t.TempDir()
	workspace := t.TempDir()
	socketDir, err := os.MkdirTemp("", "shelton-acp-multi-")
	if err != nil {
		t.Fatalf("socket dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	socket := filepath.Join(socketDir, "api.sock")

	provider := newE2EChatServer(t)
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
  level: info
  format: text
  file: '${SHELTON_HOME}/logs/shelton.log'
`, workspace, provider.URL)
	writeE2EFile(t, filepath.Join(home, "config.yaml"), config, 0o600)
	writeE2EFile(t, filepath.Join(home, ".env"), "E2E_API_KEY="+e2eAPIKey+"\n", 0o600)

	binary := buildE2EBinary(t)
	serve := startCrashServe(t, binary, home, socket)
	defer func() {
		_ = serve.cmd.Process.Signal(syscall.SIGTERM)
		_, _ = waitCrashProcess(t, serve)
	}()
	client := waitForCrashHealth(t, socket)

	// Simulate a CLI/Web entry creating a conversation through Local API.
	sourceKey := "web:local:cross-entry"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := client.Submit(ctx, sourceKey, "hello from the other entry", false); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		messages, err := client.Messages(ctx, sourceKey, 20)
		if err != nil {
			t.Fatalf("Messages: %v", err)
		}
		found := false
		for _, message := range messages.Messages {
			if message.Role == "assistant" && strings.Contains(message.Text, "reply-") {
				found = true
				break
			}
		}
		if found {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("source turn did not finish: %+v", messages)
		}
		time.Sleep(100 * time.Millisecond)
	}

	acp := startACPProcess(t, binary, home, socket)
	acp.request(t, 1, "initialize", map[string]any{"protocolVersion": 1})
	if frame, _ := acp.response(t, 1, 20*time.Second); frame.Error != nil {
		t.Fatalf("initialize: %+v", frame.Error)
	}
	sourceID := "sl_" + base64.RawURLEncoding.EncodeToString([]byte(sourceKey))
	acp.request(t, 2, "session/load", map[string]any{
		"sessionId": sourceID, "cwd": workspace, "mcpServers": []any{},
	})
	loadFrame, notifications := acp.response(t, 2, 20*time.Second)
	if loadFrame.Error != nil {
		t.Fatalf("session/load: %+v stderr=%s", loadFrame.Error, acp.stderr.String())
	}
	replayed := false
	for _, frame := range notifications {
		if frame.Method == "session/update" && strings.Contains(string(frame.Params), "hello from the other entry") {
			replayed = true
		}
	}
	if !replayed {
		t.Fatalf("load replay did not include source prompt: %+v", notifications)
	}

	forkKey := "web:local:acp-fork"
	acp.request(t, 3, "shelton/session/fork", map[string]any{
		"sourceSessionId": sourceID, "sessionKey": forkKey, "title": "ACP branch", "cwd": workspace,
	})
	forkFrame, _ := acp.response(t, 3, 20*time.Second)
	if forkFrame.Error != nil {
		t.Fatalf("fork: %+v stderr=%s", forkFrame.Error, acp.stderr.String())
	}
	var forked struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(forkFrame.Result, &forked); err != nil || forked.SessionID == "" {
		t.Fatalf("fork result=%s err=%v", forkFrame.Result, err)
	}
	exists, err := client.SessionExists(ctx, forkKey)
	if err != nil || !exists {
		t.Fatalf("fork key exists=%v err=%v", exists, err)
	}

	acp.request(t, 4, "shelton/session/archive", map[string]any{
		"sessionId": forked.SessionID, "confirm": true, "reason": "e2e",
	})
	if frame, _ := acp.response(t, 4, 20*time.Second); frame.Error != nil {
		t.Fatalf("archive: %+v", frame.Error)
	}
	if _, err := client.SessionStatus(ctx, forkKey); err == nil {
		t.Fatal("archived session status unexpectedly succeeded")
	}
	acp.request(t, 5, "shelton/session/unarchive", map[string]any{"sessionId": forked.SessionID})
	if frame, _ := acp.response(t, 5, 20*time.Second); frame.Error != nil {
		t.Fatalf("unarchive: %+v", frame.Error)
	}
	if _, err := client.SessionStatus(ctx, forkKey); err != nil {
		t.Fatalf("status after unarchive: %v", err)
	}
	if err := acp.shutdown(); err != nil {
		t.Fatalf("acp shutdown: %v", err)
	}
}
