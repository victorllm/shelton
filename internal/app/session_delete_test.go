package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shelton/internal/config"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/store/sqlite"
)

func requireErrorCode(t *testing.T, err error, want model.ErrorCode) {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want code %q", want)
	}
	if got := model.CodeOf(err); got != want {
		t.Fatalf("error code = %q, want %q: %v", got, want, err)
	}
}

// TestRuntimeDeleteSessionDryRunCascadeAndFreshConversation covers the online
// delete happy path: a dry run writes nothing, the real delete removes the
// conversation and its messages, the audit line carries ids/counts only, and
// the next submission starts a brand-new conversation.
func TestRuntimeDeleteSessionDryRunCascadeAndFreshConversation(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeChatConfig(t, home, fake.URL)
	runtime := openTestRuntime(t, home)
	_, client := startTestAPI(t, runtime)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	stream, err := client.Subscribe(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer stream.Close()
	const marker = "delete runtime marker"
	if _, err := client.Submit(ctx, runtimeTestKey, marker, false); err != nil {
		t.Fatalf("Submit() error = %v", err)
	}
	waitTurnFinished(t, stream, 10*time.Second)
	waitSessionIdle(t, client, runtimeTestKey)
	stream.Close()

	status, err := client.SessionStatus(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("SessionStatus() error = %v", err)
	}
	internalStatus, err := runtime.activeSessionState(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("runtime activeSessionState() error = %v", err)
	}
	oldSessionID, oldConversationID := status.SessionID, internalStatus.ConversationID
	if oldSessionID == "" || oldConversationID == "" {
		t.Fatalf("status = %+v internal = %+v", status, internalStatus)
	}

	preview, err := client.DeleteSession(ctx, runtimeTestKey, localapi.SessionDeleteRequest{DryRun: true})
	if err != nil {
		t.Fatalf("dry-run DeleteSession() error = %v", err)
	}
	if preview.Deleted || !preview.DryRun || preview.TargetConversationID != oldConversationID {
		t.Fatalf("dry-run result = %+v", preview)
	}
	if preview.Counts.Messages < 2 {
		t.Fatalf("dry-run messages = %d, want at least 2", preview.Counts.Messages)
	}

	// A dry run must leave the conversation readable.
	page, err := client.Messages(ctx, runtimeTestKey, 20)
	if err != nil {
		t.Fatalf("Messages() after dry run error = %v", err)
	}
	foundMarker := false
	for _, message := range page.Messages {
		if strings.Contains(message.Text, marker) {
			foundMarker = true
		}
	}
	if !foundMarker {
		t.Fatalf("dry run removed the marker message: %+v", page.Messages)
	}
	current, err := client.SessionStatus(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("SessionStatus() after dry run error = %v", err)
	}
	if current.SessionID != oldSessionID {
		t.Fatalf("dry run changed session id %q -> %q", oldSessionID, current.SessionID)
	}

	result, err := client.DeleteSession(ctx, runtimeTestKey, localapi.SessionDeleteRequest{Confirm: true})
	if err != nil {
		t.Fatalf("DeleteSession() error = %v", err)
	}
	if !result.Deleted || result.TargetConversationID != oldConversationID ||
		result.TargetSessionID != oldSessionID {
		t.Fatalf("delete result = %+v", result)
	}
	if result.Counts.Messages < 2 {
		t.Fatalf("delete messages = %d, want at least 2", result.Counts.Messages)
	}

	// The database rows, bindings and FTS index are gone.
	res, err := config.Load(config.Options{Home: home})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	store, err := sqlite.OpenReadOnly(ctx, res.Paths.StateDB())
	if err != nil {
		t.Fatalf("open read-only store: %v", err)
	}
	if _, err := store.ShowSession(ctx, oldSessionID); !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("ShowSession() after delete error = %v, want not found", err)
	}
	hits, err := store.SearchSessionMessages(ctx, model.SessionSearchQuery{
		Query: marker, Limit: 10, Context: 0,
	})
	if err != nil {
		t.Fatalf("SearchSessionMessages() error = %v", err)
	}
	if len(hits.Hits) != 0 {
		t.Fatalf("search after delete returned %d hits", len(hits.Hits))
	}
	if _, err := store.Binding(ctx, runtimeTestKey); !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("Binding() after delete error = %v, want not found", err)
	}
	_ = store.Close()

	// The audit trail records the delete without message text.
	var deleted *observability.AuditEvent
	events := readAuditEvents(t, filepath.Join(home, "logs"))
	for index := range events {
		if events[index].Type == "session.deleted" {
			deleted = &events[index]
		}
	}
	if deleted == nil {
		t.Fatal("missing session.deleted audit event")
	}
	if deleted.SessionID != oldSessionID || deleted.ConversationID != oldConversationID {
		t.Fatalf("audit event = %+v", deleted)
	}
	if strings.Contains(deleted.Detail, marker) {
		t.Fatalf("audit detail contains message text: %q", deleted.Detail)
	}
	if !strings.Contains(deleted.Detail, fmt.Sprintf("messages=%d", result.Counts.Messages)) {
		t.Fatalf("audit detail = %q, want counts", deleted.Detail)
	}

	// The next message creates a fresh conversation with a new segment.
	if _, err := client.Submit(ctx, runtimeTestKey, "after delete", false); err != nil {
		t.Fatalf("Submit() after delete error = %v", err)
	}
	stream2, err := client.Subscribe(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("Subscribe() after delete error = %v", err)
	}
	waitTurnFinished(t, stream2, 10*time.Second)
	stream2.Close()
	fresh, err := client.SessionStatus(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("SessionStatus() after recreate error = %v", err)
	}
	if fresh.SessionID == oldSessionID {
		t.Fatalf("session was not recreated: old=%s new=%s", oldSessionID, fresh.SessionID)
	}
	freshState, err := runtime.activeSessionState(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("activeSessionState() after recreate error = %v", err)
	}
	if freshState.ConversationID == oldConversationID {
		t.Fatalf("conversation was not recreated: %s", freshState.ConversationID)
	}
}

// TestRuntimeDeleteSessionRejectsLiveWork covers the runtime preconditions:
// a running turn, a queued message, a live event stream, a non-terminal
// gateway inbox row and an in-flight delete.
func TestRuntimeDeleteSessionRejectsLiveWork(t *testing.T) {
	home := t.TempDir()
	gated := newGatedChatServer(t)
	writeChatConfig(t, home, gated.URL)
	runtime := openTestRuntime(t, home)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()

	gated.hold()
	if _, err := runtime.Submit(ctx, runtimeTestKey, "first turn", false); err != nil {
		t.Fatalf("Submit() error = %v", err)
	}
	if _, err := runtime.Submit(ctx, runtimeTestKey, "queued turn", true); err != nil {
		t.Fatalf("SubmitQueued() error = %v", err)
	}
	waitProviderCount(t, gated, 1, 5*time.Second)
	_, err := runtime.DeleteSession(ctx, runtimeTestKey, localapi.SessionDeleteRequest{Confirm: true})
	requireErrorCode(t, err, model.CodeConflict)
	if !strings.Contains(err.Error(), "running turn") {
		t.Fatalf("running delete error = %v", err)
	}

	gated.release()
	// Let both turns finish before testing the remaining preconditions.
	waitRuntimeSessionIdle(t, runtime, runtimeTestKey, 10*time.Second)

	stream, err := runtime.Subscribe(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	_, err = runtime.DeleteSession(ctx, runtimeTestKey, localapi.SessionDeleteRequest{Confirm: true})
	requireErrorCode(t, err, model.CodeConflict)
	if !strings.Contains(err.Error(), "event stream") {
		t.Fatalf("subscriber delete error = %v", err)
	}
	stream.Close()
	expectedState, err := runtime.activeSessionState(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("activeSessionState() error = %v", err)
	}

	now := time.Now().UTC()
	inbox, _, err := runtime.store.CreateGatewayInbox(ctx, model.GatewayInbox{
		ID:             "gwi_" + strings.Repeat("a", 32),
		EventID:        "gwe_" + strings.Repeat("a", 32),
		IdempotencyKey: "delete-live-work",
		Direction:      model.GatewayDirectionInbound,
		Kind:           model.GatewayKindMessage,
		Channel:        "telegram",
		SessionKey:     runtimeTestKey,
		Envelope:       []byte(`{"ok":true}`),
		Status:         model.GatewayInboxReceived,
		Priority:       50,
		MaxAttempts:    8,
		ReceivedAt:     now,
		UpdatedAt:      now,
	}, 10)
	if err != nil {
		t.Fatalf("CreateGatewayInbox() error = %v", err)
	}
	_, err = runtime.DeleteSession(ctx, runtimeTestKey, localapi.SessionDeleteRequest{Confirm: true})
	requireErrorCode(t, err, model.CodeConflict)
	if !strings.Contains(err.Error(), "gateway inbox") {
		t.Fatalf("gateway inbox delete error = %v", err)
	}
	if _, err := runtime.store.TransitionGatewayInbox(ctx, inbox.ID, model.GatewayInboxTransition{
		From: model.GatewayInboxReceived, To: model.GatewayInboxRejected,
	}, now); err != nil {
		t.Fatalf("reject inbox row: %v", err)
	}

	// The in-flight marker rejects concurrent work with a dedicated code.
	runtime.mu.Lock()
	if runtime.deleting == nil {
		runtime.deleting = make(map[string]struct{})
	}
	runtime.deleting[runtimeTestKey] = struct{}{}
	runtime.mu.Unlock()
	_, err = runtime.DeleteSession(ctx, runtimeTestKey, localapi.SessionDeleteRequest{Confirm: true})
	requireErrorCode(t, err, model.CodeSessionDeleting)
	_, err = runtime.Submit(ctx, runtimeTestKey, "while deleting", false)
	requireErrorCode(t, err, model.CodeSessionDeleting)
	if _, err := runtime.NewSession(ctx, runtimeTestKey); !model.IsCode(err, model.CodeSessionDeleting) {
		t.Fatalf("NewSession() during delete error = %v", err)
	}
	runtime.mu.Lock()
	delete(runtime.deleting, runtimeTestKey)
	runtime.mu.Unlock()

	// With every precondition cleared the delete commits and removes the
	// terminal gateway row from the plan as well.
	plan, err := runtime.DeleteSession(ctx, runtimeTestKey, localapi.SessionDeleteRequest{Confirm: true})
	if err != nil {
		t.Fatalf("DeleteSession() after clearing preconditions error = %v", err)
	}
	if !plan.Deleted || plan.TargetConversationID != expectedState.ConversationID {
		t.Fatalf("delete plan = %+v", plan)
	}
	if plan.Counts.GatewayInbox != 1 {
		t.Fatalf("gateway inbox count = %d, want 1", plan.Counts.GatewayInbox)
	}
}

// TestRuntimeDeleteSessionPendingApproval ensures a turn blocked on approval
// cannot be deleted out from under the approval, and that resolving it clears
// the way.
func TestRuntimeDeleteSessionPendingApproval(t *testing.T) {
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
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	stream, err := client.Subscribe(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer stream.Close()
	if _, err := client.Submit(ctx, runtimeTestKey, "make notes private", false); err != nil {
		t.Fatalf("Submit() error = %v", err)
	}
	approvalID := ""
	deadline := time.After(10 * time.Second)
approvalLoop:
	for {
		select {
		case event, ok := <-stream.Events():
			if !ok {
				t.Fatal("event stream closed while waiting for approval")
			}
			if event.Type == model.EventApprovalRequested {
				var payload struct {
					ApprovalID string `json:"approval_id"`
				}
				if err := json.Unmarshal(event.Data, &payload); err != nil {
					t.Fatalf("decode approval payload: %v", err)
				}
				approvalID = payload.ApprovalID
				break approvalLoop
			}
		case <-deadline:
			t.Fatal("timed out waiting for approval.requested")
		}
	}
	if approvalID == "" {
		t.Fatal("approval id is empty")
	}
	_, err = runtime.DeleteSession(ctx, runtimeTestKey, localapi.SessionDeleteRequest{Confirm: true})
	requireErrorCode(t, err, model.CodeConflict)

	if _, err := client.ResolveApproval(ctx, approvalID, "once"); err != nil {
		t.Fatalf("ResolveApproval() error = %v", err)
	}
	waitTurnFinished(t, stream, 15*time.Second)
	waitSessionIdle(t, client, runtimeTestKey)
	stream.Close()

	// stream.Close only stops the client loop; the server may observe the
	// disconnect a moment later. Retry the short conflict window instead of
	// making this test depend on scheduler timing.
	deleteDeadline := time.Now().Add(5 * time.Second)
	for {
		_, err = runtime.DeleteSession(ctx, runtimeTestKey, localapi.SessionDeleteRequest{Confirm: true})
		if err == nil {
			break
		}
		if time.Now().After(deleteDeadline) {
			t.Fatalf("DeleteSession() after approval error = %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if pending := runtime.approvals.Pending(); len(pending) != 0 {
		t.Fatalf("pending approvals after delete = %+v", pending)
	}
}

// TestRuntimeDeleteSessionSharedConversation refuses a delete when another
// resident key still watches the same conversation.
func TestRuntimeDeleteSessionSharedConversation(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeChatConfig(t, home, fake.URL)
	runtime := openTestRuntime(t, home)
	_, client := startTestAPI(t, runtime)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	stream, err := client.Subscribe(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	if _, err := client.Submit(ctx, runtimeTestKey, "shared conversation", false); err != nil {
		t.Fatalf("Submit() error = %v", err)
	}
	waitTurnFinished(t, stream, 10*time.Second)
	waitSessionIdle(t, client, runtimeTestKey)
	stream.Close()
	status, err := runtime.activeSessionState(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("activeSessionState() error = %v", err)
	}

	const otherKey = "cli:local:other"
	other, err := runtime.session(ctx, otherKey)
	if err != nil {
		t.Fatalf("session(%q) error = %v", otherKey, err)
	}
	other.conversationID = status.ConversationID

	// stream.Close only stops the client loop; the server may observe the
	// disconnect a moment later. Retry the short conflict window until the
	// delete reaches the shared-conversation precondition.
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, err = runtime.DeleteSession(ctx, runtimeTestKey, localapi.SessionDeleteRequest{DryRun: true})
		requireErrorCode(t, err, model.CodeConflict)
		if strings.Contains(err.Error(), otherKey) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("dry-run shared delete error = %v, want shared conversation %q", err, otherKey)
		}
		time.Sleep(20 * time.Millisecond)
	}
	_, err = runtime.DeleteSession(ctx, runtimeTestKey, localapi.SessionDeleteRequest{Confirm: true})
	requireErrorCode(t, err, model.CodeConflict)
	if !strings.Contains(err.Error(), otherKey) {
		t.Fatalf("shared delete error = %v", err)
	}
}

// TestSessionDeleteOnlineApp calls the app-level online CLI helper against a
// live local API, covering id-to-key resolution, confirm handling and the
// serve-not-running guidance.
func TestSessionDeleteOnlineApp(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeChatConfig(t, home, fake.URL)
	runtime := openTestRuntime(t, home)
	server, client := startTestAPI(t, runtime)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	stream, err := client.Subscribe(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	if _, err := client.Submit(ctx, runtimeTestKey, "online delete marker", false); err != nil {
		t.Fatalf("Submit() error = %v", err)
	}
	waitTurnFinished(t, stream, 10*time.Second)
	stream.Close()
	waitSessionIdle(t, client, runtimeTestKey)
	status, err := client.SessionStatus(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("SessionStatus() error = %v", err)
	}
	internalStatus, err := runtime.activeSessionState(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("runtime activeSessionState() error = %v", err)
	}

	options := SessionDeleteOnlineOptions{
		SessionCLIOptions: SessionCLIOptions{Home: home, Version: "test"},
		ServerURL:         server.URL,
		Token:             "test-token",
	}
	if _, err := SessionDeleteOnline(ctx, options, status.SessionID, false, false); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("unconfirmed online delete error = %v, want invalid input", err)
	}
	preview, err := SessionDeleteOnline(ctx, options, status.SessionID, true, false)
	if err != nil {
		t.Fatalf("online dry run error = %v", err)
	}
	if !preview.DryRun || preview.Deleted || preview.TargetConversationID != internalStatus.ConversationID {
		t.Fatalf("online dry run = %+v", preview)
	}
	result, err := SessionDeleteOnline(ctx, options, status.SessionID, false, true)
	if err != nil {
		t.Fatalf("online delete error = %v", err)
	}
	if !result.Deleted || result.TargetConversationID != internalStatus.ConversationID {
		t.Fatalf("online delete result = %+v", result)
	}
	if _, err := SessionDeleteOnline(ctx, options, "sess-missing", true, false); !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("unknown online delete error = %v, want not found", err)
	}

	stopped := SessionDeleteOnlineOptions{
		SessionCLIOptions: SessionCLIOptions{Home: home, Version: "test"},
		ServerURL:         "http://127.0.0.1:1",
		Token:             "test-token",
	}
	_, err = SessionDeleteOnline(ctx, stopped, runtimeTestKey, true, false)
	requireErrorCode(t, err, model.CodeUnavailable)
	if !strings.Contains(err.Error(), "delete offline without --online") {
		t.Fatalf("unavailable delete error = %v", err)
	}
}

// TestRuntimeDeleteSessionFailureKeepsSessionUsable simulates a failed delete
// by refusing the cascade after the marker is installed: the marker must be
// cleared and the session must keep working.
func TestRuntimeDeleteSessionFailureKeepsSessionUsable(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeChatConfig(t, home, fake.URL)
	runtime := openTestRuntime(t, home)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	managed, err := runtime.session(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("session() error = %v", err)
	}
	// A live subscriber blocks the delete after the marker is installed and
	// the actor is still cached.
	stream, err := runtime.Subscribe(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	_, err = runtime.DeleteSession(ctx, runtimeTestKey, localapi.SessionDeleteRequest{Confirm: true})
	requireErrorCode(t, err, model.CodeConflict)
	stream.Close()

	if runtime.sessionDeleting(runtimeTestKey) {
		t.Fatal("deleting marker leaked after a refused delete")
	}
	if _, err := runtime.Submit(ctx, runtimeTestKey, "still works", false); err != nil {
		t.Fatalf("Submit() after refused delete error = %v", err)
	}
	waitRuntimeSessionIdle(t, runtime, runtimeTestKey, 10*time.Second)
	if managed.isClosed() {
		t.Fatal("session actor was closed by a refused delete")
	}
}
