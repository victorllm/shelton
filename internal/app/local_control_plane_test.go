package app

import (
	"context"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shelton/internal/approval"
	"shelton/internal/gateway"
	"shelton/internal/localapi"
	"shelton/internal/session"
)

// writeControlPlaneConfig enables the v1.1 gateway control plane for tests
// that exercise the Local Channel path.
func writeControlPlaneConfig(t *testing.T, home, baseURL string) {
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
    enabled: true
`, baseURL)
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

// waitProviderRequestsAndIdle waits for both the model call and the resulting
// turn to finish. Waiting on idle alone races the actor start: a freshly
// submitted message can still be idle for a scheduling tick.
func waitProviderRequestsAndIdle(t *testing.T, runtime *Runtime, key string,
	fake *fakeChatServer, want int, timeout time.Duration,
) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		managed := runtime.lookupSession(key)
		if managed != nil && len(fake.captured()) >= want &&
			managed.actor.State() == session.StateIdle && managed.actor.Pending() == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("runtime session %q did not run %d provider request(s)", key, want)
}

func waitApprovalPending(t *testing.T, runtime *Runtime, id string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, request := range runtime.approvals.Pending() {
			if request.ID == id {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("approval %q did not become pending", id)
}

func approvalPending(runtime *Runtime, id string) bool {
	for _, request := range runtime.approvals.Pending() {
		if request.ID == id {
			return true
		}
	}
	return false
}

// TestLocalCommandPlaneUsesSharedCommandService covers the M5-06 local path:
// authenticated local transport resolves to the canonical local_owner principal,
// commands execute through the shared service, and messages still run in the
// resident runtime.
func TestLocalCommandPlaneUsesSharedCommandService(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeControlPlaneConfig(t, home, fake.URL)

	runtime := openTestRuntime(t, home)
	plane, err := newLocalCommandPlane(runtime)
	if err != nil {
		t.Fatalf("newLocalCommandPlane() error = %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	key := runtimeTestKey
	otherKey := "cli:local:other"

	status, err := plane.Command(ctx, key, "/status", false)
	if err != nil {
		t.Fatalf("Command(/status) error = %v", err)
	}
	if status.Outcome != localapi.CommandOutcomeHandled || status.Name != "status" {
		t.Fatalf("status response = %#v", status)
	}
	for _, want := range []string{"session: ", "state: idle", "pending approvals: 0"} {
		if !strings.Contains(status.Text, want) {
			t.Errorf("/status text = %q, want substring %q", status.Text, want)
		}
	}
	if status.SessionID == "" {
		t.Fatal("/status response has an empty session id")
	}
	principal, err := runtime.store.GatewayPrincipalByChannelExternalID(ctx,
		gateway.LocalChannelName, "local_owner")
	if err != nil {
		t.Fatalf("local principal was not persisted: %v", err)
	}
	principalID := principal.ID
	if principalID == "" {
		t.Fatal("local command plane did not resolve a principal")
	}

	// A different requested key must still resolve to the same canonical local
	// identity: identity comes from the transport proof, not the payload.
	if _, err := plane.Command(ctx, otherKey, "/status", false); err != nil {
		t.Fatalf("Command(other /status) error = %v", err)
	}
	again, err := runtime.store.GatewayPrincipalByChannelExternalID(ctx,
		gateway.LocalChannelName, "local_owner")
	if err != nil {
		t.Fatalf("local principal lookup after second key: %v", err)
	}
	if again.ID != principalID {
		t.Errorf("principal after second key = %q, want %q", again.ID, principalID)
	}

	help, err := plane.Command(ctx, key, "/help", false)
	if err != nil {
		t.Fatalf("Command(/help) error = %v", err)
	}
	if help.Outcome != localapi.CommandOutcomeHandled {
		t.Fatalf("/help outcome = %q, want handled", help.Outcome)
	}
	for _, want := range []string{"Shelton commands:", "/approve", "/queue"} {
		if !strings.Contains(help.Text, want) {
			t.Errorf("/help text = %q, want substring %q", help.Text, want)
		}
	}

	initialID := status.SessionID
	created, err := plane.Command(ctx, key, "/new", false)
	if err != nil {
		t.Fatalf("Command(/new) error = %v", err)
	}
	if created.Outcome != localapi.CommandOutcomeHandled || created.Name != "new" {
		t.Fatalf("/new response = %#v", created)
	}
	if !strings.HasPrefix(created.Text, "new session: ") {
		t.Errorf("/new text = %q, want new session prefix", created.Text)
	}
	if created.SessionID == "" || created.SessionID == initialID {
		t.Errorf("/new session = %q, want a new id (initial %q)", created.SessionID, initialID)
	}
	managed := runtime.lookupSession(key)
	if managed == nil || managed.actor.SessionID() != created.SessionID {
		t.Errorf("runtime actor session = %v, want %q", managed, created.SessionID)
	}

	unknown, err := plane.Command(ctx, key, "/definitely-not-a-command", false)
	if err != nil {
		t.Fatalf("Command(unknown) error = %v", err)
	}
	if unknown.Outcome != localapi.CommandOutcomeRejected ||
		unknown.Rejection != "unknown_command" {
		t.Fatalf("unknown command response = %#v", unknown)
	}
	if !strings.Contains(unknown.Text, "Unknown command") {
		t.Errorf("unknown command text = %q", unknown.Text)
	}

	unsupported, err := plane.Command(ctx, key, "/model", false)
	if err != nil {
		t.Fatalf("Command(/model) error = %v", err)
	}
	if unsupported.Outcome != localapi.CommandOutcomeRejected ||
		unsupported.Rejection != "unsupported" {
		t.Fatalf("/model response = %#v", unsupported)
	}

	noApproval, err := plane.Command(ctx, key, "/approve", false)
	if err != nil {
		t.Fatalf("Command(/approve) error = %v", err)
	}
	if noApproval.Outcome != localapi.CommandOutcomeRejected ||
		noApproval.Rejection != "not_found" {
		t.Fatalf("/approve response = %#v", noApproval)
	}

	message, err := plane.Command(ctx, key, "hello there", false)
	if err != nil {
		t.Fatalf("Command(message) error = %v", err)
	}
	if message.Outcome != localapi.CommandOutcomeMessage || message.Text != "hello there" {
		t.Fatalf("message response = %#v", message)
	}
	if message.SessionID == "" || message.Queued {
		t.Errorf("message response session = %q queued = %v", message.SessionID, message.Queued)
	}
	waitProviderRequestsAndIdle(t, runtime, key, fake, 1, 15*time.Second)
	if captured := fake.captured(); len(captured) != 1 {
		t.Fatalf("provider requests = %d, want 1", len(captured))
	}

	on, err := plane.Command(ctx, key, "/queue", false)
	if err != nil {
		t.Fatalf("Command(/queue on) error = %v", err)
	}
	if !on.QueueMode || !strings.Contains(on.Text, "queue mode on") {
		t.Fatalf("/queue enable response = %#v", on)
	}
	off, err := plane.Command(ctx, key, "/queue", false)
	if err != nil {
		t.Fatalf("Command(/queue off) error = %v", err)
	}
	if off.QueueMode || !strings.Contains(off.Text, "queue mode off") {
		t.Fatalf("/queue disable response = %#v", off)
	}

	queued, err := plane.Command(ctx, key, "/queue hello queued", false)
	if err != nil {
		t.Fatalf("Command(/queue message) error = %v", err)
	}
	if queued.Outcome != localapi.CommandOutcomeHandled || !queued.Queued {
		t.Fatalf("/queue message response = %#v", queued)
	}
	// An idle actor may dequeue and start the turn before Pending() is read,
	// so the count is a timing-dependent snapshot: accept any non-negative
	// value, but require the stable response shape.
	if !strings.HasPrefix(queued.Text, "queued (") || !strings.HasSuffix(queued.Text, " pending)") {
		t.Errorf("/queue message text = %q", queued.Text)
	}
	waitProviderRequestsAndIdle(t, runtime, key, fake, 2, 15*time.Second)
	if captured := fake.captured(); len(captured) != 2 {
		t.Fatalf("provider requests = %d, want 2", len(captured))
	}
}

// TestLocalCommandPlaneApprovalSessionIsolation verifies that an approval
// created for one local session can never be resolved through another session
// key, and that the Broker is untouched by the attempt.
func TestLocalCommandPlaneApprovalSessionIsolation(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeControlPlaneConfig(t, home, fake.URL)

	runtime := openTestRuntime(t, home)
	plane, err := newLocalCommandPlane(runtime)
	if err != nil {
		t.Fatalf("newLocalCommandPlane() error = %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	ownerKey := "cli:local:owner"
	otherKey := "cli:local:other"
	ownerStatus, err := plane.Command(ctx, ownerKey, "/status", false)
	if err != nil {
		t.Fatalf("owner /status error = %v", err)
	}
	otherStatus, err := plane.Command(ctx, otherKey, "/status", false)
	if err != nil {
		t.Fatalf("other /status error = %v", err)
	}
	if ownerStatus.SessionID == "" || otherStatus.SessionID == "" {
		t.Fatalf("session ids: owner=%q other=%q", ownerStatus.SessionID, otherStatus.SessionID)
	}

	type approvalResult struct {
		outcome approval.Outcome
		err     error
	}
	resolved := make(chan approvalResult, 1)
	go func() {
		outcome, requestErr := runtime.approvals.Request(context.Background(), approval.Request{
			ID:        "appr-cross-1",
			SessionID: ownerStatus.SessionID,
			ToolName:  "terminal",
			Command:   "chmod 777 file",
		})
		resolved <- approvalResult{outcome: outcome, err: requestErr}
	}()
	waitApprovalPending(t, runtime, "appr-cross-1", 5*time.Second)

	for _, line := range []string{"/approve appr-cross-1 once", "/deny appr-cross-1"} {
		response, err := plane.Command(ctx, otherKey, line, false)
		if err != nil {
			t.Fatalf("Command(%q) error = %v", line, err)
		}
		if response.Outcome != localapi.CommandOutcomeRejected {
			t.Fatalf("%q response = %#v, want rejected", line, response)
		}
		if response.Rejection != "not_found" {
			t.Errorf("%q rejection = %q, want not_found", line, response.Rejection)
		}
		if !approvalPending(runtime, "appr-cross-1") {
			t.Fatalf("%q touched another session's approval", line)
		}
	}

	status, err := plane.Command(ctx, ownerKey, "/status", false)
	if err != nil {
		t.Fatalf("owner /status error = %v", err)
	}
	if !strings.Contains(status.Text, "pending approvals: 1") ||
		!strings.Contains(status.Text, "appr-cross-1") {
		t.Errorf("owner /status text = %q, want the pending approval", status.Text)
	}

	approved, err := plane.Command(ctx, ownerKey, "/approve appr-cross-1 once", false)
	if err != nil {
		t.Fatalf("owner /approve error = %v", err)
	}
	if approved.Outcome != localapi.CommandOutcomeHandled {
		t.Fatalf("owner /approve response = %#v", approved)
	}
	if !strings.Contains(approved.Text, "appr-cross-1: once") {
		t.Errorf("owner /approve text = %q", approved.Text)
	}

	select {
	case result := <-resolved:
		if result.err != nil {
			t.Fatalf("approval request error = %v", result.err)
		}
		if !result.outcome.Allowed {
			t.Errorf("approval outcome = %#v, want allowed", result.outcome)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("approval request did not resolve")
	}
	if approvalPending(runtime, "appr-cross-1") {
		t.Error("approval still pending after owner resolution")
	}
}

func startAttachTCP(t *testing.T, home, serverURL, token, key string, input *io.PipeReader,
	out, errOut *syncBuffer,
) <-chan attachOutcome {
	t.Helper()
	done := make(chan attachOutcome, 1)
	go func() {
		result, err := Attach(context.Background(), AttachOptions{
			Home:       home,
			Version:    "test",
			ServerURL:  serverURL,
			Token:      token,
			SessionKey: key,
			In:         input,
			Out:        out,
			Err:        errOut,
		})
		done <- attachOutcome{result: result, err: err}
	}()
	return done
}

// TestAttachControlPlaneSessionIsolation runs attach against a control-plane
// Local API: help and approvals are served by the shared command service, and
// an attached client cannot approve another session's pending request.
func TestAttachControlPlaneSessionIsolation(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeControlPlaneConfig(t, home, fake.URL)

	runtime := openTestRuntime(t, home)
	plane, err := newLocalCommandPlane(runtime)
	if err != nil {
		t.Fatalf("newLocalCommandPlane() error = %v", err)
	}
	api, err := localapi.NewServer(localapi.Options{
		Runtime:  runtime,
		Commands: plane,
		Token:    "test-token",
		Version:  "test",
		Logger:   runtime.Logger(),
	})
	if err != nil {
		t.Fatalf("localapi.NewServer() error = %v", err)
	}
	server := httptest.NewServer(api.Handler())
	t.Cleanup(server.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, err := localapi.NewTCPClient(server.URL, "test-token")
	if err != nil {
		t.Fatalf("NewTCPClient() error = %v", err)
	}
	t.Cleanup(client.CloseIdleConnections)
	health, err := client.Health(ctx)
	if err != nil {
		t.Fatalf("Health() error = %v", err)
	}
	if !health.HasFeature(localapi.FeatureControlPlane) {
		t.Fatalf("health features = %v, want %s", health.Features, localapi.FeatureControlPlane)
	}

	ownerKey := "cli:local:owner"
	otherKey := "cli:local:other"
	ownerStatus, err := client.SessionStatus(ctx, ownerKey)
	if err != nil {
		t.Fatalf("owner SessionStatus() error = %v", err)
	}
	if _, err := client.SessionStatus(ctx, otherKey); err != nil {
		t.Fatalf("other SessionStatus() error = %v", err)
	}

	type approvalResult struct {
		outcome approval.Outcome
		err     error
	}
	resolved := make(chan approvalResult, 1)
	go func() {
		outcome, requestErr := runtime.approvals.Request(context.Background(), approval.Request{
			ID:        "appr-attach-1",
			SessionID: ownerStatus.SessionID,
			ToolName:  "terminal",
			Command:   "chmod 777 file",
		})
		resolved <- approvalResult{outcome: outcome, err: requestErr}
	}()
	waitApprovalPending(t, runtime, "appr-attach-1", 5*time.Second)

	// The attached client for another session must be rejected without touching
	// the owner's pending approval.
	otherInput, otherWriter := io.Pipe()
	var otherOut, otherErr syncBuffer
	otherDone := startAttachTCP(t, home, server.URL, "test-token", otherKey, otherInput, &otherOut, &otherErr)
	t.Cleanup(func() { _ = otherWriter.Close() })
	waitForOutput(t, &otherOut, "Type /help for commands", 10*time.Second)
	if _, err := io.WriteString(otherWriter, "/approve appr-attach-1 once\n"); err != nil {
		t.Fatalf("write approve: %v", err)
	}
	waitForOutput(t, &otherErr, "There is no pending approval for this session.", 10*time.Second)
	if !approvalPending(runtime, "appr-attach-1") {
		t.Fatal("attach in another session touched the pending approval")
	}
	if _, err := io.WriteString(otherWriter, "/help\n"); err != nil {
		t.Fatalf("write help: %v", err)
	}
	waitForOutput(t, &otherOut, "Shelton commands:", 10*time.Second)
	if _, err := io.WriteString(otherWriter, "/exit\n"); err != nil {
		t.Fatalf("write exit: %v", err)
	}
	if outcome := waitAttach(t, otherDone); outcome.err != nil {
		t.Fatalf("other Attach() error = %v", outcome.err)
	}

	// The owning session can resolve the approval through the same attach path.
	ownerInput, ownerWriter := io.Pipe()
	var ownerOut, ownerErr syncBuffer
	ownerDone := startAttachTCP(t, home, server.URL, "test-token", ownerKey, ownerInput, &ownerOut, &ownerErr)
	t.Cleanup(func() { _ = ownerWriter.Close() })
	waitForOutput(t, &ownerOut, "Type /help for commands", 10*time.Second)
	if _, err := io.WriteString(ownerWriter, "/approve appr-attach-1 once\n"); err != nil {
		t.Fatalf("write owner approve: %v", err)
	}
	waitForOutput(t, &ownerOut, "Approval appr-attach-1: once.", 10*time.Second)
	if _, err := io.WriteString(ownerWriter, "/status\n"); err != nil {
		t.Fatalf("write owner status: %v", err)
	}
	waitForOutput(t, &ownerOut, "pending approvals: 0", 10*time.Second)
	if _, err := io.WriteString(ownerWriter, "/exit\n"); err != nil {
		t.Fatalf("write owner exit: %v", err)
	}
	if outcome := waitAttach(t, ownerDone); outcome.err != nil {
		t.Fatalf("owner Attach() error = %v", outcome.err)
	}

	select {
	case result := <-resolved:
		if result.err != nil {
			t.Fatalf("approval request error = %v", result.err)
		}
		if !result.outcome.Allowed {
			t.Errorf("approval outcome = %#v, want allowed", result.outcome)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("approval request did not resolve")
	}
	if approvalPending(runtime, "appr-attach-1") {
		t.Error("approval still pending after owner resolution")
	}
}

// TestChatControlPlaneSequentialCommands verifies standalone chat routes slash
// commands through the embedded gateway service when the flag is enabled.
func TestChatControlPlaneSequentialCommands(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeControlPlaneConfig(t, home, fake.URL)

	input := strings.Join([]string{
		"/help",
		"/status",
		"/model",
		"/new",
		"hello from the embedded gateway",
		"/queue",
		"/definitely-not-a-command",
		"/exit",
	}, "\n") + "\n"

	var out, errOut syncBuffer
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
	for _, want := range []string{
		"Shelton commands:",
		"/approve",
		"session: ",
		"model: local/test-model",
		"usage: /queue <message>",
		"reply-1",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("stdout = %q, want substring %q", out.String(), want)
		}
	}
	if !strings.Contains(errOut.String(), "Unknown command /definitely-not-a-command.") {
		t.Errorf("stderr = %q, want the shared unknown-command text", errOut.String())
	}
	if captured := fake.captured(); len(captured) != 1 {
		t.Errorf("provider requests = %d, want 1", len(captured))
	}
}
