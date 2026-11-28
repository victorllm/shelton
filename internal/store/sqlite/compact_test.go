package sqlite

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"shelton/internal/model"
)

func mustAppendMessages(t *testing.T, store *Store, sessionID string, messages ...model.Message) []model.Message {
	t.Helper()
	stored, err := store.AppendMessages(context.Background(), sessionID, messages)
	if err != nil {
		t.Fatalf("append messages: %v", err)
	}
	return stored
}

func compressedChild(parentID string) model.Session {
	return model.Session{
		ID:              "sess-2",
		ConversationID:  "conv-1",
		ParentSessionID: parentID,
		Source:          model.SourceCLI,
		Model:           "test-model",
		PromptSnapshot:  json.RawMessage(`{"content_hash":"child"}`),
		Status:          model.SessionActive,
		StartedAt:       testBaseTime.Add(time.Hour),
		Metadata: map[string]string{
			model.SessionMetadataContextSummary: "## Goal\nContinue.",
			model.SessionMetadataCompressedFrom: parentID,
		},
	}
}

func TestCompactSessionLineageAndBinding(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())
	if err := store.BindSession(ctx, Binding{
		SessionKey:      "cli:conv-1",
		ConversationID:  "conv-1",
		ActiveSessionID: "sess-1",
		UpdatedAt:       testBaseTime,
	}); err != nil {
		t.Fatalf("BindSession() error = %v", err)
	}

	first := mustAppendMessages(t, store, "sess-1",
		model.UserMessage("old goal"),
		model.AssistantMessage("old reply"),
	)
	tail := mustAppendMessages(t, store, "sess-1",
		model.UserMessage("recent goal"),
		model.AssistantMessage("recent reply"),
	)

	stored, err := store.CompactSession(ctx, "sess-1", compressedChild("sess-1"), tail)
	if err != nil {
		t.Fatalf("CompactSession() error = %v", err)
	}
	if len(stored) != 2 {
		t.Fatalf("stored tail = %d messages, want 2", len(stored))
	}
	if stored[0].ID == tail[0].ID || stored[1].ID == tail[1].ID {
		t.Fatal("copied tail retained old message ids")
	}
	if stored[0].Text() != "recent goal" || stored[1].Text() != "recent reply" {
		t.Fatalf("stored tail content = %q / %q", stored[0].Text(), stored[1].Text())
	}
	if !stored[0].CreatedAt.Equal(tail[0].CreatedAt) {
		t.Errorf("tail timestamp changed: %v -> %v", tail[0].CreatedAt, stored[0].CreatedAt)
	}

	parent, err := store.GetSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("GetSession(parent) error = %v", err)
	}
	if parent.Status != model.SessionEnded {
		t.Errorf("parent status = %q, want ended", parent.Status)
	}
	if parent.EndReason != model.SessionEndReasonCompressed {
		t.Errorf("parent end reason = %q, want %q", parent.EndReason, model.SessionEndReasonCompressed)
	}
	if parent.EndedAt == nil {
		t.Error("parent ended_at is nil")
	}
	if parent.MessageCount != 4 {
		t.Errorf("parent message count = %d, want 4", parent.MessageCount)
	}
	parentMessages, err := store.Messages(ctx, "sess-1")
	if err != nil {
		t.Fatalf("Messages(parent) error = %v", err)
	}
	if len(parentMessages) != 4 || parentMessages[0].ID != first[0].ID {
		t.Fatal("parent history was not preserved")
	}

	child, err := store.GetSession(ctx, "sess-2")
	if err != nil {
		t.Fatalf("GetSession(child) error = %v", err)
	}
	if child.ParentSessionID != "sess-1" || child.Status != model.SessionActive {
		t.Errorf("child lineage = parent %q status %q", child.ParentSessionID, child.Status)
	}
	if child.MessageCount != 2 {
		t.Errorf("child message count = %d, want 2", child.MessageCount)
	}
	if child.Metadata[model.SessionMetadataContextSummary] == "" {
		t.Error("child metadata lost the context summary")
	}
	childMessages, err := store.Messages(ctx, "sess-2")
	if err != nil {
		t.Fatalf("Messages(child) error = %v", err)
	}
	if len(childMessages) != 2 || childMessages[0].Text() != "recent goal" {
		t.Fatalf("child messages = %+v", childMessages)
	}

	binding, err := store.Binding(ctx, "cli:conv-1")
	if err != nil {
		t.Fatalf("Binding() error = %v", err)
	}
	if binding.ActiveSessionID != "sess-2" {
		t.Errorf("binding active session = %q, want sess-2", binding.ActiveSessionID)
	}

	active, err := store.ActiveSession(ctx, "conv-1")
	if err != nil {
		t.Fatalf("ActiveSession() error = %v", err)
	}
	if active.ID != "sess-2" {
		t.Errorf("active session = %q, want sess-2", active.ID)
	}
}

func TestCompactSessionRollsBackOnInsertFailure(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())
	tail := mustAppendMessages(t, store, "sess-1",
		model.UserMessage("recent goal"),
		model.AssistantMessage("recent reply"),
	)
	child := compressedChild("sess-1")
	child.ID = "sess-1" // primary key conflict after the child insert
	if _, err := store.CompactSession(ctx, "sess-1", child, tail); err == nil {
		t.Fatal("CompactSession() succeeded with a duplicate child id")
	}
	parent, err := store.GetSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("GetSession() error = %v", err)
	}
	if parent.Status != model.SessionActive || parent.MessageCount != 2 {
		t.Fatalf("parent changed after rollback: status=%q count=%d", parent.Status, parent.MessageCount)
	}
}

func TestCompactSessionValidation(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())
	tail := mustAppendMessages(t, store, "sess-1",
		model.UserMessage("recent goal"),
		model.AssistantMessage("recent reply"),
	)

	if _, err := store.CompactSession(ctx, " ", compressedChild("sess-1"), tail); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("empty parent = %v, want invalid input", err)
	}
	child := compressedChild("other")
	if _, err := store.CompactSession(ctx, "sess-1", child, tail); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("wrong parent = %v, want invalid input", err)
	}
	child = compressedChild("sess-1")
	child.Status = model.SessionEnded
	if _, err := store.CompactSession(ctx, "sess-1", child, tail); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("inactive child = %v, want invalid input", err)
	}
	if _, err := store.CompactSession(ctx, "sess-1", compressedChild("sess-1"), nil); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("empty tail = %v, want invalid input", err)
	}
	badTail := []model.Message{model.UserMessage("a"), model.UserMessage("b")}
	if _, err := store.CompactSession(ctx, "sess-1", compressedChild("sess-1"), badTail); !model.IsCode(err, model.CodeInvalidSequence) {
		t.Errorf("bad tail = %v, want invalid sequence", err)
	}
	if _, err := store.CompactSession(ctx, "missing", compressedChild("missing"), tail); !model.IsCode(err, model.CodeNotFound) {
		t.Errorf("missing parent = %v, want not found", err)
	}
	if _, err := store.CompactSession(ctx, "sess-1", compressedChild("sess-1"), tail); err != nil {
		t.Fatalf("first compaction: %v", err)
	}
	if _, err := store.CompactSession(ctx, "sess-1", compressedChild("sess-1"), tail); !model.IsCode(err, model.CodeConflict) {
		t.Errorf("repeat compaction of ended parent = %v, want conflict", err)
	}
}

func TestSearchMessagesFindsCompressedHistory(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())
	mustAppendMessages(t, store, "sess-1",
		model.UserMessage("alpha unique phrase about turtles"),
		model.AssistantMessage("beta keyword reply"),
		model.UserMessage("压缩摘要测试内容"),
		model.AssistantMessage("done"),
	)
	tailMessages, err := store.Messages(ctx, "sess-1")
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if _, err := store.CompactSession(ctx, "sess-1", compressedChild("sess-1"), tailMessages[2:]); err != nil {
		t.Fatalf("CompactSession() error = %v", err)
	}

	query := "unique phrase"
	hits, err := store.SearchMessages(ctx, query, 10)
	if err != nil {
		t.Fatalf("SearchMessages(%q) error = %v", query, err)
	}
	if len(hits) != 1 {
		t.Fatalf("hits = %d, want 1", len(hits))
	}
	hit := hits[0]
	if hit.SessionID != "sess-1" || hit.ConversationID != "conv-1" {
		t.Errorf("hit location = session %q conversation %q", hit.SessionID, hit.ConversationID)
	}
	if !strings.Contains(hit.Message.Text(), "turtles") {
		t.Errorf("hit message = %q", hit.Message.Text())
	}
	if hit.CreatedAt.IsZero() {
		t.Error("hit createdAt is zero")
	}

	for _, query := range []string{"摘要测试", "压缩"} {
		hits, err := store.SearchMessages(ctx, query, 10)
		if err != nil {
			t.Fatalf("SearchMessages(%q) error = %v", query, err)
		}
		foundParent := false
		for _, hit := range hits {
			if !strings.Contains(hit.Message.Text(), "摘要") {
				t.Fatalf("SearchMessages(%q) returned unrelated hit %+v", query, hit)
			}
			if hit.SessionID == "sess-1" {
				foundParent = true
			}
		}
		if !foundParent {
			t.Fatalf("SearchMessages(%q) did not find the compressed parent copy: %+v", query, hits)
		}
	}

	hits, err = store.SearchMessages(ctx, "no-such-token-anywhere", 10)
	if err != nil {
		t.Fatalf("SearchMessages(missing) error = %v", err)
	}
	if len(hits) != 0 {
		t.Fatalf("missing query hits = %d, want 0", len(hits))
	}
	if _, err := store.SearchMessages(ctx, " ", 10); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("empty query = %v, want invalid input", err)
	}

	// The quote-containing query must not produce an FTS syntax error.
	if _, err := store.SearchMessages(ctx, `alpha "quoted" phrase`, 10); err != nil {
		t.Fatalf("quoted query error = %v", err)
	}

	limited, err := store.SearchMessages(ctx, "reply", 1)
	if err != nil {
		t.Fatalf("limited search error = %v", err)
	}
	if len(limited) != 1 {
		t.Fatalf("limited hits = %d, want 1", len(limited))
	}
}
