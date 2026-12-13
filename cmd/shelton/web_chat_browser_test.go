package main

// Browser acceptance for the M6-03 web chat shell. It is opt-in because it
// needs a local Chrome/Chromium and drives the real binary over loopback TCP:
//
//	SHELTON_WEB_BROWSER_SMOKE=1 go test ./cmd/shelton -run TestWebChatBrowserSmoke -count=1 -v
//
// The driver speaks the Chrome DevTools Protocol over the fd-3/fd-4 pipe
// (--remote-debugging-pipe), so the test needs no third-party dependency and
// nothing but loopback networking. The shell itself only ever sees the normal
// Local API; the browser is a real browser, not a simulated DOM.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// browserProvider is a scripted OpenAI-compatible endpoint. In tool mode the
// first request asks for a terminal call that requires approval; the request
// after the tool result answers with finalText. In plain mode every request
// answers finalText directly.
type browserProvider struct {
	*httptest.Server
	mu        sync.Mutex
	requests  int
	toolCalls int
	canceled  int
	finalText string
	toolMode  bool
}

func newBrowserProvider(t *testing.T, toolMode bool, finalText string) *browserProvider {
	t.Helper()
	provider := &browserProvider{toolMode: toolMode, finalText: finalText}
	provider.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var wire struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
			Stream bool `json:"stream"`
		}
		if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
			http.Error(w, "bad request body", http.StatusBadRequest)
			return
		}
		sawTool := false
		slowTurn := false
		for _, message := range wire.Messages {
			if message.Role == "tool" {
				sawTool = true
			}
			if message.Role == "user" && strings.Contains(message.Content, "slow turn") {
				slowTurn = true
			}
		}
		provider.mu.Lock()
		provider.requests++
		index := provider.requests
		wantTool := provider.toolMode && !sawTool && !slowTurn
		if wantTool {
			provider.toolCalls++
		}
		finalText := provider.finalText
		provider.mu.Unlock()

		if !wire.Stream {
			http.Error(w, "browser smoke expects streaming requests", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		if slowTurn {
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"working-\"}}]}\n\n")
			flusher.Flush()
			// Hold the turn open until the browser's Stop cancels it.
			select {
			case <-r.Context().Done():
				provider.mu.Lock()
				provider.canceled++
				provider.mu.Unlock()
			case <-time.After(15 * time.Second):
			}
			return
		}
		if wantTool {
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"call-smoke-1\",\"type\":\"function\",\"function\":{\"name\":\"terminal\",\"arguments\":\"{\\\"command\\\":\\\"chmod 700 .\\\"}\"}}]}}]}\n\n")
			flusher.Flush()
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
		} else {
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%q}}]}\n\n", finalText)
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

func (p *browserProvider) counts() (requests, toolCalls int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.requests, p.toolCalls
}

func (p *browserProvider) canceledCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.canceled
}

type browserServeProcess struct {
	cmd    *exec.Cmd
	stderr *bytes.Buffer
}

func browserFreePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve loopback port: %v", err)
	}
	defer func() { _ = listener.Close() }()
	return listener.Addr().(*net.TCPAddr).Port
}

func startBrowserServe(t *testing.T, binary, home, listen string) *browserServeProcess {
	t.Helper()
	cmd := exec.Command(binary, "serve", "--listen", "tcp://"+listen)
	cmd.Env = e2eHomeEnv(t, home)
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	cmd.Stdout = stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start serve: %v", err)
	}
	return &browserServeProcess{cmd: cmd, stderr: stderr}
}

func stopBrowserProcess(t *testing.T, process *browserServeProcess, label string) {
	t.Helper()
	if process == nil || process.cmd.Process == nil {
		return
	}
	_ = process.cmd.Process.Signal(os.Interrupt)
	done := make(chan error, 1)
	go func() { done <- process.cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		_ = process.cmd.Process.Kill()
		<-done
		t.Errorf("%s did not exit after interrupt\n%s", label, process.stderr.String())
	}
}

func waitBrowserHealth(t *testing.T, baseURL string) {
	t.Helper()
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		response, err := client.Get(baseURL + "/healthz")
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("serve did not become healthy on %s", baseURL)
}

func readBrowserToken(t *testing.T, home string) string {
	t.Helper()
	path := filepath.Join(home, "run", "api.token")
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil {
			if token := strings.TrimSpace(string(data)); token != "" {
				return token
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("TCP token file %s was not created", path)
	return ""
}

type browserCDPMessage struct {
	ID        int64            `json:"id,omitempty"`
	Method    string           `json:"method,omitempty"`
	Params    json.RawMessage  `json:"params,omitempty"`
	Result    json.RawMessage  `json:"result,omitempty"`
	Error     *browserCDPError `json:"error,omitempty"`
	SessionID string           `json:"sessionId,omitempty"`
}

type browserCDPError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// browserCDP is a minimal DevTools pipe client: NUL-delimited JSON on the two
// inherited descriptors, with flattened target sessions.
type browserCDP struct {
	t        *testing.T
	cmd      *exec.Cmd
	write    *os.File
	messages chan browserCDPMessage
	pending  []browserCDPMessage
	nextID   int64
	session  string
}

func startBrowserCDP(t *testing.T, chrome string) *browserCDP {
	t.Helper()
	cmdRead, writeCmd, err := os.Pipe()
	if err != nil {
		t.Fatalf("create command pipe: %v", err)
	}
	readResp, writeResp, err := os.Pipe()
	if err != nil {
		t.Fatalf("create response pipe: %v", err)
	}
	userDataDir := t.TempDir()
	cmd := exec.Command(chrome,
		"--headless=new",
		"--disable-gpu",
		"--no-sandbox",
		"--disable-dev-shm-usage",
		"--no-first-run",
		"--disable-extensions",
		"--remote-debugging-pipe",
		"--user-data-dir="+userDataDir,
		"about:blank",
	)
	cmd.ExtraFiles = []*os.File{cmdRead, writeResp}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start chrome: %v", err)
	}
	_ = cmdRead.Close()
	_ = writeResp.Close()

	client := &browserCDP{
		t:        t,
		cmd:      cmd,
		write:    writeCmd,
		messages: make(chan browserCDPMessage, 256),
	}
	t.Cleanup(func() {
		_ = writeCmd.Close()
		_ = readResp.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if t.Failed() && stderr.Len() > 0 {
			t.Logf("chrome stderr:\n%s", stderr.String())
		}
	})
	go func() {
		reader := bufio.NewReader(readResp)
		for {
			data, err := reader.ReadBytes(0)
			if err != nil {
				close(client.messages)
				return
			}
			var message browserCDPMessage
			if json.Unmarshal(data[:len(data)-1], &message) != nil {
				continue
			}
			client.messages <- message
		}
	}()

	created := client.call("Target.createTarget", map[string]any{"url": "about:blank"})
	var createdResult struct {
		TargetID string `json:"targetId"`
	}
	if err := json.Unmarshal(created, &createdResult); err != nil || createdResult.TargetID == "" {
		t.Fatalf("createTarget result = %s, err = %v", created, err)
	}
	attached := client.call("Target.attachToTarget", map[string]any{
		"targetId": createdResult.TargetID,
		"flatten":  true,
	})
	var attachedResult struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(attached, &attachedResult); err != nil || attachedResult.SessionID == "" {
		t.Fatalf("attachToTarget result = %s, err = %v", attached, err)
	}
	client.session = attachedResult.SessionID
	client.call("Page.enable", nil)
	client.call("Runtime.enable", nil)
	return client
}

func (c *browserCDP) read(timeout time.Duration) browserCDPMessage {
	c.t.Helper()
	select {
	case message, ok := <-c.messages:
		if !ok {
			c.t.Fatalf("chrome devtools pipe closed")
		}
		return message
	case <-time.After(timeout):
		c.t.Fatalf("timed out waiting for a chrome devtools message")
	}
	return browserCDPMessage{}
}

func (c *browserCDP) call(method string, params any) json.RawMessage {
	c.t.Helper()
	c.nextID++
	id := c.nextID
	message := map[string]any{"id": id, "method": method}
	if params != nil {
		message["params"] = params
	}
	if c.session != "" {
		message["sessionId"] = c.session
	}
	data, err := json.Marshal(message)
	if err != nil {
		c.t.Fatalf("encode %s: %v", method, err)
	}
	if _, err := c.write.Write(append(data, 0)); err != nil {
		c.t.Fatalf("write %s: %v", method, err)
	}
	for {
		reply := c.read(30 * time.Second)
		if reply.ID == id {
			if reply.Error != nil {
				c.t.Fatalf("cdp %s: %s", method, reply.Error.Message)
			}
			return reply.Result
		}
		c.pending = append(c.pending, reply)
	}
}

func (c *browserCDP) waitEvent(method string, timeout time.Duration) browserCDPMessage {
	c.t.Helper()
	for index, message := range c.pending {
		if message.Method == method {
			c.pending = append(c.pending[:index], c.pending[index+1:]...)
			return message
		}
	}
	deadline := time.Now().Add(timeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			c.t.Fatalf("timed out waiting for %s", method)
		}
		message := c.read(remaining)
		if message.Method == method {
			return message
		}
		c.pending = append(c.pending, message)
	}
}

func (c *browserCDP) navigate(url string) {
	c.t.Helper()
	c.call("Page.navigate", map[string]any{"url": url})
	c.waitEvent("Page.loadEventFired", 20*time.Second)
}

// evaluate runs one async expression in the page and returns its JSON value.
func (c *browserCDP) evaluate(expression string) json.RawMessage {
	c.t.Helper()
	result := c.call("Runtime.evaluate", map[string]any{
		"expression":    expression,
		"awaitPromise":  true,
		"returnByValue": true,
		"userGesture":   true,
	})
	var evaluated struct {
		Result struct {
			Type  string          `json:"type"`
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception *struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(result, &evaluated); err != nil {
		c.t.Fatalf("decode Runtime.evaluate result %s: %v", result, err)
	}
	if evaluated.ExceptionDetails != nil {
		detail := evaluated.ExceptionDetails.Text
		if evaluated.ExceptionDetails.Exception != nil && evaluated.ExceptionDetails.Exception.Description != "" {
			detail = evaluated.ExceptionDetails.Exception.Description
		}
		c.t.Fatalf("page expression failed: %s", detail)
	}
	return evaluated.Result.Value
}

// browserPrelude is shared by both scenarios: submit the token through the
// real dialog, open Chat, and wait for the mode badge.
const browserPrelude = `
  const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
  const waitFor = async (label, fn, ms = 25000) => {
    const end = Date.now() + ms;
    while (Date.now() < end) {
      const value = fn();
      if (value) return value;
      await sleep(100);
    }
    throw new Error("timeout waiting for " + label + "; status=" +
      (document.querySelector("#chat-status") || {}).textContent);
  };
  document.querySelector("#token-input").value = TOKEN;
  document.querySelector("#token-form").requestSubmit();
  await waitFor("token accepted", () =>
    sessionStorage.getItem("shelton.token") === TOKEN &&
    (document.querySelector("#conn-status").textContent || "").includes("Connected"));
  document.querySelector('[data-tab="chat"]').click();
`

func browserExpression(script string, token string) string {
	quoted := strings.TrimSpace(token)
	if encoded, err := json.Marshal(quoted); err == nil {
		quoted = string(encoded)
	}
	return "(async () => {\n  const TOKEN = " + quoted + ";\n" + script + "\n})()"
}

func TestWebChatBrowserSmoke(t *testing.T) {
	if os.Getenv("SHELTON_WEB_BROWSER_SMOKE") != "1" {
		t.Skip("set SHELTON_WEB_BROWSER_SMOKE=1 to run the headless Chrome acceptance")
	}
	chromePath := ""
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if path, err := exec.LookPath(name); err == nil {
			chromePath = path
			break
		}
	}
	if chromePath == "" {
		t.Skip("no Chrome or Chromium on PATH")
	}
	binary := buildE2EBinary(t)

	t.Run("control plane", func(t *testing.T) {
		home := t.TempDir()
		workspace := t.TempDir()
		provider := newBrowserProvider(t, true, "**approval-ok**")
		writeBrowserConfig(t, home, workspace, provider.URL, true)

		port := browserFreePort(t)
		listen := fmt.Sprintf("127.0.0.1:%d", port)
		baseURL := "http://" + listen
		process := startBrowserServe(t, binary, home, listen)
		defer stopBrowserProcess(t, process, "control-plane serve")
		waitBrowserHealth(t, baseURL)
		token := readBrowserToken(t, home)

		chrome := startBrowserCDP(t, chromePath)
		chrome.navigate(baseURL + "/dashboard/")
		script := browserPrelude + `
  await waitFor("control plane mode", () =>
    (document.querySelector("#chat-mode").textContent || "") === "control plane");
  document.querySelector("#chat-input").value = "browser smoke";
  document.querySelector("#chat-form").requestSubmit();
  await waitFor("approval card", () => document.querySelector(".chat-approval-actions button"));
  document.querySelector(".chat-approval-actions button").click();
  await waitFor("final reply", () =>
    (document.querySelector("#chat-log").textContent || "").includes("approval-ok"));
  const logText = document.querySelector("#chat-log").textContent;
  const approvals = document.querySelectorAll(".chat-approval").length;
  const markdownStrong = document.querySelectorAll(".markdown-body strong").length;
  const chatLogHeight = document.querySelector("#chat-log").getBoundingClientRect().height;
  const chatPanelHeight = document.querySelector("#tab-chat").getBoundingClientRect().height;
  document.querySelector("#chat-new").click();
  await waitFor("new session", () =>
    (document.querySelector("#chat-log").textContent || "").includes("No messages in this session"));
  const afterNew = document.querySelector("#chat-log").textContent;
  document.querySelector("#chat-input").value = "slow turn";
  document.querySelector("#chat-form").requestSubmit();
  await waitFor("slow turn running", () =>
    (document.querySelector("#chat-status").textContent || "").includes("Running"));
  document.querySelector("#chat-stop").click();
  await waitFor("canceled turn", () =>
    !(document.querySelector("#chat-log").textContent || "").includes("working-"));
  return {
    mode: document.querySelector("#chat-mode").textContent,
    workspace: document.querySelector("#chat-workspace").textContent,
    logText: logText,
    approvals: approvals,
    markdownStrong: markdownStrong,
    chatLogHeight: chatLogHeight,
    chatPanelHeight: chatPanelHeight,
    afterNew: afterNew,
    afterStop: document.querySelector("#chat-log").textContent,
    tokenSaved: sessionStorage.getItem("shelton.token") === TOKEN,
  };
`
		value := chrome.evaluate(browserExpression(script, token))
		var report struct {
			Mode            string  `json:"mode"`
			Workspace       string  `json:"workspace"`
			LogText         string  `json:"logText"`
			Approvals       int     `json:"approvals"`
			MarkdownStrong  int     `json:"markdownStrong"`
			ChatLogHeight   float64 `json:"chatLogHeight"`
			ChatPanelHeight float64 `json:"chatPanelHeight"`
			AfterNew        string  `json:"afterNew"`
			AfterStop       string  `json:"afterStop"`
			TokenSaved      bool    `json:"tokenSaved"`
		}
		if err := json.Unmarshal(value, &report); err != nil {
			t.Fatalf("decode page report %s: %v", value, err)
		}
		if report.Mode != "control plane" {
			t.Errorf("chat mode = %q, want control plane", report.Mode)
		}
		if !strings.Contains(report.Workspace, workspace) {
			t.Errorf("workspace badge = %q, want it to contain %q", report.Workspace, workspace)
		}
		if !strings.Contains(report.LogText, "browser smoke") || !strings.Contains(report.LogText, "approval-ok") {
			t.Errorf("chat log did not show the user turn and reply: %q", report.LogText)
		}
		if report.Approvals != 1 {
			t.Errorf("approval cards = %d, want 1", report.Approvals)
		}
		if report.MarkdownStrong == 0 {
			t.Error("assistant Markdown was not rendered as a strong element")
		}
		if report.ChatLogHeight >= report.ChatPanelHeight-80 {
			t.Errorf("chat log height %.1f does not follow content (panel %.1f)",
				report.ChatLogHeight, report.ChatPanelHeight)
		}
		if !strings.Contains(report.AfterNew, "No messages") {
			t.Errorf("new session did not clear the transcript: %q", report.AfterNew)
		}
		if !strings.Contains(report.AfterStop, "slow turn") {
			t.Errorf("stopped turn is missing from the refreshed transcript: %q", report.AfterStop)
		}
		if !report.TokenSaved {
			t.Error("token is not stored in sessionStorage")
		}
		requests, toolCalls := provider.counts()
		if requests != 3 || toolCalls != 1 {
			t.Errorf("provider requests = %d tool calls = %d, want 3 and 1 (no double submit)", requests, toolCalls)
		}
		deadline := time.Now().Add(5 * time.Second)
		for provider.canceledCount() == 0 && time.Now().Before(deadline) {
			time.Sleep(25 * time.Millisecond)
		}
		if canceled := provider.canceledCount(); canceled != 1 {
			t.Errorf("provider canceled streams = %d, want 1", canceled)
		}
	})

	t.Run("control plane disabled", func(t *testing.T) {
		home := t.TempDir()
		workspace := t.TempDir()
		provider := newBrowserProvider(t, false, "reply-legacy")
		writeBrowserConfig(t, home, workspace, provider.URL, false)

		port := browserFreePort(t)
		listen := fmt.Sprintf("127.0.0.1:%d", port)
		baseURL := "http://" + listen
		process := startBrowserServe(t, binary, home, listen)
		defer stopBrowserProcess(t, process, "legacy serve")
		waitBrowserHealth(t, baseURL)
		token := readBrowserToken(t, home)

		chrome := startBrowserCDP(t, chromePath)
		chrome.navigate(baseURL + "/dashboard/")
		script := browserPrelude + `
  await waitFor("legacy mode", () =>
    (document.querySelector("#chat-mode").textContent || "") === "legacy");
  document.querySelector("#chat-input").value = "browser legacy";
  document.querySelector("#chat-form").requestSubmit();
  await waitFor("legacy reply", () =>
    (document.querySelector("#chat-log").textContent || "").includes("reply-legacy"));
  document.querySelector("#chat-input").value = "/status";
  document.querySelector("#chat-form").requestSubmit();
  await waitFor("slash rejection", () =>
    !document.querySelector("#chat-error").hidden &&
    (document.querySelector("#chat-error").textContent || "").includes("Control plane is disabled"));
  return {
    mode: document.querySelector("#chat-mode").textContent,
    logText: document.querySelector("#chat-log").textContent,
    errorText: document.querySelector("#chat-error").textContent,
  };
`
		value := chrome.evaluate(browserExpression(script, token))
		var report struct {
			Mode      string `json:"mode"`
			LogText   string `json:"logText"`
			ErrorText string `json:"errorText"`
		}
		if err := json.Unmarshal(value, &report); err != nil {
			t.Fatalf("decode page report %s: %v", value, err)
		}
		if report.Mode != "legacy" {
			t.Errorf("chat mode = %q, want legacy", report.Mode)
		}
		if !strings.Contains(report.LogText, "browser legacy") || !strings.Contains(report.LogText, "reply-legacy") {
			t.Errorf("legacy chat log = %q", report.LogText)
		}
		if !strings.Contains(report.ErrorText, "Control plane is disabled") {
			t.Errorf("slash command rejection = %q", report.ErrorText)
		}
		requests, _ := provider.counts()
		if requests != 1 {
			t.Errorf("provider requests = %d, want 1", requests)
		}
	})
}

func writeBrowserConfig(t *testing.T, home, workspace, providerURL string, controlPlane bool) {
	t.Helper()
	enabled := "false"
	if controlPlane {
		enabled = "true"
	}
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
gateway:
  control_plane:
    enabled: %s
logging:
  level: warn
  format: text
  file: '${SHELTON_HOME}/logs/shelton.log'
`, providerURL, workspace, enabled)
	writeE2EFile(t, filepath.Join(home, "config.yaml"), config, 0o600)
	writeE2EFile(t, filepath.Join(home, ".env"), "E2E_API_KEY="+e2eAPIKey+"\n", 0o600)
}
