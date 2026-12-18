package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"shelton/internal/app/kernel"
	"shelton/internal/app/localplane"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/command"
	"shelton/internal/gateway"
	"shelton/internal/localapi"
	"shelton/internal/localapi/localapitest"
	"shelton/internal/policy"
	"shelton/internal/session"
)

// writeControlPlaneCommandConfig enables the control plane and shortens the
// protected tail so two turns are enough for a real /compact.
func writeControlPlaneCommandConfig(t *testing.T, home, baseURL string) {
	t.Helper()
	content := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: %q
context:
  protect_last_n: 2
gateway:
  control_plane:
    enabled: true
`, baseURL)
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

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
			managed.state.Actor().State() == session.StateIdle && managed.state.Actor().Pending() == 0 {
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

	sessionView, err := plane.Command(ctx, key, "/session", false)
	if err != nil {
		t.Fatalf("Command(/session) error = %v", err)
	}
	for _, want := range []string{"session: ", "key: " + key, "workspace: ", "context: "} {
		if !strings.Contains(sessionView.Text, want) {
			t.Errorf("/session text = %q, want substring %q", sessionView.Text, want)
		}
	}
	budgetView, err := plane.Command(ctx, key, "/budget", false)
	if err != nil {
		t.Fatalf("Command(/budget) error = %v", err)
	}
	for _, want := range []string{"turn tokens: ", "conversation tokens: ", "limits: tokens="} {
		if !strings.Contains(budgetView.Text, want) {
			t.Errorf("/budget text = %q, want substring %q", budgetView.Text, want)
		}
	}

	doctorView, err := plane.Command(ctx, key, "/doctor", false)
	if err != nil || !strings.Contains(doctorView.Text, "doctor: profile=") {
		t.Fatalf("/doctor = %q err=%v", doctorView.Text, err)
	}
	logsView, err := plane.Command(ctx, key, "/logs 5", false)
	if err != nil || !strings.Contains(logsView.Text, "logs") {
		t.Fatalf("/logs = %q err=%v", logsView.Text, err)
	}
	sessionsView, err := plane.Command(ctx, key, "/sessions 5", false)
	if err != nil || !strings.Contains(sessionsView.Text, "sessions:") {
		t.Fatalf("/sessions = %q err=%v", sessionsView.Text, err)
	}
	findView, err := plane.Command(ctx, key, "/find no-such-marker-xyz", false)
	if err != nil || !strings.Contains(findView.Text, "no matches") {
		t.Fatalf("/find = %q err=%v", findView.Text, err)
	}
	resumeView, err := plane.Command(ctx, key, "/resume "+status.SessionID, false)
	if err != nil || !strings.Contains(resumeView.Text, "resume target:") {
		t.Fatalf("/resume = %q err=%v", resumeView.Text, err)
	}

	help, err := plane.Command(ctx, key, "/help", false)
	if err != nil {
		t.Fatalf("Command(/help) error = %v", err)
	}
	if help.Outcome != localapi.CommandOutcomeHandled {
		t.Fatalf("/help outcome = %q, want handled", help.Outcome)
	}
	for _, want := range []string{
		"Shelton commands:",
		"/approve",
		"/queue",
		"/resume and /exit are only available in standalone chat.",
	} {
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
	if managed == nil || managed.state.Actor().SessionID() != created.SessionID {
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

	model, err := plane.Command(ctx, key, "/model", false)
	if err != nil {
		t.Fatalf("Command(/model) error = %v", err)
	}
	if model.Outcome != localapi.CommandOutcomeHandled || model.Name != "model" ||
		!strings.HasPrefix(model.Text, "model: ") {
		t.Fatalf("/model response = %#v", model)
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
		outcome policy.ApprovalOutcome
		err     error
	}
	resolved := make(chan approvalResult, 1)
	go func() {
		outcome, requestErr := runtime.approvals.Decide(context.Background(), policy.ApprovalTicket{
			ID:       "appr-cross-1",
			Scope:    policy.ExecutionScope{SessionID: ownerStatus.SessionID},
			ToolName: "terminal", ToolCallID: "call-cross",
			Command: "chmod 777 file", Risk: policy.RiskDangerous,
			IsShell: true, RequestHash: "test",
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
	api, err := localapitest.NewLegacyServer(localapitest.Options{
		Runtime:  runtime,
		Commands: plane,
		Token:    "test-token",
		Version:  "test",
		Logger:   runtime.Logger(),
	})
	if err != nil {
		t.Fatalf("localapitest.NewLegacyServer() error = %v", err)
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
		outcome policy.ApprovalOutcome
		err     error
	}
	resolved := make(chan approvalResult, 1)
	go func() {
		outcome, requestErr := runtime.approvals.Decide(context.Background(), policy.ApprovalTicket{
			ID:       "appr-attach-1",
			Scope:    policy.ExecutionScope{SessionID: ownerStatus.SessionID},
			ToolName: "terminal", ToolCallID: "call-attach",
			Command: "chmod 777 file", Risk: policy.RiskDangerous,
			IsShell: true, RequestHash: "test",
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

// TestLocalCommandPlaneReadOnlyAndCompactCommands covers the control-plane
// handlers at the plane level: /skills and /memory render the same summaries as
// standalone chat, /skills reload rebuilds the frozen snapshot, and /compact
// creates a child segment and reports the new session id.
func TestLocalCommandPlaneReadOnlyAndCompactCommands(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeControlPlaneCommandConfig(t, home, fake.URL)
	writeAppSkill(t, home, "attach-helper", "helps attached clients", "body")
	writeAppMemory(t, home, "MEMORY.md", "alpha memory entry\n")
	writeAppMemory(t, home, "USER.md", "beta user entry\n")

	runtime := openTestRuntime(t, home)
	plane, err := newLocalCommandPlane(runtime)
	if err != nil {
		t.Fatalf("newLocalCommandPlane() error = %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	key := runtimeTestKey

	skills, err := plane.Command(ctx, key, "/skills", false)
	if err != nil {
		t.Fatalf("Command(/skills) error = %v", err)
	}
	if skills.Outcome != localapi.CommandOutcomeHandled || skills.Name != "skills" {
		t.Fatalf("/skills response = %#v", skills)
	}
	for _, want := range []string{"skills: 1 active", "attach-helper - helps attached clients"} {
		if !strings.Contains(skills.Text, want) {
			t.Errorf("/skills text = %q, want substring %q", skills.Text, want)
		}
	}

	reload, err := plane.Command(ctx, key, "/skills reload", false)
	if err != nil {
		t.Fatalf("Command(/skills reload) error = %v", err)
	}
	if reload.Outcome != localapi.CommandOutcomeHandled ||
		!strings.Contains(reload.Text, "skills reloaded") ||
		!strings.Contains(reload.Text, "attach-helper") {
		t.Fatalf("/skills reload response = %#v", reload)
	}
	if len(fake.captured()) != 0 {
		t.Fatalf("/skills reload reached the provider")
	}

	memory, err := plane.Command(ctx, key, "/memory", false)
	if err != nil {
		t.Fatalf("Command(/memory) error = %v", err)
	}
	if memory.Outcome != localapi.CommandOutcomeHandled || memory.Name != "memory" {
		t.Fatalf("/memory response = %#v", memory)
	}
	for _, want := range []string{"memory: ", "alpha memory entry", "user: ", "beta user entry"} {
		if !strings.Contains(memory.Text, want) {
			t.Errorf("/memory text = %q, want substring %q", memory.Text, want)
		}
	}

	empty, err := plane.Command(ctx, key, "/compact", false)
	if err != nil {
		t.Fatalf("Command(/compact empty) error = %v", err)
	}
	if empty.Outcome != localapi.CommandOutcomeHandled || empty.Text != "nothing to compact" {
		t.Fatalf("/compact empty response = %#v", empty)
	}

	for i, message := range []string{"first message", "second message"} {
		response, err := plane.Command(ctx, key, message, false)
		if err != nil {
			t.Fatalf("Command(%q) error = %v", message, err)
		}
		if response.Outcome != localapi.CommandOutcomeMessage {
			t.Fatalf("message response = %#v", response)
		}
		waitProviderRequestsAndIdle(t, runtime, key, fake, i+1, 15*time.Second)
	}

	managed := runtime.lookupSession(key)
	if managed == nil {
		t.Fatal("runtime has no managed session")
	}
	before := managed.state.Actor().SessionID()
	compacted, err := plane.Command(ctx, key, "/compact", false)
	if err != nil {
		t.Fatalf("Command(/compact) error = %v", err)
	}
	if compacted.Outcome != localapi.CommandOutcomeHandled || compacted.Name != "compact" {
		t.Fatalf("/compact response = %#v", compacted)
	}
	if !strings.Contains(compacted.Text, "compacted (summarized 2 messages)") ||
		!strings.Contains(compacted.Text, "context: ") ||
		strings.Contains(compacted.Text, "session ") ||
		strings.Contains(compacted.Text, "previous session") {
		t.Errorf("/compact text = %q", compacted.Text)
	}
	// The public session id is stable across compaction; only the internal
	// active segment changes. The /status command still reports the initial
	// stable id captured earlier in this test.
	status, err := plane.Command(ctx, key, "/status", false)
	if err != nil {
		t.Fatalf("Command(/status) error = %v", err)
	}
	if compacted.SessionID == "" || compacted.SessionID != before {
		t.Errorf("/compact session = %q, want stable %q", compacted.SessionID, before)
	}
	if !strings.Contains(status.Text, "session: "+before) {
		t.Errorf("/status text = %q, want stable session %q", status.Text, before)
	}
	sessionView, err := plane.Command(ctx, key, "/session", false)
	if err != nil {
		t.Fatalf("Command(/session) error = %v", err)
	}
	if !strings.Contains(sessionView.Text, "session: "+before) ||
		strings.Contains(sessionView.Text, "conversation:") {
		t.Errorf("/session text = %q, want stable session %q without binding fields",
			sessionView.Text, before)
	}
	actorID := managed.state.Actor().SessionID()
	if actorID == before {
		t.Errorf("actor session = %q, want a new internal segment", actorID)
	}
	if compacted.SessionID == actorID {
		t.Errorf("public session id = %q, must not expose active segment", compacted.SessionID)
	}
	// Legacy segment identifiers resolve to the same stable public id.
	resolved, err := runtime.ResolveSession(ctx, actorID)
	if err != nil {
		t.Fatalf("ResolveSession(legacy segment) error = %v", err)
	}
	if resolved.SessionID != before || resolved.SessionKey != key {
		t.Errorf("ResolveSession(legacy segment) = %+v, want stable %q key %q",
			resolved, before, key)
	}
	if stable, err := runtime.store.PublicSessionID(ctx, actorID); err != nil || stable != before {
		t.Errorf("PublicSessionID(legacy segment) = %q, %v, want %q", stable, err, before)
	}
	binding, err := runtime.store.Binding(ctx, key)
	if err != nil {
		t.Fatalf("Binding() error = %v", err)
	}
	if binding.ActiveSessionID != actorID {
		t.Errorf("binding active session = %q, want %q",
			binding.ActiveSessionID, actorID)
	}
	if got := len(fake.captured()); got != 3 {
		t.Errorf("provider requests = %d, want 2 turns + 1 summary", got)
	}
}

// TestLocalCommandPlaneModelSwitch verifies /model display, a persisted
// switch on the active segment, rejection of an invalid target without state
// change, and that the next turn actually uses the new model.
func TestLocalCommandPlaneModelSwitch(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeControlPlaneCommandConfig(t, home, fake.URL)

	runtime := openTestRuntime(t, home)
	plane, err := newLocalCommandPlane(runtime)
	if err != nil {
		t.Fatalf("newLocalCommandPlane() error = %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	key := runtimeTestKey

	show, err := plane.Command(ctx, key, "/model", false)
	if err != nil {
		t.Fatalf("Command(/model) error = %v", err)
	}
	if show.Outcome != localapi.CommandOutcomeHandled || show.Text != "model: local/test-model" {
		t.Fatalf("/model response = %#v", show)
	}

	switched, err := plane.Command(ctx, key, "/model local/other-model", false)
	if err != nil {
		t.Fatalf("Command(/model switch) error = %v", err)
	}
	if switched.Outcome != localapi.CommandOutcomeHandled ||
		switched.Text != "model: local/other-model" {
		t.Fatalf("/model switch response = %#v", switched)
	}
	managed := runtime.lookupSession(key)
	if managed == nil {
		t.Fatal("runtime has no managed session")
	}
	if got := managed.currentModel(); got != "local/other-model" {
		t.Errorf("runtime model = %q, want local/other-model", got)
	}
	stored, err := runtime.store.GetSession(ctx, managed.state.Actor().SessionID())
	if err != nil {
		t.Fatalf("GetSession() error = %v", err)
	}
	if stored.Model != "local/other-model" {
		t.Errorf("persisted model = %q, want local/other-model", stored.Model)
	}

	invalid, err := plane.Command(ctx, key, "/model local/", false)
	if err != nil {
		t.Fatalf("Command(invalid /model) error = %v", err)
	}
	if invalid.Outcome != localapi.CommandOutcomeHandled ||
		!strings.Contains(invalid.Text, "cannot switch model") {
		t.Fatalf("invalid /model response = %#v", invalid)
	}
	if got := managed.currentModel(); got != "local/other-model" {
		t.Errorf("model after rejection = %q, want local/other-model", got)
	}
	stored, err = runtime.store.GetSession(ctx, managed.state.Actor().SessionID())
	if err != nil {
		t.Fatalf("GetSession() after rejection error = %v", err)
	}
	if stored.Model != "local/other-model" {
		t.Errorf("persisted model after rejection = %q", stored.Model)
	}

	if _, err := plane.Command(ctx, key, "hello after switch", false); err != nil {
		t.Fatalf("Command(message) error = %v", err)
	}
	waitProviderRequestsAndIdle(t, runtime, key, fake, 1, 15*time.Second)
	models := fake.capturedModels()
	if len(models) != 1 || models[0] != "other-model" {
		t.Errorf("provider models = %v, want [other-model]", models)
	}
}

// TestModelSwitchPersistsAcrossRuntimeRestart switches the model on the active
// segment, restarts the runtime, and verifies both the display and the next
// provider request use the persisted choice.
func TestModelSwitchPersistsAcrossRuntimeRestart(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeControlPlaneCommandConfig(t, home, fake.URL)
	key := runtimeTestKey
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	first, err := OpenRuntime(ctx, kernel.Options{Home: home, Version: "test"})
	if err != nil {
		t.Fatalf("OpenRuntime(first) error = %v", err)
	}
	firstPlane, err := newLocalCommandPlane(first)
	if err != nil {
		_ = first.Close()
		t.Fatalf("newLocalCommandPlane(first) error = %v", err)
	}
	switched, err := firstPlane.Command(ctx, key, "/model local/other-model", false)
	if err != nil {
		_ = first.Close()
		t.Fatalf("Command(/model switch) error = %v", err)
	}
	if switched.Outcome != localapi.CommandOutcomeHandled ||
		switched.Text != "model: local/other-model" {
		_ = first.Close()
		t.Fatalf("/model switch response = %#v", switched)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("first runtime Close() error = %v", err)
	}

	second, err := OpenRuntime(ctx, kernel.Options{Home: home, Version: "test"})
	if err != nil {
		t.Fatalf("OpenRuntime(second) error = %v", err)
	}
	defer func() { _ = second.Close() }()
	secondPlane, err := newLocalCommandPlane(second)
	if err != nil {
		t.Fatalf("newLocalCommandPlane(second) error = %v", err)
	}
	show, err := secondPlane.Command(ctx, key, "/model", false)
	if err != nil {
		t.Fatalf("Command(/model after restart) error = %v", err)
	}
	if show.Outcome != localapi.CommandOutcomeHandled ||
		show.Text != "model: local/other-model" {
		t.Fatalf("/model after restart = %#v", show)
	}

	if _, err := secondPlane.Command(ctx, key, "hello after restart", false); err != nil {
		t.Fatalf("Command(message after restart) error = %v", err)
	}
	waitProviderRequestsAndIdle(t, second, key, fake, 1, 15*time.Second)
	models := fake.capturedModels()
	if len(models) != 1 || models[0] != "other-model" {
		t.Errorf("provider models after restart = %v, want [other-model]", models)
	}
}

// TestPrivateOnlyCommandPolicy checks the channel gate used by /model,
// /skills, /skills reload and /memory: local/ACP/Web events pass, external
// private chats pass, and every other external shape fails closed.
func TestPrivateOnlyCommandPolicy(t *testing.T) {
	tests := []struct {
		name     string
		kind     gateway.ChannelKind
		metadata string
		want     bool
	}{
		{name: "local", kind: gateway.ChannelLocal, want: true},
		{name: "external private", kind: gateway.ChannelExternal,
			metadata: `{"chat_type":"private"}`, want: true},
		{name: "external group", kind: gateway.ChannelExternal,
			metadata: `{"chat_type":"group"}`, want: false},
		{name: "external channel", kind: gateway.ChannelExternal,
			metadata: `{"chat_type":"channel"}`, want: false},
		{name: "external missing metadata", kind: gateway.ChannelExternal, want: false},
		{name: "external malformed metadata", kind: gateway.ChannelExternal,
			metadata: `{"chat_type":`, want: false},
		{name: "internal", kind: gateway.ChannelInternal, want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := gateway.CommandRequest{Envelope: gateway.Envelope{
				Origin:  gateway.Origin{ChannelKind: test.kind},
				Content: gateway.Content{Metadata: json.RawMessage(test.metadata)},
			}}
			if got := privateOnlyAllowed(request); got != test.want {
				t.Errorf("privateOnlyAllowed() = %v, want %v", got, test.want)
			}
		})
	}

	// Each content-bearing handler must refuse a group request before it
	// touches runtime state; a nil plane therefore must not panic.
	group := gateway.CommandRequest{Envelope: gateway.Envelope{
		Origin:  gateway.Origin{ChannelKind: gateway.ChannelExternal},
		Content: gateway.Content{Metadata: json.RawMessage(`{"chat_type":"group"}`)},
	}}
	handlers := map[string]func(context.Context, gateway.CommandRequest, command.Invocation) (string, error){
		"skills": (&localplane.CommandPlane{}).HandleSkills,
		"memory": (&localplane.CommandPlane{}).HandleMemory,
		"model":  (&localplane.CommandPlane{}).HandleModel,
	}
	for name, handler := range handlers {
		text, err := handler(context.Background(), group, command.Invocation{Args: []string{"reload"}})
		if err != nil {
			t.Errorf("%s handler error = %v", name, err)
		}
		if !strings.Contains(text, "only available in private chats") {
			t.Errorf("%s group text = %q", name, text)
		}
	}
}

type gatedChatServer struct {
	*httptest.Server
	mu       sync.Mutex
	requests int
	gate     chan struct{}
}

// newGatedChatServer answers like fakeChatServer but can hold every provider
// request until release, so a test can observe a genuinely running turn.
func newGatedChatServer(t *testing.T) *gatedChatServer {
	t.Helper()
	server := &gatedChatServer{}
	server.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read body", http.StatusBadRequest)
			return
		}
		var wire struct {
			Messages []wireMessage `json:"messages"`
		}
		if err := json.Unmarshal(body, &wire); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		server.mu.Lock()
		server.requests++
		index := server.requests
		gate := server.gate
		server.mu.Unlock()
		if gate != nil {
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{
			"id": "chatcmpl-%d",
			"model": "test-model",
			"choices": [{"index": 0, "message": {"role": "assistant", "content": "reply-%d"}, "finish_reason": "stop"}],
			"usage": {"prompt_tokens": 5, "completion_tokens": 2, "total_tokens": 7}
		}`, index, index)
	}))
	t.Cleanup(server.Server.Close)
	return server
}

func (s *gatedChatServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

func (s *gatedChatServer) hold() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gate == nil {
		s.gate = make(chan struct{})
	}
}

func (s *gatedChatServer) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gate != nil {
		close(s.gate)
		s.gate = nil
	}
}

func waitProviderCount(t *testing.T, server *gatedChatServer, want int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if server.count() >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("provider requests = %d, want at least %d", server.count(), want)
}

func waitRuntimeSessionIdle(t *testing.T, runtime *Runtime, key string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		managed := runtime.lookupSession(key)
		if managed != nil && managed.state.Actor().State() == session.StateIdle &&
			managed.state.Actor().Pending() == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("runtime session %q did not become idle", key)
}

// TestAttachControlPlaneCompactSkillsMemory is the M7-05 TCP end-to-end: an
// attached client reads skills and memory, is refused /compact while a turn is
// running, and compacts once the session is idle.
func TestAttachControlPlaneCompactSkillsMemory(t *testing.T) {
	home := t.TempDir()
	fake := newGatedChatServer(t)
	writeControlPlaneCommandConfig(t, home, fake.URL)
	writeAppSkill(t, home, "attach-helper", "helps attached clients", "body")
	writeAppMemory(t, home, "MEMORY.md", "alpha attach memory\n")

	runtime := openTestRuntime(t, home)
	plane, err := newLocalCommandPlane(runtime)
	if err != nil {
		t.Fatalf("newLocalCommandPlane() error = %v", err)
	}
	api, err := localapitest.NewLegacyServer(localapitest.Options{
		Runtime:  runtime,
		Commands: plane,
		Token:    "test-token",
		Version:  "test",
		Logger:   runtime.Logger(),
	})
	if err != nil {
		t.Fatalf("localapitest.NewLegacyServer() error = %v", err)
	}
	server := httptest.NewServer(api.Handler())
	t.Cleanup(server.Close)

	key := "cli:local:attach-commands"
	input, writer := io.Pipe()
	var out, errOut syncBuffer
	done := startAttachTCP(t, home, server.URL, "test-token", key, input, &out, &errOut)
	t.Cleanup(func() { _ = writer.Close() })
	waitForOutput(t, &out, "Type /help for commands", 10*time.Second)

	for i := 1; i <= 2; i++ {
		if _, err := fmt.Fprintf(writer, "turn-%d\n", i); err != nil {
			t.Fatalf("write turn-%d: %v", i, err)
		}
		waitProviderCount(t, fake, i, 15*time.Second)
		waitForOutput(t, &out, fmt.Sprintf("reply-%d", i), 15*time.Second)
		waitRuntimeSessionIdle(t, runtime, key, 15*time.Second)
	}

	if _, err := io.WriteString(writer, "/skills\n"); err != nil {
		t.Fatalf("write /skills: %v", err)
	}
	waitForOutput(t, &out, "skills: 1 active", 10*time.Second)
	waitForOutput(t, &out, "attach-helper - helps attached clients", 10*time.Second)

	if _, err := io.WriteString(writer, "/memory\n"); err != nil {
		t.Fatalf("write /memory: %v", err)
	}
	waitForOutput(t, &out, "alpha attach memory", 10*time.Second)

	if _, err := io.WriteString(writer, "/skills reload\n"); err != nil {
		t.Fatalf("write /skills reload: %v", err)
	}
	waitForOutput(t, &out, "skills reloaded", 10*time.Second)
	if _, err := io.WriteString(writer, "/model\n"); err != nil {
		t.Fatalf("write /model: %v", err)
	}
	waitForOutput(t, &out, "model: local/test-model", 10*time.Second)
	if _, err := io.WriteString(writer, "/model local/other-model\n"); err != nil {
		t.Fatalf("write /model switch: %v", err)
	}
	waitForOutput(t, &out, "model: local/other-model", 10*time.Second)

	// Hold the third turn open so the shared idle check sees a running actor.
	fake.hold()
	if _, err := io.WriteString(writer, "blocked turn\n"); err != nil {
		t.Fatalf("write blocked turn: %v", err)
	}
	waitProviderCount(t, fake, 3, 15*time.Second)
	if _, err := io.WriteString(writer, "/compact\n"); err != nil {
		t.Fatalf("write busy /compact: %v", err)
	}
	waitForOutput(t, &errOut, "The session is busy. Send /stop before /compact.",
		10*time.Second)
	if _, err := io.WriteString(writer, "/skills reload\n"); err != nil {
		t.Fatalf("write busy /skills reload: %v", err)
	}
	waitForOutput(t, &out, "cannot reload skills:", 10*time.Second)
	if _, err := io.WriteString(writer, "/model local/other-model\n"); err != nil {
		t.Fatalf("write busy /model: %v", err)
	}
	waitForOutput(t, &errOut, "The session is busy. Send /stop before /model.",
		10*time.Second)
	fake.release()
	waitForOutput(t, &out, "reply-3", 15*time.Second)
	waitRuntimeSessionIdle(t, runtime, key, 15*time.Second)

	managed := runtime.lookupSession(key)
	if managed == nil {
		t.Fatal("runtime has no managed session")
	}
	before := managed.state.Actor().SessionID()
	if _, err := io.WriteString(writer, "/compact\n"); err != nil {
		t.Fatalf("write /compact: %v", err)
	}
	waitForOutput(t, &out, "compacted (summarized", 30*time.Second)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && managed.state.Actor().SessionID() == before {
		time.Sleep(10 * time.Millisecond)
	}
	if managed.state.Actor().SessionID() == before {
		t.Fatalf("session id stayed %q after /compact", before)
	}
	if _, err := io.WriteString(writer, "/exit\n"); err != nil {
		t.Fatalf("write /exit: %v", err)
	}
	if outcome := waitAttach(t, done); outcome.err != nil {
		t.Fatalf("Attach() error = %v", outcome.err)
	}
}
