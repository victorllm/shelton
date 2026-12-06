package sqlite

import (
	"context"
	"strings"
	"testing"

	"shelton/internal/model"
)

func seedTitleConversation(t *testing.T, store *Store, conversationID, sessionID string) {
	t.Helper()
	ctx := context.Background()
	if err := store.CreateConversation(ctx, model.Conversation{
		ID:        conversationID,
		Kind:      model.ConversationCLI,
		CreatedAt: adminStarted(1),
		UpdatedAt: adminStarted(1),
	}); err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	if err := store.CreateSession(ctx, model.Session{
		ID:             sessionID,
		ConversationID: conversationID,
		Source:         model.SourceCLI,
		Status:         model.SessionActive,
		StartedAt:      adminStarted(1),
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if _, err := store.AppendMessages(ctx, sessionID, []model.Message{
		model.UserMessage("first line\nsecond line"),
		{
			Role:      model.RoleAssistant,
			ToolCalls: []model.ToolCall{{ID: "call-1", Name: "read_file", Arguments: []byte(`{}`)}},
		},
		model.AssistantMessage("final answer"),
	}); err != nil {
		t.Fatalf("append messages: %v", err)
	}
}

func TestSetConversationTitleIfEmpty(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	seedTitleConversation(t, store, "conv-title", "sess-title")

	userText, assistantText, err := store.ConversationOpeningTexts(ctx, "conv-title")
	if err != nil {
		t.Fatalf("opening texts: %v", err)
	}
	if userText != "first line\nsecond line" {
		t.Errorf("userText = %q", userText)
	}
	if assistantText != "final answer" {
		t.Errorf("assistantText = %q, want the first text-bearing assistant message", assistantText)
	}

	wrote, err := store.SetConversationTitleIfEmpty(ctx, "conv-title", "First chat")
	if err != nil {
		t.Fatalf("set title: %v", err)
	}
	if !wrote {
		t.Fatal("first title write reported false")
	}
	wrote, err = store.SetConversationTitleIfEmpty(ctx, "conv-title", "Second chat")
	if err != nil {
		t.Fatalf("second set title: %v", err)
	}
	if wrote {
		t.Fatal("second title write overwrote the first")
	}

	conversation, err := store.GetConversation(ctx, "conv-title")
	if err != nil {
		t.Fatalf("get conversation: %v", err)
	}
	if conversation.Title != "First chat" {
		t.Errorf("title = %q", conversation.Title)
	}
	if conversation.Metadata[model.ConversationMetadataTitle] != "First chat" {
		t.Errorf("metadata title = %q", conversation.Metadata[model.ConversationMetadataTitle])
	}

	listed, err := store.ListSessionSummaries(ctx, model.SessionListQuery{Limit: 10})
	if err != nil {
		t.Fatalf("list summaries: %v", err)
	}
	if len(listed.Sessions) != 1 || listed.Sessions[0].Title != "First chat" {
		t.Fatalf("summaries = %+v", listed.Sessions)
	}
	items, err := store.ListSessions(ctx, 10)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(items) != 1 || items[0].ConversationTitle != "First chat" {
		t.Fatalf("items = %+v", items)
	}
	detail, err := store.ShowSession(ctx, "sess-title")
	if err != nil {
		t.Fatalf("show session: %v", err)
	}
	if detail.Conversation.Title != "First chat" {
		t.Errorf("detail title = %q", detail.Conversation.Title)
	}
}

func TestSetConversationTitleDoesNotOverwriteLegacyColumn(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if err := store.CreateConversation(ctx, model.Conversation{
		ID:        "conv-legacy",
		Kind:      model.ConversationCLI,
		Title:     "Legacy title",
		CreatedAt: adminStarted(1),
		UpdatedAt: adminStarted(1),
	}); err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	if err := store.CreateSession(ctx, model.Session{
		ID:             "sess-legacy",
		ConversationID: "conv-legacy",
		Source:         model.SourceCLI,
		Status:         model.SessionActive,
		StartedAt:      adminStarted(1),
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	wrote, err := store.SetConversationTitleIfEmpty(ctx, "conv-legacy", "New title")
	if err != nil {
		t.Fatalf("set title: %v", err)
	}
	if wrote {
		t.Fatal("legacy title was overwritten")
	}
	conversation, err := store.GetConversation(ctx, "conv-legacy")
	if err != nil {
		t.Fatalf("get conversation: %v", err)
	}
	if conversation.Title != "Legacy title" {
		t.Errorf("title = %q", conversation.Title)
	}
	if _, ok := conversation.Metadata[model.ConversationMetadataTitle]; ok {
		t.Error("metadata title written despite legacy title")
	}
}

func TestConversationOpeningTextsAcrossSegments(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if err := store.CreateConversation(ctx, model.Conversation{
		ID:        "conv-split",
		Kind:      model.ConversationCLI,
		CreatedAt: adminStarted(1),
		UpdatedAt: adminStarted(1),
	}); err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	for _, session := range []model.Session{
		{ID: "sess-parent", ConversationID: "conv-split", Source: model.SourceCLI,
			Status: model.SessionEnded, StartedAt: adminStarted(1)},
		{ID: "sess-child", ConversationID: "conv-split", ParentSessionID: "sess-parent",
			Source: model.SourceCLI, Status: model.SessionActive, StartedAt: adminStarted(2)},
	} {
		if err := store.CreateSession(ctx, session); err != nil {
			t.Fatalf("create session %s: %v", session.ID, err)
		}
	}
	if _, err := store.AppendMessages(ctx, "sess-parent", []model.Message{
		model.UserMessage("original question"),
	}); err != nil {
		t.Fatalf("append parent: %v", err)
	}
	if _, err := store.AppendMessages(ctx, "sess-child", []model.Message{
		model.UserMessage("follow-up"),
		model.AssistantMessage("original answer"),
	}); err != nil {
		t.Fatalf("append child: %v", err)
	}

	userText, assistantText, err := store.ConversationOpeningTexts(ctx, "conv-split")
	if err != nil {
		t.Fatalf("opening texts: %v", err)
	}
	if userText != "original question" || assistantText != "original answer" {
		t.Fatalf("user=%q assistant=%q", userText, assistantText)
	}
}

func TestSetConversationTitleValidatesInput(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if _, err := store.SetConversationTitleIfEmpty(ctx, "", "x"); err == nil {
		t.Fatal("empty conversation id accepted")
	} else if !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("empty conversation id error = %v", err)
	}
	if _, err := store.SetConversationTitleIfEmpty(ctx, "conv", "  "); err == nil {
		t.Fatal("empty title accepted")
	}
	_, err := store.SetConversationTitleIfEmpty(ctx, "missing", "title")
	if err == nil || !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("missing conversation error = %v", err)
	}
	if _, _, err := store.ConversationOpeningTexts(ctx, ""); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("empty conversation opening texts error = %v", err)
	}
}

func TestTitleMetadataDoesNotChangeSchema(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	seedTitleConversation(t, store, "conv-schema", "sess-schema")
	if _, err := store.SetConversationTitleIfEmpty(ctx, "conv-schema", "Schema check"); err != nil {
		t.Fatalf("set title: %v", err)
	}
	version, err := store.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("schema version: %v", err)
	}
	latest, err := LatestSchemaVersion()
	if err != nil {
		t.Fatalf("latest schema: %v", err)
	}
	if version != latest {
		t.Errorf("schema version = %d, latest = %d", version, latest)
	}
	var hasTitleColumn int
	if err := store.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pragma_table_info('conversations') WHERE name = 'title'`).Scan(&hasTitleColumn); err != nil {
		t.Fatalf("inspect conversations: %v", err)
	}
	if hasTitleColumn != 1 {
		t.Errorf("conversations.title column count = %d", hasTitleColumn)
	}
	conversation, err := store.GetConversation(ctx, "conv-schema")
	if err != nil {
		t.Fatalf("get conversation: %v", err)
	}
	if !strings.Contains(conversation.Metadata[model.ConversationMetadataTitle], "Schema check") {
		t.Errorf("metadata = %+v", conversation.Metadata)
	}
}
