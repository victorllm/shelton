package app

import (
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

// TestChatRecoversInterruptedResume seeds a crash marker for a completed
// session, then checks that a resume both records recovery and reopens the
// original segment. The final Recover call proves the marker was cleared during
// Chat startup; otherwise it would flag the now-active segment again.
func TestChatRecoversInterruptedResume(t *testing.T) {
	home := t.TempDir()
	server := newFakeChatServer(t)
	writeChatConfig(t, home, server.URL)
	ctx := context.Background()

	first, err := Chat(ctx, ChatOptions{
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

	seed, err := sqlite.Open(ctx, filepath.Join(home, "state.db"))
	if err != nil {
		t.Fatalf("open seed store: %v", err)
	}
	if err := seed.MarkTurnRunning(ctx, "turn-crash", first.SessionID); err != nil {
		t.Fatalf("MarkTurnRunning() error = %v", err)
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("close seed store: %v", err)
	}

	var out strings.Builder
	second, err := Chat(ctx, ChatOptions{
		Home:    home,
		Resume:  first.SessionID,
		OneShot: true,
		Version: "test",
		In:      strings.NewReader("second message"),
		Out:     &out,
		Err:     io.Discard,
	})
	if err != nil {
		t.Fatalf("resumed Chat() after crash error = %v", err)
	}
	if second.SessionID != first.SessionID {
		t.Errorf("resumed session = %q, want the interrupted segment %q", second.SessionID, first.SessionID)
	}
	if !strings.Contains(out.String(), "reply-2") {
		t.Errorf("stdout = %q, want reply-2", out.String())
	}

	requests := server.captured()
	if len(requests) != 2 {
		t.Fatalf("provider requests = %d, want 2", len(requests))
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
	recovery, err := store.Recover(ctx, time.Now().UTC())
	if err != nil {
		t.Fatalf("final Recover() error = %v", err)
	}
	if len(recovery.InterruptedSessions) != 0 {
		t.Fatalf("Chat startup left a turn marker: interrupted = %v", recovery.InterruptedSessions)
	}
	session, err := store.GetSession(ctx, first.SessionID)
	if err != nil {
		t.Fatalf("GetSession() error = %v", err)
	}
	if session.Status != model.SessionActive {
		t.Errorf("status = %q, want active", session.Status)
	}
	messages, err := store.Messages(ctx, first.SessionID)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if len(messages) != 4 {
		t.Errorf("persisted messages = %d, want 4", len(messages))
	}
}

func TestRuntimeStartupRecoveryReopensInterruptedSession(t *testing.T) {
	home := t.TempDir()
	server := newFakeChatServer(t)
	writeChatConfig(t, home, server.URL)
	ctx := context.Background()
	now := time.Now().UTC().Add(-time.Hour)

	seed, err := sqlite.Open(ctx, filepath.Join(home, "state.db"))
	if err != nil {
		t.Fatalf("open seed store: %v", err)
	}
	conversation := model.Conversation{
		ID:        "conv-crash",
		Kind:      model.ConversationCLI,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := seed.CreateConversation(ctx, conversation); err != nil {
		t.Fatalf("CreateConversation() error = %v", err)
	}
	session := model.Session{
		ID:             "sess-crash",
		ConversationID: conversation.ID,
		Source:         model.SourceCLI,
		Model:          "test-model",
		Status:         model.SessionActive,
		StartedAt:      now,
	}
	if err := seed.CreateSession(ctx, session); err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	if _, err := seed.AppendMessages(ctx, session.ID, []model.Message{
		model.UserMessage("before crash"),
		model.AssistantMessage("before reply"),
	}); err != nil {
		t.Fatalf("AppendMessages() error = %v", err)
	}
	if err := seed.BindSession(ctx, sqlite.Binding{
		SessionKey:      runtimeTestKey,
		ConversationID:  conversation.ID,
		ActiveSessionID: session.ID,
		UpdatedAt:       now,
	}); err != nil {
		t.Fatalf("BindSession() error = %v", err)
	}
	if err := seed.MarkTurnRunning(ctx, "turn-crash", session.ID); err != nil {
		t.Fatalf("MarkTurnRunning() error = %v", err)
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("close seed store: %v", err)
	}

	runtime := openTestRuntime(t, home)

	// The runtime's startup recovery has already marked the segment. Read it
	// through a separate handle before any session access reopens it.
	inspect, err := sqlite.Open(ctx, filepath.Join(home, "state.db"))
	if err != nil {
		t.Fatalf("open inspect store: %v", err)
	}
	stored, err := inspect.GetSession(ctx, session.ID)
	if err != nil {
		_ = inspect.Close()
		t.Fatalf("GetSession(after recovery) error = %v", err)
	}
	if stored.Status != model.SessionInterrupted || stored.EndReason != model.SessionEndReasonInterrupted {
		_ = inspect.Close()
		t.Fatalf("status after runtime startup = %q/%q, want interrupted", stored.Status, stored.EndReason)
	}
	if err := inspect.Close(); err != nil {
		t.Fatalf("close inspect store: %v", err)
	}

	status, err := runtime.SessionStatus(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("SessionStatus() error = %v", err)
	}
	if status.SessionID != session.ID {
		t.Errorf("session after recovery = %q, want %q", status.SessionID, session.ID)
	}
	if status.Status != string(model.SessionActive) {
		t.Errorf("status after reopen = %q, want active", status.Status)
	}
	page, err := runtime.Messages(ctx, runtimeTestKey, 20)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if len(page.Messages) != 2 ||
		page.Messages[0].Text != "before crash" ||
		page.Messages[1].Text != "before reply" {
		t.Fatalf("history after reopen = %#v", page.Messages)
	}
}
