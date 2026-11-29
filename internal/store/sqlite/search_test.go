package sqlite

import (
	"context"
	"strings"
	"testing"
	"time"

	"shelton/internal/model"
)

func searchTestMessage(role model.Role, text string, createdAt time.Time) model.Message {
	message := model.Message{Role: role, CreatedAt: createdAt}
	if text != "" {
		message.Content = []model.ContentPart{model.TextPart(text)}
	}
	return message
}

func TestSearchSessionMessagesEnglishFiltersAndContext(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())

	secondConversation := model.Conversation{
		ID:        "conv-2",
		Kind:      model.ConversationGateway,
		Title:     "Telegram conversation",
		CreatedAt: testBaseTime,
		UpdatedAt: testBaseTime,
	}
	mustCreateConversation(t, store, secondConversation)
	secondSession := model.Session{
		ID:             "sess-2",
		ConversationID: "conv-2",
		Source:         model.SourceTelegram,
		Status:         model.SessionActive,
		StartedAt:      testBaseTime,
	}
	mustCreateSession(t, store, secondSession)

	base := testBaseTime
	mustAppendMessages(t, store, "sess-1",
		searchTestMessage(model.RoleUser, "we discussed database migration plans", base),
		searchTestMessage(model.RoleAssistant, "the migration uses indices", base.Add(time.Minute)),
		searchTestMessage(model.RoleUser, "only database words here", base.Add(2*time.Minute)),
		searchTestMessage(model.RoleUser, "unrelated turtle note", base.Add(3*time.Minute)),
	)
	mustAppendMessages(t, store, "sess-2",
		searchTestMessage(model.RoleUser, "telegram database migration report", base.Add(4*time.Minute)),
	)

	result, err := store.SearchSessionMessages(ctx, model.SessionSearchQuery{Query: "database migration", Limit: 10, Context: 1})
	if err != nil {
		t.Fatalf("SearchSessionMessages() error = %v", err)
	}
	if len(result.Hits) != 2 {
		t.Fatalf("hits = %d, want 2: %+v", len(result.Hits), result.Hits)
	}
	// Newest-first: the Telegram hit is later than the CLI hit.
	if result.Hits[0].Source != model.SourceTelegram || result.Hits[0].SessionID != "sess-2" {
		t.Fatalf("first hit = source %q session %q, want telegram/sess-2", result.Hits[0].Source, result.Hits[0].SessionID)
	}
	if result.Hits[1].SessionID != "sess-1" || result.Hits[1].ConversationID != "conv-1" {
		t.Fatalf("second hit location = %+v", result.Hits[1])
	}
	if !strings.Contains(result.Hits[1].Message.Text(), "database migration") {
		t.Fatalf("second hit text = %q", result.Hits[1].Message.Text())
	}
	if len(result.Hits[1].After) != 1 || !strings.Contains(result.Hits[1].After[0].Text(), "migration uses indices") {
		t.Fatalf("after context = %+v", result.Hits[1].After)
	}
	if len(result.Hits[1].Before) != 0 {
		t.Fatalf("before context = %+v, want empty first message", result.Hits[1].Before)
	}

	bySource, err := store.SearchSessionMessages(ctx, model.SessionSearchQuery{
		Query: "database", Source: model.SourceTelegram, Context: 1,
	})
	if err != nil {
		t.Fatalf("source filter error = %v", err)
	}
	if len(bySource.Hits) != 1 || bySource.Hits[0].SessionID != "sess-2" {
		t.Fatalf("source filter hits = %+v", bySource.Hits)
	}

	bySession, err := store.SearchSessionMessages(ctx, model.SessionSearchQuery{
		Query: "database", SessionID: "sess-1", Context: 1,
	})
	if err != nil {
		t.Fatalf("session filter error = %v", err)
	}
	if len(bySession.Hits) != 2 {
		t.Fatalf("session filter hits = %d, want 2", len(bySession.Hits))
	}
	for _, hit := range bySession.Hits {
		if hit.SessionID != "sess-1" {
			t.Fatalf("session filter leaked %q", hit.SessionID)
		}
	}

	after := base.Add(90 * time.Second)
	byTime, err := store.SearchSessionMessages(ctx, model.SessionSearchQuery{
		Query: "database", After: &after, Context: 1,
	})
	if err != nil {
		t.Fatalf("after filter error = %v", err)
	}
	if len(byTime.Hits) != 2 {
		t.Fatalf("after filter hits = %d, want 2", len(byTime.Hits))
	}
	before := base.Add(3 * time.Minute)
	byTime, err = store.SearchSessionMessages(ctx, model.SessionSearchQuery{
		Query: "database", Before: &before, Context: 1,
	})
	if err != nil {
		t.Fatalf("before filter error = %v", err)
	}
	if len(byTime.Hits) != 2 || byTime.Hits[0].SessionID != "sess-1" {
		t.Fatalf("before filter hits = %+v", byTime.Hits)
	}
}

func TestSearchSessionMessagesCJKAndSpecialCharacters(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())
	mustAppendMessages(t, store, "sess-1",
		searchTestMessage(model.RoleUser, "你好世界，数据库迁移完成", testBaseTime),
		searchTestMessage(model.RoleAssistant, "migration completed successfully", testBaseTime.Add(time.Minute)),
	)

	for _, query := range []string{"你好世界", "数据库", "迁移", "数据库迁移"} {
		result, err := store.SearchSessionMessages(ctx, model.SessionSearchQuery{Query: query})
		if err != nil {
			t.Fatalf("SearchSessionMessages(%q) error = %v", query, err)
		}
		if len(result.Hits) == 0 {
			t.Fatalf("SearchSessionMessages(%q) found no CJK hit", query)
		}
		if !strings.Contains(result.Hits[0].Message.Text(), "数据库") {
			t.Fatalf("CJK hit text = %q", result.Hits[0].Message.Text())
		}
	}

	// Special characters and FTS operators must be treated as literal text,
	// never as query syntax.
	for _, query := range []string{
		`"quoted"`,
		`(paren)`,
		`AND OR NOT NEAR`,
		`alpha "unterminated`,
		`-plus +minus ^caret :colon`,
		`migration*`,
		`50%_off`,
		`back\slash`,
		`*`,
		`-`,
		`+`,
		`:`,
		`()`,
		`^`,
		`NEAR(a b)`,
		`a:b`,
	} {
		if _, err := store.SearchSessionMessages(ctx, model.SessionSearchQuery{Query: query}); err != nil {
			t.Fatalf("SearchSessionMessages(%q) error = %v", query, err)
		}
	}

	// A lone quote parses to an empty phrase, which is a validation error, not
	// an FTS/SQL failure.
	if _, err := store.SearchSessionMessages(ctx, model.SessionSearchQuery{Query: `"`}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("lone quote error = %v, want invalid input", err)
	}

	// Short CJK terms cannot be served by the trigram index and must fall back
	// to LIKE without erroring.
	for _, query := range []string{"数据", "库", "数据 迁移"} {
		result, err := store.SearchSessionMessages(ctx, model.SessionSearchQuery{Query: query})
		if err != nil {
			t.Fatalf("SearchSessionMessages(%q) error = %v", query, err)
		}
		if len(result.Hits) == 0 {
			t.Fatalf("SearchSessionMessages(%q) found no short-CJK hit", query)
		}
	}

	result, err := store.SearchSessionMessages(ctx, model.SessionSearchQuery{Query: "migra*"})
	if err != nil {
		t.Fatalf("prefix search error = %v", err)
	}
	if len(result.Hits) == 0 {
		t.Fatal("prefix search found no English hit")
	}
}

func TestSearchSessionMessagesScrollBothDirections(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())
	for i := 0; i < 5; i++ {
		mustAppendMessages(t, store, "sess-1",
			searchTestMessage(model.RoleUser, "scrollable needle entry", testBaseTime.Add(time.Duration(i)*time.Minute)))
	}

	first, err := store.SearchSessionMessages(ctx, model.SessionSearchQuery{Query: "scrollable", Limit: 2, Context: 0})
	if err != nil {
		t.Fatalf("first page error = %v", err)
	}
	if len(first.Hits) != 2 {
		t.Fatalf("first page hits = %d, want 2", len(first.Hits))
	}
	if first.NextScroll == "" {
		t.Fatal("first page has no next scroll")
	}
	if first.PrevScroll != "" {
		t.Fatal("first page should not have a previous scroll")
	}

	second, err := store.SearchSessionMessages(ctx, model.SessionSearchQuery{
		Query: "scrollable", Limit: 2, Context: 0, Scroll: first.NextScroll,
	})
	if err != nil {
		t.Fatalf("second page error = %v", err)
	}
	if len(second.Hits) != 2 {
		t.Fatalf("second page hits = %d, want 2", len(second.Hits))
	}
	if second.PrevScroll == "" {
		t.Fatal("second page has no previous scroll")
	}
	if second.Hits[0].Message.ID == first.Hits[0].Message.ID || second.Hits[0].Message.ID == first.Hits[1].Message.ID {
		t.Fatal("second page duplicated first page hits")
	}

	back, err := store.SearchSessionMessages(ctx, model.SessionSearchQuery{
		Query: "scrollable", Limit: 2, Context: 0, Scroll: second.PrevScroll,
	})
	if err != nil {
		t.Fatalf("previous page error = %v", err)
	}
	if len(back.Hits) != 2 {
		t.Fatalf("previous page hits = %d, want 2", len(back.Hits))
	}
	for i := range first.Hits {
		if back.Hits[i].Message.ID != first.Hits[i].Message.ID {
			t.Fatalf("previous page hit %d = %s, want %s", i, back.Hits[i].Message.ID, first.Hits[i].Message.ID)
		}
	}

	third, err := store.SearchSessionMessages(ctx, model.SessionSearchQuery{
		Query: "scrollable", Limit: 2, Context: 0, Scroll: second.NextScroll,
	})
	if err != nil {
		t.Fatalf("third page error = %v", err)
	}
	if len(third.Hits) != 1 {
		t.Fatalf("third page hits = %d, want 1", len(third.Hits))
	}
	if third.NextScroll != "" {
		t.Fatal("third page should be the last page")
	}
}

func TestSearchSessionMessagesRejectsInvalidScroll(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())
	mustAppendMessages(t, store, "sess-1",
		searchTestMessage(model.RoleUser, "scrollable needle", testBaseTime),
		searchTestMessage(model.RoleUser, "scrollable needle again", testBaseTime.Add(time.Minute)),
	)

	first, err := store.SearchSessionMessages(ctx, model.SessionSearchQuery{Query: "scrollable", Limit: 1, Context: 0})
	if err != nil {
		t.Fatalf("first page error = %v", err)
	}
	if first.NextScroll == "" {
		t.Fatal("expected a next scroll")
	}

	tests := []struct {
		name  string
		query model.SessionSearchQuery
	}{
		{name: "garbage", query: model.SessionSearchQuery{Query: "scrollable", Scroll: "not-a-cursor"}},
		{name: "different query", query: model.SessionSearchQuery{Query: "needle", Scroll: first.NextScroll}},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			if _, err := store.SearchSessionMessages(ctx, test.query); !model.IsCode(err, model.CodeInvalidInput) {
				t.Fatalf("error = %v, want invalid input", err)
			}
		})
	}
}

func TestSearchSessionMessagesValidatesInput(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())
	mustAppendMessages(t, store, "sess-1",
		searchTestMessage(model.RoleUser, "some content", testBaseTime))

	earlier := testBaseTime
	later := testBaseTime.Add(time.Hour)
	negativeContext := -1
	tests := []struct {
		name  string
		query model.SessionSearchQuery
	}{
		{name: "empty", query: model.SessionSearchQuery{Query: "   "}},
		{name: "empty phrase", query: model.SessionSearchQuery{Query: `""`}},
		{name: "nul", query: model.SessionSearchQuery{Query: "a\x00b"}},
		{name: "negative context", query: model.SessionSearchQuery{Query: "content", Context: negativeContext}},
		{name: "invalid source", query: model.SessionSearchQuery{Query: "content", Source: "carrier-pigeon"}},
		{name: "reversed time", query: model.SessionSearchQuery{Query: "content", After: &later, Before: &earlier}},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			if _, err := store.SearchSessionMessages(ctx, test.query); !model.IsCode(err, model.CodeInvalidInput) {
				t.Fatalf("error = %v, want invalid input", err)
			}
		})
	}
}
