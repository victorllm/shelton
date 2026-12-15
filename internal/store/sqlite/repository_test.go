package sqlite

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"shelton/internal/model"
)

var testBaseTime = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

func mustCreateConversation(t *testing.T, store *Store, conversation model.Conversation) {
	t.Helper()
	if err := store.CreateConversation(context.Background(), conversation); err != nil {
		t.Fatalf("create conversation: %v", err)
	}
}

func mustCreateSession(t *testing.T, store *Store, session model.Session) {
	t.Helper()
	if err := store.CreateSession(context.Background(), session); err != nil {
		t.Fatalf("create session: %v", err)
	}
}

func testConversation() model.Conversation {
	return model.Conversation{
		ID:        "conv-1",
		Kind:      model.ConversationCLI,
		Title:     "Test conversation",
		CreatedAt: testBaseTime,
		UpdatedAt: testBaseTime,
		Metadata:  map[string]string{"project": "shelton"},
	}
}

func testSession() model.Session {
	return model.Session{
		ID:             "sess-1",
		ConversationID: "conv-1",
		Source:         model.SourceCLI,
		Model:          "test-model",
		ModelConfig:    json.RawMessage(`{"temperature":0.2}`),
		PromptSnapshot: json.RawMessage(`{"hash":"abc"}`),
		Status:         model.SessionActive,
		StartedAt:      testBaseTime,
		Usage: model.Usage{
			InputTokens:      10,
			OutputTokens:     20,
			CacheReadTokens:  3,
			CacheWriteTokens: 4,
			ReasoningTokens:  5,
			CostUSD:          0.25,
		},
		Metadata: map[string]string{"client": "test"},
	}
}

func TestSessionPromptSnapshot(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	session := testSession()
	session.PromptSnapshot = nil
	mustCreateSession(t, store, session)

	raw, err := store.SessionPromptSnapshot(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionPromptSnapshot() error = %v", err)
	}
	if raw != nil {
		t.Fatalf("SessionPromptSnapshot() = %s, want nil", raw)
	}

	first := json.RawMessage(`{"content_hash":"first"}`)
	if err := store.SetSessionPromptSnapshot(ctx, session.ID, first); err != nil {
		t.Fatalf("SetSessionPromptSnapshot() error = %v", err)
	}
	raw, err = store.SessionPromptSnapshot(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionPromptSnapshot() error = %v", err)
	}
	if string(raw) != string(first) {
		t.Fatalf("snapshot = %s, want %s", raw, first)
	}
	loaded, err := store.GetSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("GetSession() error = %v", err)
	}
	if string(loaded.PromptSnapshot) != string(first) {
		t.Errorf("GetSession snapshot = %s, want %s", loaded.PromptSnapshot, first)
	}

	second := json.RawMessage(`{"content_hash":"second"}`)
	if err := store.SetSessionPromptSnapshot(ctx, session.ID, second); err != nil {
		t.Fatalf("overwrite snapshot: %v", err)
	}
	raw, err = store.SessionPromptSnapshot(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionPromptSnapshot() after overwrite error = %v", err)
	}
	if string(raw) != string(second) {
		t.Fatalf("snapshot = %s, want %s", raw, second)
	}

	if _, err := store.SessionPromptSnapshot(ctx, "missing"); !model.IsCode(err, model.CodeNotFound) {
		t.Errorf("missing session load = %v, want not found", err)
	}
	if err := store.SetSessionPromptSnapshot(ctx, "missing", first); !model.IsCode(err, model.CodeNotFound) {
		t.Errorf("missing session save = %v, want not found", err)
	}
	if err := store.SetSessionPromptSnapshot(ctx, session.ID, json.RawMessage(`not-json`)); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("invalid snapshot = %v, want invalid input", err)
	}
	if _, err := store.SessionPromptSnapshot(ctx, " "); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("empty session id = %v, want invalid input", err)
	}
}

func TestConversationRoundTrip(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	conversation := testConversation()
	mustCreateConversation(t, store, conversation)

	loaded, err := store.GetConversation(ctx, conversation.ID)
	if err != nil {
		t.Fatalf("get conversation: %v", err)
	}
	if !reflect.DeepEqual(loaded, conversation) {
		t.Errorf("conversation mismatch:\n got %#v\nwant %#v", loaded, conversation)
	}
}

func TestConversationNotFound(t *testing.T) {
	store := testStore(t)
	_, err := store.GetConversation(context.Background(), "missing")
	if !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("error = %v, want not found", err)
	}
}

func TestCreateConversationValidation(t *testing.T) {
	store := testStore(t)
	conversation := testConversation()
	conversation.Kind = "unknown"
	err := store.CreateConversation(context.Background(), conversation)
	if !model.IsCode(err, model.CodeInvalidMessage) {
		t.Fatalf("error = %v, want invalid message", err)
	}
}

func TestSessionRoundTrip(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	session := testSession()
	mustCreateSession(t, store, session)

	loaded, err := store.GetSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if !reflect.DeepEqual(loaded, session) {
		t.Errorf("session mismatch:\n got %#v\nwant %#v", loaded, session)
	}
}

func TestSessionWithEndedAtRoundTrip(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())

	ended := testBaseTime.Add(time.Hour)
	session := testSession()
	session.Status = model.SessionEnded
	session.EndedAt = &ended
	session.EndReason = "user exit"
	mustCreateSession(t, store, session)

	loaded, err := store.GetSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if loaded.EndedAt == nil || !loaded.EndedAt.Equal(ended) {
		t.Errorf("ended_at = %v, want %v", loaded.EndedAt, ended)
	}
	if loaded.EndReason != "user exit" {
		t.Errorf("end_reason = %q", loaded.EndReason)
	}
}

func TestActiveSession(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())

	endedAt := testBaseTime.Add(time.Minute)
	ended := testSession()
	ended.ID = "sess-old"
	ended.Status = model.SessionEnded
	ended.StartedAt = testBaseTime
	ended.EndedAt = &endedAt
	mustCreateSession(t, store, ended)

	active := testSession()
	active.ID = "sess-active"
	active.Status = model.SessionActive
	active.StartedAt = testBaseTime.Add(2 * time.Minute)
	mustCreateSession(t, store, active)

	loaded, err := store.ActiveSession(ctx, "conv-1")
	if err != nil {
		t.Fatalf("active session: %v", err)
	}
	if loaded.ID != "sess-active" {
		t.Errorf("active session = %q, want sess-active", loaded.ID)
	}
}

func TestActiveSessionNotFound(t *testing.T) {
	store := testStore(t)
	mustCreateConversation(t, store, testConversation())

	_, err := store.ActiveSession(context.Background(), "conv-1")
	if !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("error = %v, want not found", err)
	}
}

func TestListSessionsWithBindingAndLimits(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())

	older := testSession()
	older.ID = "sess-old"
	older.StartedAt = testBaseTime
	mustCreateSession(t, store, older)

	newer := testSession()
	newer.ID = "sess-new"
	newer.StartedAt = testBaseTime.Add(time.Minute)
	mustCreateSession(t, store, newer)

	if err := store.BindSession(ctx, Binding{
		SessionKey:      "cli:local:test",
		ConversationID:  "conv-1",
		ActiveSessionID: "sess-new",
		UpdatedAt:       testBaseTime.Add(time.Minute),
	}); err != nil {
		t.Fatalf("BindSession() error = %v", err)
	}

	items, err := store.ListSessions(ctx, 1)
	if err != nil {
		t.Fatalf("ListSessions() error = %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("ListSessions() returned %d items, want 1", len(items))
	}
	item := items[0]
	if item.Session.ID != "sess-old" {
		t.Errorf("stable session = %q, want root sess-old", item.Session.ID)
	}
	if item.ConversationTitle != "Test conversation" || item.ConversationKind != model.ConversationCLI {
		t.Errorf("conversation join = %+v", item)
	}
	if item.SessionKey != "cli:local:test" {
		t.Errorf("session key = %q", item.SessionKey)
	}

	key, err := store.ActiveSessionKey(ctx, "sess-new")
	if err != nil {
		t.Fatalf("ActiveSessionKey() error = %v", err)
	}
	if key != "cli:local:test" {
		t.Errorf("active session key = %q", key)
	}
	key, err = store.ActiveSessionKey(ctx, "sess-old")
	if err != nil {
		t.Fatalf("ActiveSessionKey(old) error = %v", err)
	}
	if key != "" {
		t.Errorf("historical session key = %q, want empty", key)
	}
}

func TestRecentMessagesIsBoundedAndOrdered(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())
	for _, text := range []string{"one", "two", "three", "four"} {
		if _, err := store.AppendMessage(ctx, "sess-1", model.UserMessage(text)); err != nil {
			t.Fatalf("AppendMessage(%s) error = %v", text, err)
		}
	}

	messages, err := store.RecentMessages(ctx, "sess-1", 2)
	if err != nil {
		t.Fatalf("RecentMessages() error = %v", err)
	}
	if len(messages) != 2 {
		t.Fatalf("messages = %+v", messages)
	}
	if messages[0].Text() != "three" || messages[1].Text() != "four" {
		t.Errorf("texts = %q, %q; want the newest two in append order", messages[0].Text(), messages[1].Text())
	}
	if _, err := store.RecentMessages(ctx, "", 2); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("empty session error = %v", err)
	}
}

func TestListSessionsClampsLimit(t *testing.T) {
	store := testStore(t)
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())

	items, err := store.ListSessions(context.Background(), 10_000)
	if err != nil {
		t.Fatalf("ListSessions() error = %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("items = %+v", items)
	}
}

func TestAppendMessageRoundTrip(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())

	messages := []model.Message{
		{
			Role:    model.RoleSystem,
			Content: []model.ContentPart{model.TextPart("be helpful")},
		},
		{
			Role:    model.RoleUser,
			Content: []model.ContentPart{model.TextPart("hello")},
		},
		{
			Role:    model.RoleAssistant,
			Content: []model.ContentPart{model.TextPart("hi there")},
			Reasoning: &model.Reasoning{
				Text:      "considering",
				Signature: "sig-1",
				Details:   json.RawMessage(`{"steps":[1,2]}`),
			},
			Extras:       map[string]json.RawMessage{"provider": json.RawMessage(`"test"`)},
			TokenCount:   12,
			FinishReason: "stop",
		},
		{
			Role: model.RoleAssistant,
			ToolCalls: []model.ToolCall{
				{ID: "call-a", Name: "read_file", Arguments: json.RawMessage(`{"path":"a.txt"}`)},
				{ID: "call-b", Name: "search", Arguments: json.RawMessage(`{"q":"x"}`)},
			},
		},
		{
			Role:       model.RoleTool,
			ToolCallID: "call-a",
			ToolName:   "read_file",
			Content:    []model.ContentPart{model.TextPart("file contents")},
			Extras:     map[string]json.RawMessage{"is_error": json.RawMessage(`true`)},
		},
		{
			Role:       model.RoleTool,
			ToolCallID: "call-b",
			ToolName:   "search",
			Content:    []model.ContentPart{model.TextPart("search results")},
			Extras:     map[string]json.RawMessage{"artifacts": json.RawMessage(`["art-1"]`)},
		},
		{
			Role:    model.RoleAssistant,
			Content: []model.ContentPart{model.TextPart("done")},
		},
		{
			Role: model.RoleUser,
			Content: []model.ContentPart{
				model.TextPart("see attached"),
				{Type: model.ContentImage, URL: "https://example.com/a.png", MIMEType: "image/png"},
			},
		},
	}

	stored := make([]model.Message, 0, len(messages))
	for i, message := range messages {
		message.CreatedAt = testBaseTime.Add(time.Duration(i) * time.Second)
		added, err := store.AppendMessage(ctx, "sess-1", message)
		if err != nil {
			t.Fatalf("append message %d: %v", i, err)
		}
		if added.ID == "" {
			t.Fatalf("message %d has no id", i)
		}
		if !added.CreatedAt.Equal(message.CreatedAt) {
			t.Errorf("message %d created_at = %v, want %v", i, added.CreatedAt, message.CreatedAt)
		}
		stored = append(stored, added)
	}

	read, err := store.Messages(ctx, "sess-1")
	if err != nil {
		t.Fatalf("read messages: %v", err)
	}
	if !reflect.DeepEqual(read, stored) {
		t.Errorf("message round trip mismatch:\n got %#v\nwant %#v", read, stored)
	}

	session, err := store.GetSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if session.MessageCount != len(messages) {
		t.Errorf("message_count = %d, want %d", session.MessageCount, len(messages))
	}
	if session.ToolCallCount != 2 {
		t.Errorf("tool_call_count = %d, want 2", session.ToolCallCount)
	}

	conversation, err := store.GetConversation(ctx, "conv-1")
	if err != nil {
		t.Fatalf("get conversation: %v", err)
	}
	last := testBaseTime.Add(time.Duration(len(messages)-1) * time.Second)
	if !conversation.UpdatedAt.Equal(last) {
		t.Errorf("conversation updated_at = %v, want %v", conversation.UpdatedAt, last)
	}
}

func TestResumeSessionAfterReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")

	first, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	mustCreateConversation(t, first, testConversation())
	mustCreateSession(t, first, testSession())
	if _, err := first.AppendMessage(ctx, "sess-1", model.UserMessage("remember me")); err != nil {
		t.Fatalf("append message: %v", err)
	}
	if _, err := first.AppendMessage(ctx, "sess-1", model.AssistantMessage("I will")); err != nil {
		t.Fatalf("append message: %v", err)
	}
	if err := first.BindSession(ctx, Binding{
		SessionKey:      "cli:default",
		ConversationID:  "conv-1",
		ActiveSessionID: "sess-1",
		UpdatedAt:       testBaseTime,
	}); err != nil {
		t.Fatalf("bind session: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	second, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer func() {
		if err := second.Close(); err != nil {
			t.Errorf("close reopened store: %v", err)
		}
	}()

	binding, err := second.Binding(ctx, "cli:default")
	if err != nil {
		t.Fatalf("load binding: %v", err)
	}
	active, err := second.ActiveSession(ctx, binding.ConversationID)
	if err != nil {
		t.Fatalf("load active session: %v", err)
	}
	if active.ID != binding.ActiveSessionID {
		t.Errorf("active session = %q, want %q", active.ID, binding.ActiveSessionID)
	}
	messages, err := second.Messages(ctx, active.ID)
	if err != nil {
		t.Fatalf("load messages: %v", err)
	}
	if len(messages) != 2 {
		t.Fatalf("messages = %d, want 2", len(messages))
	}
	if messages[0].Text() != "remember me" || messages[1].Text() != "I will" {
		t.Errorf("unexpected history: %q, %q", messages[0].Text(), messages[1].Text())
	}
}

func TestAppendMessageErrors(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()

	if _, err := store.AppendMessage(ctx, "", model.UserMessage("x")); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("empty session id error = %v, want invalid input", err)
	}
	if _, err := store.AppendMessage(ctx, "missing", model.UserMessage("x")); !model.IsCode(err, model.CodeNotFound) {
		t.Errorf("missing session error = %v, want not found", err)
	}

	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())
	invalid := model.Message{Role: "invalid", Content: []model.ContentPart{model.TextPart("x")}}
	if _, err := store.AppendMessage(ctx, "sess-1", invalid); !model.IsCode(err, model.CodeInvalidMessage) {
		t.Errorf("invalid message error = %v, want invalid message", err)
	}
}

func TestAppendMessagesBatch(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())

	created := testBaseTime.Add(5 * time.Second)
	batch := []model.Message{
		{
			Role: model.RoleAssistant,
			ToolCalls: []model.ToolCall{
				{ID: "call-1", Name: "read_file", Arguments: json.RawMessage(`{"path":"a.txt"}`)},
			},
			CreatedAt: created,
		},
		model.ToolResult{
			CallID:  "call-1",
			Name:    "read_file",
			Content: "file contents",
		}.Message(),
	}

	stored, err := store.AppendMessages(ctx, "sess-1", batch)
	if err != nil {
		t.Fatalf("append messages: %v", err)
	}
	if len(stored) != 2 {
		t.Fatalf("stored messages = %d, want 2", len(stored))
	}
	for i, message := range stored {
		if message.ID == "" {
			t.Errorf("stored[%d] has no id", i)
		}
		if message.CreatedAt.IsZero() {
			t.Errorf("stored[%d] has zero created_at", i)
		}
	}
	if !stored[0].CreatedAt.Equal(created) {
		t.Errorf("stored[0].CreatedAt = %v, want %v", stored[0].CreatedAt, created)
	}
	if err := model.ValidateSequence(stored); err != nil {
		t.Fatalf("stored sequence is invalid: %v", err)
	}

	rows, err := store.db.QueryContext(ctx,
		`SELECT seq FROM messages WHERE session_id = ? ORDER BY seq`, "sess-1")
	if err != nil {
		t.Fatalf("query sequence: %v", err)
	}
	defer rows.Close()
	var sequences []int64
	for rows.Next() {
		var seq int64
		if err := rows.Scan(&seq); err != nil {
			t.Fatalf("scan sequence: %v", err)
		}
		sequences = append(sequences, seq)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate sequence: %v", err)
	}
	if !reflect.DeepEqual(sequences, []int64{1, 2}) {
		t.Errorf("sequences = %v, want [1 2]", sequences)
	}

	read, err := store.Messages(ctx, "sess-1")
	if err != nil {
		t.Fatalf("read messages: %v", err)
	}
	if !reflect.DeepEqual(read, stored) {
		t.Errorf("message batch round trip mismatch:\n got %#v\nwant %#v", read, stored)
	}

	session, err := store.GetSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if session.MessageCount != 2 {
		t.Errorf("message_count = %d, want 2", session.MessageCount)
	}
	if session.ToolCallCount != 1 {
		t.Errorf("tool_call_count = %d, want 1", session.ToolCallCount)
	}
	conversation, err := store.GetConversation(ctx, "conv-1")
	if err != nil {
		t.Fatalf("get conversation: %v", err)
	}
	if conversation.UpdatedAt.Before(created) {
		t.Errorf("conversation updated_at = %v, want at least %v", conversation.UpdatedAt, created)
	}
}

func TestAppendMessagesValidationIsAtomic(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()

	if _, err := store.AppendMessages(ctx, "sess-1", nil); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("empty batch error = %v, want invalid input", err)
	}
	if _, err := store.AppendMessages(ctx, "missing", []model.Message{model.UserMessage("x")}); !model.IsCode(err, model.CodeNotFound) {
		t.Errorf("missing session error = %v, want not found", err)
	}

	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())

	invalid := model.Message{Role: "invalid", Content: []model.ContentPart{model.TextPart("x")}}
	if _, err := store.AppendMessages(ctx, "sess-1", []model.Message{
		model.UserMessage("valid first"),
		invalid,
	}); !model.IsCode(err, model.CodeInvalidMessage) {
		t.Errorf("invalid batch error = %v, want invalid message", err)
	}

	messages, err := store.Messages(ctx, "sess-1")
	if err != nil {
		t.Fatalf("read messages: %v", err)
	}
	if len(messages) != 0 {
		t.Errorf("messages after invalid batch = %d, want 0", len(messages))
	}
	session, err := store.GetSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if session.MessageCount != 0 || session.ToolCallCount != 0 {
		t.Errorf("counters after invalid batch = %d/%d, want 0/0",
			session.MessageCount, session.ToolCallCount)
	}
}

func TestAddSessionUsage(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())

	usage := model.Usage{
		InputTokens:      1,
		OutputTokens:     2,
		CacheReadTokens:  3,
		CacheWriteTokens: 4,
		ReasoningTokens:  5,
		CostUSD:          0.25,
	}
	if err := store.AddSessionUsage(ctx, "sess-1", usage); err != nil {
		t.Fatalf("add usage: %v", err)
	}
	if err := store.AddSessionUsage(ctx, "sess-1", usage); err != nil {
		t.Fatalf("add usage again: %v", err)
	}

	loaded, err := store.GetSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	want := testSession().Usage
	want.Add(usage)
	want.Add(usage)
	if !reflect.DeepEqual(loaded.Usage, want) {
		t.Errorf("usage = %#v, want %#v", loaded.Usage, want)
	}
}

func TestAddSessionUsageErrors(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()

	if err := store.AddSessionUsage(ctx, "", model.Usage{}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("empty session id error = %v, want invalid input", err)
	}
	if err := store.AddSessionUsage(ctx, "sess-1", model.Usage{InputTokens: -1}); !model.IsCode(err, model.CodeInvalidMessage) {
		t.Errorf("negative usage error = %v, want invalid message", err)
	}
	if err := store.AddSessionUsage(ctx, "missing", model.Usage{}); !model.IsCode(err, model.CodeNotFound) {
		t.Errorf("missing session error = %v, want not found", err)
	}
}

func TestBindSessionUpsert(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())

	otherConversation := testConversation()
	otherConversation.ID = "conv-2"
	otherConversation.ParentConversationID = "conv-1"
	mustCreateConversation(t, store, otherConversation)

	otherSession := testSession()
	otherSession.ID = "sess-2"
	otherSession.ConversationID = "conv-2"
	mustCreateSession(t, store, otherSession)

	first := Binding{
		SessionKey:      "telegram:chat-1",
		ConversationID:  "conv-1",
		ActiveSessionID: "sess-1",
		UserID:          "user-1",
		UpdatedAt:       testBaseTime,
	}
	if err := store.BindSession(ctx, first); err != nil {
		t.Fatalf("bind session: %v", err)
	}
	loaded, err := store.Binding(ctx, first.SessionKey)
	if err != nil {
		t.Fatalf("get binding: %v", err)
	}
	if !reflect.DeepEqual(loaded, first) {
		t.Errorf("binding mismatch:\n got %#v\nwant %#v", loaded, first)
	}

	second := Binding{
		SessionKey:      "telegram:chat-1",
		ConversationID:  "conv-2",
		ActiveSessionID: "sess-2",
		UserID:          "user-2",
		UpdatedAt:       testBaseTime.Add(time.Hour),
	}
	if err := store.BindSession(ctx, second); err != nil {
		t.Fatalf("rebind session: %v", err)
	}
	loaded, err = store.Binding(ctx, second.SessionKey)
	if err != nil {
		t.Fatalf("get binding after update: %v", err)
	}
	if !reflect.DeepEqual(loaded, second) {
		t.Errorf("binding after update mismatch:\n got %#v\nwant %#v", loaded, second)
	}
}

func TestBindingNotFound(t *testing.T) {
	store := testStore(t)
	_, err := store.Binding(context.Background(), "missing")
	if !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("error = %v, want not found", err)
	}
}

func TestBindingValidation(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	cases := []Binding{
		{ConversationID: "conv-1", ActiveSessionID: "sess-1"},
		{SessionKey: "key", ActiveSessionID: "sess-1"},
		{SessionKey: "key", ConversationID: "conv-1"},
	}
	for _, binding := range cases {
		if err := store.BindSession(ctx, binding); !model.IsCode(err, model.CodeInvalidInput) {
			t.Errorf("binding %#v error = %v, want invalid input", binding, err)
		}
	}
}

func TestForeignKeysEnforced(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())

	session := testSession()
	session.ConversationID = "missing"
	err := store.CreateSession(ctx, session)
	if !model.IsCode(err, model.CodeStore) {
		t.Fatalf("error = %v, want store error", err)
	}
}

func TestFTSIndexesMessages(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())

	first, err := store.AppendMessage(ctx, "sess-1", model.UserMessage("hello searchable world"))
	if err != nil {
		t.Fatalf("append first message: %v", err)
	}
	second, err := store.AppendMessage(ctx, "sess-1", model.AssistantMessage("the quick brown fox"))
	if err != nil {
		t.Fatalf("append second message: %v", err)
	}
	if _, err := store.AppendMessage(ctx, "sess-1", model.UserMessage("你好世界")); err != nil {
		t.Fatalf("append CJK message: %v", err)
	}

	var count int
	if err := store.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM messages_fts WHERE messages_fts MATCH ?`, "searchable").Scan(&count); err != nil {
		t.Fatalf("query fts: %v", err)
	}
	if count != 1 {
		t.Errorf("fts matches = %d, want 1", count)
	}

	if err := store.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM messages_fts_trigram WHERE messages_fts_trigram MATCH ?`, "你好世").Scan(&count); err != nil {
		t.Fatalf("query trigram fts: %v", err)
	}
	if count != 1 {
		t.Errorf("trigram fts matches = %d, want 1", count)
	}

	updatedContent := `[{"type":"text","text":"replaced text"}]`
	if _, err := store.db.ExecContext(ctx,
		`UPDATE messages SET content = ? WHERE id = ?`, updatedContent, second.ID); err != nil {
		t.Fatalf("update message: %v", err)
	}
	if err := store.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM messages_fts WHERE messages_fts MATCH ?`, "fox").Scan(&count); err != nil {
		t.Fatalf("query old fts term: %v", err)
	}
	if count != 0 {
		t.Errorf("fts matches for old content = %d, want 0", count)
	}
	if err := store.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM messages_fts WHERE messages_fts MATCH ?`, "replaced").Scan(&count); err != nil {
		t.Fatalf("query new fts term: %v", err)
	}
	if count != 1 {
		t.Errorf("fts matches for new content = %d, want 1", count)
	}

	if _, err := store.db.ExecContext(ctx, `DELETE FROM messages WHERE id = ?`, first.ID); err != nil {
		t.Fatalf("delete message: %v", err)
	}
	if err := store.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM messages_fts WHERE messages_fts MATCH ?`, "searchable").Scan(&count); err != nil {
		t.Fatalf("query fts after delete: %v", err)
	}
	if count != 0 {
		t.Errorf("fts matches after delete = %d, want 0", count)
	}
}
