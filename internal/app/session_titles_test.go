package app

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/agent"
	"shelton/internal/app/sessiontitles"
	"shelton/internal/model"
	"shelton/internal/provider"
	"shelton/internal/store/sqlite"
)

// titleFakeProvider is a scripted auxiliary model. A non-nil release channel
// blocks Stream after recording the call, which lets tests hold a generation
// in flight.
type titleFakeProvider struct {
	mu      sync.Mutex
	calls   int
	output  string
	usage   model.Usage
	info    *provider.ModelInfo
	err     error
	release chan struct{}
	started chan struct{}
	once    sync.Once
}

func (p *titleFakeProvider) Name() string { return "fake-title" }

func (p *titleFakeProvider) Stream(ctx context.Context, request provider.Request) (<-chan provider.Event, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	if p.started != nil {
		p.once.Do(func() { close(p.started) })
	}
	if p.err != nil {
		return nil, p.err
	}
	if p.release != nil {
		select {
		case <-p.release:
		case <-ctx.Done():
			return nil, model.WrapError(model.CodeCanceled, "fake.title", ctx.Err())
		}
	}
	events := make(chan provider.Event, 2)
	usage := p.usage
	events <- provider.Event{Type: provider.EventUsage, Usage: &usage, Info: p.info}
	message := model.AssistantMessage(p.output)
	events <- provider.Event{Type: provider.EventCompleted, Message: &message, Info: p.info}
	close(events)
	return events, nil
}

func (p *titleFakeProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func newTitleTestStore(t *testing.T) *sqlite.Store {
	t.Helper()
	store, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func seedTitleSession(t *testing.T, store *sqlite.Store, conversationID, sessionID string,
	source model.Source, userText, assistantText string,
) {
	t.Helper()
	ctx := context.Background()
	if err := store.CreateConversation(ctx, model.Conversation{
		ID:        conversationID,
		Kind:      model.ConversationCLI,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	if err := store.CreateSession(ctx, model.Session{
		ID:             sessionID,
		ConversationID: conversationID,
		Source:         source,
		Status:         model.SessionActive,
		StartedAt:      time.Now().UTC(),
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if _, err := store.AppendMessages(ctx, sessionID, []model.Message{
		model.UserMessage(userText),
		model.AssistantMessage(assistantText),
	}); err != nil {
		t.Fatalf("append messages: %v", err)
	}
}

func conversationMetadataTitle(t *testing.T, store *sqlite.Store, conversationID string) string {
	t.Helper()
	conversation, err := store.GetConversation(context.Background(), conversationID)
	if err != nil {
		t.Fatalf("get conversation: %v", err)
	}
	return conversation.Metadata[model.ConversationMetadataTitle]
}

func waitConversationTitle(t *testing.T, store *sqlite.Store, conversationID, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if got := conversationMetadataTitle(t, store, conversationID); got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("title for %s = %q, want %q", conversationID,
				conversationMetadataTitle(t, store, conversationID), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func assertNoConversationTitle(t *testing.T, store *sqlite.Store, conversationID string) {
	t.Helper()
	if got := conversationMetadataTitle(t, store, conversationID); got != "" {
		t.Fatalf("title for %s = %q, want empty", conversationID, got)
	}
}

func TestTitleGeneratorFallbackWritesOnce(t *testing.T) {
	store := newTitleTestStore(t)
	seedTitleSession(t, store, "conv-fallback", "sess-fallback", model.SourceCLI,
		"Plan the launch\nwith details", "Here is the plan.")

	generator := sessiontitles.New(sessiontitles.Options{Store: store})
	defer generator.Close()
	generator.Schedule("conv-fallback", "sess-fallback", "turn-1", nil)
	waitConversationTitle(t, store, "conv-fallback", "Plan the launch")

	// A later turn must not regenerate or overwrite the title.
	generator.Schedule("conv-fallback", "sess-fallback", "turn-2", nil)
	time.Sleep(100 * time.Millisecond)
	if got := conversationMetadataTitle(t, store, "conv-fallback"); got != "Plan the launch" {
		t.Fatalf("title changed after second schedule: %q", got)
	}
}

func TestTitleGeneratorUsesModelAndRecordsUsage(t *testing.T) {
	store := newTitleTestStore(t)
	seedTitleSession(t, store, "conv-model", "sess-model", model.SourceCLI,
		"deploy the new service", "Deployment finished successfully.")

	fake := &titleFakeProvider{
		output: "  \"Deploy\nService\"  ",
		usage:  model.Usage{InputTokens: 100, OutputTokens: 20},
		info: &provider.ModelInfo{
			ID:       "title-model",
			Provider: "fake",
			Pricing:  &provider.Pricing{InputPerMillion: 1, OutputPerMillion: 2},
		},
	}
	budgets := &agent.BudgetCounters{}
	generator := sessiontitles.New(sessiontitles.Options{
		Store:      store,
		Target:     &provider.Target{Provider: fake, ProviderName: "fake", Model: "title-model", Info: *fake.info},
		Budgets:    budgets,
		CostCapUSD: 1,
	})
	defer generator.Close()
	generator.Schedule("conv-model", "sess-model", "turn-1", nil)
	waitConversationTitle(t, store, "conv-model", "Deploy Service")

	if fake.callCount() != 1 {
		t.Fatalf("auxiliary calls = %d, want 1", fake.callCount())
	}
	usage, err := store.ConversationUsage(context.Background(), "conv-model")
	if err != nil {
		t.Fatalf("conversation usage: %v", err)
	}
	if usage.InputTokens != 100 || usage.OutputTokens != 20 {
		t.Fatalf("usage = %+v, want the title call tokens", usage)
	}
	if usage.CostUSD <= 0 {
		t.Fatalf("cost = %f, want a priced title call", usage.CostUSD)
	}
	if got := budgets.Snapshot().CostUnknown; got != 0 {
		t.Fatalf("cost_unknown = %d for a priced model", got)
	}

	// The stored metadata title is visible through the read surfaces.
	items, err := store.ListSessions(context.Background(), 10)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(items) != 1 || items[0].ConversationTitle != "Deploy Service" {
		t.Fatalf("list sessions title = %+v", items)
	}
}

func TestTitleGeneratorFallsBackOnModelFailureAndEmptyOutput(t *testing.T) {
	for name, fake := range map[string]*titleFakeProvider{
		"error": {err: model.NewError(model.CodeUnavailable, "fake.title", "offline")},
		"empty": {output: "   \n\t  "},
	} {
		t.Run(name, func(t *testing.T) {
			store := newTitleTestStore(t)
			conversationID := "conv-" + name
			sessionID := "sess-" + name
			seedTitleSession(t, store, conversationID, sessionID, model.SourceCLI,
				"fallback title text", "answer")

			generator := sessiontitles.New(sessiontitles.Options{
				Store:  store,
				Target: &provider.Target{Provider: fake, ProviderName: "fake", Model: "title-model"},
			})
			defer generator.Close()
			generator.Schedule(conversationID, sessionID, "turn-1", nil)
			waitConversationTitle(t, store, conversationID, "fallback title text")
		})
	}
}

func TestTitleGeneratorHonorsExistingTitle(t *testing.T) {
	store := newTitleTestStore(t)
	seedTitleSession(t, store, "conv-existing", "sess-existing", model.SourceCLI,
		"new question", "new answer")
	if _, err := store.SetConversationTitleIfEmpty(context.Background(), "conv-existing", "Existing title"); err != nil {
		t.Fatalf("seed title: %v", err)
	}

	fake := &titleFakeProvider{output: "replacement"}
	generator := sessiontitles.New(sessiontitles.Options{
		Store:  store,
		Target: &provider.Target{Provider: fake, ProviderName: "fake", Model: "title-model"},
	})
	defer generator.Close()
	generator.Schedule("conv-existing", "sess-existing", "turn-1", nil)
	time.Sleep(150 * time.Millisecond)
	if fake.callCount() != 0 {
		t.Fatalf("auxiliary calls = %d, want 0 for an existing title", fake.callCount())
	}
	if got := conversationMetadataTitle(t, store, "conv-existing"); got != "Existing title" {
		t.Fatalf("title = %q", got)
	}
}

func TestTitleGeneratorSkipsNonCLISources(t *testing.T) {
	for _, source := range []model.Source{model.SourceCron, model.SourceSubagent} {
		t.Run(string(source), func(t *testing.T) {
			store := newTitleTestStore(t)
			conversationID := "conv-" + string(source)
			sessionID := "sess-" + string(source)
			seedTitleSession(t, store, conversationID, sessionID, source,
				"cron prompt", "cron answer")

			fake := &titleFakeProvider{output: "should not be used"}
			generator := sessiontitles.New(sessiontitles.Options{
				Store:  store,
				Target: &provider.Target{Provider: fake, ProviderName: "fake", Model: "title-model"},
			})
			defer generator.Close()
			generator.Schedule(conversationID, sessionID, "turn-1", nil)
			time.Sleep(150 * time.Millisecond)
			if fake.callCount() != 0 {
				t.Fatalf("auxiliary calls = %d, want 0 for source %s", fake.callCount(), source)
			}
			assertNoConversationTitle(t, store, conversationID)
		})
	}
}

func TestTitleGeneratorSingleFlight(t *testing.T) {
	store := newTitleTestStore(t)
	seedTitleSession(t, store, "conv-flight", "sess-flight", model.SourceCLI,
		"one conversation", "one answer")

	fake := &titleFakeProvider{
		output:  "Single flight",
		release: make(chan struct{}),
		started: make(chan struct{}),
	}
	generator := sessiontitles.New(sessiontitles.Options{
		Store:  store,
		Target: &provider.Target{Provider: fake, ProviderName: "fake", Model: "title-model"},
	})
	defer generator.Close()

	generator.Schedule("conv-flight", "sess-flight", "turn-1", nil)
	select {
	case <-fake.started:
	case <-time.After(2 * time.Second):
		t.Fatal("first title call did not start")
	}
	generator.Schedule("conv-flight", "sess-flight", "turn-2", nil)
	time.Sleep(50 * time.Millisecond)
	if fake.callCount() != 1 {
		t.Fatalf("concurrent schedules produced %d calls, want 1", fake.callCount())
	}
	close(fake.release)
	waitConversationTitle(t, store, "conv-flight", "Single flight")
	if fake.callCount() != 1 {
		t.Fatalf("calls after completion = %d, want 1", fake.callCount())
	}
}

func TestTitleGeneratorScheduleAfterCloseIsNoop(t *testing.T) {
	store := newTitleTestStore(t)
	seedTitleSession(t, store, "conv-closed", "sess-closed", model.SourceCLI,
		"late conversation", "late answer")
	fake := &titleFakeProvider{output: "Late title"}
	generator := sessiontitles.New(sessiontitles.Options{
		Store:  store,
		Target: &provider.Target{Provider: fake, ProviderName: "fake", Model: "title-model"},
	})
	generator.Close()

	generator.Schedule("conv-closed", "sess-closed", "turn-1", nil)
	time.Sleep(100 * time.Millisecond)
	if fake.callCount() != 0 {
		t.Fatalf("auxiliary calls = %d after Close, want 0", fake.callCount())
	}
	assertNoConversationTitle(t, store, "conv-closed")
}

func TestTitleGeneratorCostUnknownEvent(t *testing.T) {
	store := newTitleTestStore(t)
	seedTitleSession(t, store, "conv-cost", "sess-cost", model.SourceCLI,
		"unpriced conversation", "answer")
	fake := &titleFakeProvider{output: "Unpriced title", usage: model.Usage{InputTokens: 10, OutputTokens: 2}}
	budgets := &agent.BudgetCounters{}
	events := make(chan model.Event, 4)
	generator := sessiontitles.New(sessiontitles.Options{
		Store:      store,
		Target:     &provider.Target{Provider: fake, ProviderName: "fake", Model: "unpriced"},
		Budgets:    budgets,
		CostCapUSD: 0.5,
	})
	defer generator.Close()
	generator.Schedule("conv-cost", "sess-cost", "turn-1", func(event model.Event) {
		events <- event
	})
	waitConversationTitle(t, store, "conv-cost", "Unpriced title")

	if got := budgets.Snapshot().CostUnknown; got != 1 {
		t.Fatalf("cost_unknown = %d, want 1", got)
	}
	select {
	case event := <-events:
		if event.Type != model.EventBudgetCostUnknown {
			t.Fatalf("event type = %s", event.Type)
		}
		if event.SessionID != "sess-cost" || event.ConversationID != "conv-cost" {
			t.Fatalf("event identity = %+v", event)
		}
		if !strings.Contains(string(event.Data), `"dimension":"cost"`) {
			t.Fatalf("event data = %s", event.Data)
		}
	case <-time.After(time.Second):
		t.Fatal("no budget.cost_unknown event")
	}
}

func TestCleanConversationTitle(t *testing.T) {
	cases := map[string]string{
		`"Quoted title"`:            "Quoted title",
		"line one\nline two":        "line one line two",
		"\x00\x01 control":          "control",
		"  multiple   spaces  ":     "multiple spaces",
		strings.Repeat("长", 100):    strings.Repeat("长", 40),
		"‘single’ “double” quotes ": "single double quotes",
		"":                          "",
	}
	for input, want := range cases {
		if got := sessiontitles.CleanConversationTitle(input); got != want {
			t.Errorf("sessiontitles.CleanConversationTitle(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestDeterministicConversationTitle(t *testing.T) {
	cases := map[string]string{
		"first line\nsecond line": "first line",
		"  padded   text  ":       "padded text",
		"\x00\x07":                "",
		"":                        "",
		strings.Repeat("ab", 100): strings.Repeat("ab", 20),
	}
	for input, want := range cases {
		if got := sessiontitles.DeterministicConversationTitle(input); got != want {
			t.Errorf("sessiontitles.DeterministicConversationTitle(%q) = %q, want %q", input, got, want)
		}
	}
}

func writeTitleChatConfig(t *testing.T, home, baseURL, titleModel string) {
	t.Helper()
	extra := ""
	if titleModel != "" {
		extra = fmt.Sprintf("auxiliary:\n  title:\n    model: %q\n", titleModel)
	}
	content := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: %q
%s`, baseURL, extra)
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

func TestChatWritesAutomaticTitle(t *testing.T) {
	for name, titleModel := range map[string]string{
		"fallback": "",
		"model":    "local/title-model",
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			server := newFakeChatServer(t)
			writeTitleChatConfig(t, home, server.URL, titleModel)

			var out, errOut bytes.Buffer
			result, err := Chat(context.Background(), ChatOptions{
				Home:    home,
				OneShot: true,
				Version: "test",
				In:      strings.NewReader("name this conversation"),
				Out:     &out,
				Err:     &errOut,
			})
			if err != nil {
				t.Fatalf("Chat() error = %v", err)
			}
			store := openChatStore(t, home)
			session, err := store.GetSession(context.Background(), result.SessionID)
			if err != nil {
				t.Fatalf("GetSession() error = %v", err)
			}
			conversation, err := store.GetConversation(context.Background(), session.ConversationID)
			if err != nil {
				t.Fatalf("GetConversation() error = %v", err)
			}
			want := "name this conversation"
			if titleModel != "" {
				want = "reply-2"
			}
			if conversation.Metadata[model.ConversationMetadataTitle] != want {
				t.Fatalf("title = %q, want %q", conversation.Metadata[model.ConversationMetadataTitle], want)
			}
			if titleModel != "" {
				models := server.capturedModels()
				if len(models) != 2 || models[1] != "title-model" {
					t.Fatalf("models = %v, want the title request on title-model", models)
				}
			}
		})
	}
}

func TestChatSkipsTitleWhenBudgetExceeded(t *testing.T) {
	home := t.TempDir()
	server := newBudgetModelServer(t)
	writeBudgetConfig(t, home, server.URL, "")

	var out, errOut bytes.Buffer
	result, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		OneShot: true,
		Version: "test",
		In:      strings.NewReader("do the sensitive task"),
		Out:     &out,
		Err:     &errOut,
	})
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	store := openChatStore(t, home)
	session, err := store.GetSession(context.Background(), result.SessionID)
	if err != nil {
		t.Fatalf("GetSession() error = %v", err)
	}
	conversation, err := store.GetConversation(context.Background(), session.ConversationID)
	if err != nil {
		t.Fatalf("GetConversation() error = %v", err)
	}
	if got := conversation.Metadata[model.ConversationMetadataTitle]; got != "" {
		t.Fatalf("title = %q after budget_exceeded", got)
	}
}

func TestRuntimeWritesAutomaticTitle(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeTitleChatConfig(t, home, fake.URL, "local/title-model")
	runtime := openTestRuntime(t, home)
	_, client := startTestAPI(t, runtime)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	stream, err := client.Subscribe(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer stream.Close()
	if _, err := client.Submit(ctx, runtimeTestKey, "summarize the release notes", false); err != nil {
		t.Fatalf("Submit() error = %v", err)
	}
	waitTurnFinished(t, stream, 10*time.Second)
	waitSessionIdle(t, client, runtimeTestKey)

	deadline := time.Now().Add(10 * time.Second)
	for {
		summaries, err := runtime.store.ListSessionSummaries(ctx, model.SessionListQuery{Limit: 10})
		if err != nil {
			t.Fatalf("list summaries: %v", err)
		}
		for _, summary := range summaries.Sessions {
			for _, key := range summary.SessionKeys {
				if key == runtimeTestKey && summary.Title == "reply-2" {
					return
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("session title not generated; summaries = %+v", summaries)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
