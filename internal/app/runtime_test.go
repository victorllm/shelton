package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"shelton/internal/app/kernel"
	"testing"
	"time"

	"shelton/internal/localapi"

	"shelton/internal/localapi/localapitest"
	"shelton/internal/model"
)

const runtimeTestKey = "cli:local:test"

func openTestRuntime(t *testing.T, home string) *Runtime {
	t.Helper()
	runtime, err := OpenRuntime(context.Background(), kernel.Options{Home: home, Version: "test"})
	if err != nil {
		t.Fatalf("OpenRuntime() error = %v", err)
	}
	t.Cleanup(func() { _ = runtime.Close() })
	return runtime
}

func startTestAPI(t *testing.T, runtime *Runtime) (*httptest.Server, *localapi.Client) {
	t.Helper()
	api, err := localapitest.NewLegacyServer(localapitest.Options{
		Runtime: runtime,
		Version: "test",
		Logger:  runtime.Logger(),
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
	return server, client
}

func waitTurnFinished(t *testing.T, stream *localapi.Subscription, timeout time.Duration) []model.Event {
	t.Helper()
	deadline := time.After(timeout)
	var events []model.Event
	for {
		select {
		case event, ok := <-stream.Events():
			if !ok {
				t.Fatalf("event stream closed before turn.finished; events = %v", eventTypes(events))
			}
			events = append(events, event)
			switch event.Type {
			case model.EventTurnFinished:
				return events
			case model.EventSessionError:
				t.Fatalf("session.error event: %+v", event.Error)
			}
		case <-deadline:
			t.Fatalf("timed out waiting for turn.finished; events = %v", eventTypes(events))
		}
	}
}

// waitSessionIdle tolerates the short window between the runner publishing
// turn.finished and the actor processing the outcome. The event stream is the
// authoritative turn result; the observable state flips to idle immediately
// afterwards.
func waitSessionIdle(t *testing.T, client *localapi.Client, key string) localapi.SessionStatus {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		status, err := client.SessionStatus(context.Background(), key)
		if err != nil {
			t.Fatalf("SessionStatus() error = %v", err)
		}
		if status.State == "idle" || time.Now().After(deadline) {
			return status
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func eventTypes(events []model.Event) []model.EventType {
	types := make([]model.EventType, 0, len(events))
	for _, event := range events {
		types = append(types, event.Type)
	}
	return types
}

func lastAssistantText(t *testing.T, page localapi.Messages) string {
	t.Helper()
	for i := len(page.Messages) - 1; i >= 0; i-- {
		if page.Messages[i].Role == string(model.RoleAssistant) {
			return page.Messages[i].Text
		}
	}
	t.Fatalf("messages contain no assistant message: %+v", page.Messages)
	return ""
}

// TestRuntimeLocalAPIConversationAndRestartReuse covers the M2 acceptance path:
// a conversation runs only in the resident runtime, and a later runtime process
// that resolves the same session key resumes the persisted session.
func TestRuntimeLocalAPIConversationAndRestartReuse(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeChatConfig(t, home, fake.URL)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	runtime := openTestRuntime(t, home)
	apiServer, client := startTestAPI(t, runtime)

	stream, err := client.Subscribe(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	submitted, err := client.Submit(ctx, runtimeTestKey, "hello", false)
	if err != nil {
		t.Fatalf("Submit() error = %v", err)
	}
	if submitted.SessionID == "" {
		t.Fatal("Submit() returned an empty session id")
	}
	events := waitTurnFinished(t, stream, 15*time.Second)
	last := events[len(events)-1]
	if last.Status != "completed" {
		t.Fatalf("turn.finished status = %q, want completed (events %v)", last.Status, eventTypes(events))
	}
	if first := events[0].Type; first != model.EventTurnStarted {
		t.Errorf("first event = %s, want turn.started", first)
	}

	status := waitSessionIdle(t, client, runtimeTestKey)
	if status.SessionID != submitted.SessionID {
		t.Errorf("status session = %q, want %q", status.SessionID, submitted.SessionID)
	}
	if status.State != "idle" {
		t.Errorf("state = %q, want idle", status.State)
	}
	page, err := client.Messages(ctx, runtimeTestKey, 20)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if got := lastAssistantText(t, page); got != "reply-1" {
		t.Errorf("assistant text = %q, want reply-1", got)
	}
	stream.Close()
	apiServer.Close()
	if err := runtime.Close(); err != nil {
		t.Fatalf("Runtime.Close() error = %v", err)
	}

	// A new process (simulated by a new runtime) must resume the binding.
	restarted := openTestRuntime(t, home)
	apiServer2, client2 := startTestAPI(t, restarted)
	status2, err := client2.SessionStatus(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("restarted SessionStatus() error = %v", err)
	}
	if status2.SessionID != submitted.SessionID {
		t.Errorf("restarted session = %q, want %q", status2.SessionID, submitted.SessionID)
	}
	page2, err := client2.Messages(ctx, runtimeTestKey, 20)
	if err != nil {
		t.Fatalf("restarted Messages() error = %v", err)
	}
	if got := lastAssistantText(t, page2); got != "reply-1" {
		t.Errorf("restarted history assistant = %q, want reply-1", got)
	}

	stream2, err := client2.Subscribe(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("restarted Subscribe() error = %v", err)
	}
	defer stream2.Close()
	if _, err := client2.Submit(ctx, runtimeTestKey, "again", false); err != nil {
		t.Fatalf("restarted Submit() error = %v", err)
	}
	waitTurnFinished(t, stream2, 15*time.Second)
	page3, err := client2.Messages(ctx, runtimeTestKey, 20)
	if err != nil {
		t.Fatalf("final Messages() error = %v", err)
	}
	if got := lastAssistantText(t, page3); got != "reply-2" {
		t.Errorf("final assistant = %q, want reply-2", got)
	}
	if len(page3.Messages) != 4 {
		t.Errorf("final history length = %d, want 4: %+v", len(page3.Messages), page3.Messages)
	}
	stream2.Close()
	apiServer2.Close()
}

func TestRuntimeSessionKeysAreIsolated(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeChatConfig(t, home, fake.URL)
	runtime := openTestRuntime(t, home)
	_, client := startTestAPI(t, runtime)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	const otherKey = "cli:local:other"

	streamA, err := client.Subscribe(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("Subscribe(A) error = %v", err)
	}
	defer streamA.Close()
	streamB, err := client.Subscribe(ctx, otherKey)
	if err != nil {
		t.Fatalf("Subscribe(B) error = %v", err)
	}
	defer streamB.Close()

	if _, err := client.Submit(ctx, runtimeTestKey, "for A", false); err != nil {
		t.Fatalf("Submit(A) error = %v", err)
	}
	select {
	case event := <-streamB.Events():
		t.Fatalf("session B received an event for session A: %+v", event)
	case <-time.After(300 * time.Millisecond):
	}
	waitTurnFinished(t, streamA, 15*time.Second)
	statusA, err := client.SessionStatus(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("SessionStatus(A) error = %v", err)
	}
	statusB, err := client.SessionStatus(ctx, otherKey)
	if err != nil {
		t.Fatalf("SessionStatus(B) error = %v", err)
	}
	if statusA.SessionID == statusB.SessionID {
		t.Errorf("sessions share the id %q", statusA.SessionID)
	}
}

func TestRuntimeApprovalRoundTrip(t *testing.T) {
	home := t.TempDir()
	workspace := t.TempDir()
	notes := filepath.Join(workspace, "notes.txt")
	if err := os.WriteFile(notes, []byte("private notes"), 0o644); err != nil {
		t.Fatalf("write notes: %v", err)
	}
	script := []string{
		m1ToolCallJSON(t, "call-chmod", "terminal", map[string]any{"command": "chmod 600 notes.txt"}),
		m1CompletionJSON(t, "notes updated"),
	}
	server, _ := m1CaptureServer(t, script, m1CompletionJSON(t, "unexpected"))
	writeM1Config(t, home, server.URL, workspace,
		"approvals:\n  mode: manual\n  timeout_seconds: 30\n")

	runtime := openTestRuntime(t, home)
	_, client := startTestAPI(t, runtime)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stream, err := client.Subscribe(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer stream.Close()
	submitted, err := client.Submit(ctx, runtimeTestKey, "make notes private", false)
	if err != nil {
		t.Fatalf("Submit() error = %v", err)
	}

	var approvalEvent model.Event
	deadline := time.After(10 * time.Second)
approvalLoop:
	for {
		select {
		case event, ok := <-stream.Events():
			if !ok {
				t.Fatal("event stream closed while waiting for approval")
			}
			if event.Type == model.EventApprovalRequested {
				approvalEvent = event
				break approvalLoop
			}
		case <-deadline:
			t.Fatal("timed out waiting for approval.requested")
		}
	}
	var payload struct {
		ApprovalID string `json:"approval_id"`
	}
	if err := json.Unmarshal(approvalEvent.Data, &payload); err != nil {
		t.Fatalf("decode approval payload: %v", err)
	}
	if payload.ApprovalID == "" {
		t.Fatal("approval.requested has no approval id")
	}
	if approvalEvent.SessionID != submitted.SessionID {
		t.Errorf("approval session = %q, want %q", approvalEvent.SessionID, submitted.SessionID)
	}

	status, err := client.SessionStatus(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("SessionStatus() error = %v", err)
	}
	if len(status.PendingApprovals) != 1 || status.PendingApprovals[0].ID != payload.ApprovalID {
		t.Fatalf("pending approvals = %+v, want %s", status.PendingApprovals, payload.ApprovalID)
	}

	resolved, err := client.ResolveApproval(ctx, payload.ApprovalID, "once")
	if err != nil {
		t.Fatalf("ResolveApproval() error = %v", err)
	}
	if resolved.Decision != "once" {
		t.Errorf("decision = %q, want once", resolved.Decision)
	}

	events := waitTurnFinished(t, stream, 15*time.Second)
	sawResolved := false
	for _, event := range events {
		if event.Type == model.EventApprovalResolved {
			sawResolved = true
		}
	}
	if !sawResolved {
		t.Errorf("events %v do not include approval.resolved", eventTypes(events))
	}
	info, err := os.Stat(notes)
	if err != nil {
		t.Fatalf("stat notes: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("notes mode = %o, want 600 after approval", info.Mode().Perm())
	}
}

func TestRuntimeRejectsSecondProfileLock(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeChatConfig(t, home, fake.URL)
	first := openTestRuntime(t, home)

	second, err := OpenRuntime(context.Background(), kernel.Options{Home: home, Version: "test"})
	if err == nil {
		_ = second.Close()
		t.Fatal("second OpenRuntime() succeeded, want a profile lock conflict")
	}
	if !model.IsCode(err, model.CodeConflict) {
		t.Errorf("second OpenRuntime() error code = %q, want conflict: %v", model.CodeOf(err), err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close first runtime: %v", err)
	}
	reopened := openTestRuntime(t, home)
	if reopened == nil {
		t.Fatal("runtime did not reopen after the lock was released")
	}
}

func TestTCPEndpointRequiresTokenAndWritesTokenFile(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeChatConfig(t, home, fake.URL)
	runtime := openTestRuntime(t, home)

	tokenFile := filepath.Join(t.TempDir(), "api.token")
	listener, token, written, err := openEndpoint(runtime, endpoint{network: "tcp", address: "127.0.0.1:0"}, tokenFile, false)
	if err != nil {
		t.Fatalf("openEndpoint() error = %v", err)
	}
	defer func() { _ = listener.Close() }()
	if token == "" || written != tokenFile {
		t.Fatalf("token info = token %q, file %q", token, written)
	}
	info, err := os.Stat(tokenFile)
	if err != nil {
		t.Fatalf("stat token file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("token file mode = %o, want 600", info.Mode().Perm())
	}

	api, err := localapitest.NewLegacyServer(localapitest.Options{Runtime: runtime, Token: token})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	httpServer := &http.Server{Handler: api.Handler()}
	go func() { _ = httpServer.Serve(listener) }()
	t.Cleanup(func() { _ = httpServer.Close() })

	baseURL := "http://" + listener.Addr().String()
	authorized, err := localapi.NewTCPClient(baseURL, token)
	if err != nil {
		t.Fatalf("NewTCPClient() error = %v", err)
	}
	if _, err := authorized.Health(context.Background()); err != nil {
		t.Fatalf("authorized Health() error = %v", err)
	}
	unauthorized, err := localapi.NewTCPClient(baseURL, "wrong-token")
	if err != nil {
		t.Fatalf("NewTCPClient() error = %v", err)
	}
	if _, err := unauthorized.Health(context.Background()); err == nil {
		t.Fatal("Health() with a wrong token succeeded")
	} else if apiErr, ok := err.(*localapi.APIError); !ok || apiErr.StatusCode != http.StatusUnauthorized {
		t.Errorf("wrong token error = %T %v, want 401 APIError", err, err)
	}
}

func TestResolveEndpointValidation(t *testing.T) {
	valid := []string{
		"unix:/tmp/shelton-test.sock",
		"tcp://127.0.0.1:8787",
		"tcp://localhost:8787",
		"tcp://[::1]:8787",
	}
	for _, listen := range valid {
		if _, err := resolveEndpoint(nil, "", listen); err != nil {
			t.Errorf("resolveEndpoint(%q) error = %v", listen, err)
		}
	}
	invalid := []string{
		"unix:relative.sock",
		"unix://host/tmp/api.sock",
		"tcp://0.0.0.0:8787",
		"tcp://192.0.2.1:8787",
		"tcp://example.com:8787",
		"http://127.0.0.1:8787",
		"tcp://127.0.0.1",
	}
	for _, listen := range invalid {
		if _, err := resolveEndpoint(nil, "", listen); err == nil {
			t.Errorf("resolveEndpoint(%q) succeeded, want an error", listen)
		} else if !model.IsCode(err, model.CodeInvalidInput) {
			t.Errorf("resolveEndpoint(%q) error code = %q", listen, model.CodeOf(err))
		}
	}
}

func TestWriteTokenFileIsPrivate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "api.token")
	if err := writeTokenFile(path, "abc123"); err != nil {
		t.Fatalf("writeTokenFile() error = %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat token: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 600", info.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read token: %v", err)
	}
	if string(data) != "abc123\n" {
		t.Errorf("token content = %q", data)
	}
	if token, err := readTokenFile(path); err != nil || token != "abc123" {
		t.Errorf("readTokenFile() = %q, %v", token, err)
	}
	if _, err := readTokenFile(filepath.Join(dir, "missing")); err == nil {
		t.Error("readTokenFile(missing) succeeded")
	}
	if err := writeTokenFile(path, ""); err != nil {
		t.Errorf("writeTokenFile(empty) error = %v", err)
	}
	if _, err := readTokenFile(path); err == nil {
		t.Error("readTokenFile() accepted an empty token file")
	}
}

// TestRuntimeSessionExistsIsReadOnly covers the ACP session/load probe: an
// unknown key must report false without creating a conversation or binding,
// while a key that already exists reports true.
func TestRuntimeSessionExistsIsReadOnly(t *testing.T) {
	home := t.TempDir()
	writeChatConfig(t, home, newFakeChatServer(t).URL)
	runtime := openTestRuntime(t, home)
	ctx := context.Background()
	key := "cli:local:probe"

	exists, err := runtime.SessionExists(ctx, key)
	if err != nil {
		t.Fatalf("SessionExists(unknown) error = %v", err)
	}
	if exists {
		t.Fatalf("SessionExists(unknown) = true")
	}
	if _, err := runtime.store.Binding(ctx, key); !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("Binding(unknown) error = %v, want not_found", err)
	}
	if _, err := runtime.SessionExists(ctx, "not a valid key"); err == nil {
		t.Fatalf("SessionExists(invalid key) succeeded")
	}

	if _, err := runtime.SessionStatus(ctx, key); err != nil {
		t.Fatalf("SessionStatus() error = %v", err)
	}
	exists, err = runtime.SessionExists(ctx, key)
	if err != nil {
		t.Fatalf("SessionExists(created) error = %v", err)
	}
	if !exists {
		t.Fatalf("SessionExists(created) = false")
	}
}

func TestTCPTokenReusedUntilRotated(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeChatConfig(t, home, fake.URL)
	runtime := openTestRuntime(t, home)
	tokenFile := filepath.Join(t.TempDir(), "api.token")
	l1, t1, _, err := openEndpoint(runtime, endpoint{network: "tcp", address: "127.0.0.1:0"}, tokenFile, false)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	defer l1.Close()
	l2, t2, _, err := openEndpoint(runtime, endpoint{network: "tcp", address: "127.0.0.1:0"}, tokenFile, false)
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	defer l2.Close()
	if t1 != t2 {
		t.Fatalf("token changed across restart: %q != %q", t1, t2)
	}
	l3, t3, _, err := openEndpoint(runtime, endpoint{network: "tcp", address: "127.0.0.1:0"}, tokenFile, true)
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}
	defer l3.Close()
	if t3 == t1 {
		t.Fatal("rotate did not generate a new token")
	}
}
