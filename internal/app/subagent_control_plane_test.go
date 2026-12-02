package app

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shelton/internal/model"
	"shelton/internal/store/sqlite"
	"shelton/internal/subagent"
)

// staticExecutor is never invoked: these tests only exercise notice delivery.
type staticExecutor struct{}

func (staticExecutor) Execute(context.Context, subagent.ExecutorRequest) (subagent.Execution, error) {
	return subagent.Execution{}, model.NewError(model.CodeInternal, "test", "executor must not run")
}

func openSubagentTestStore(t *testing.T) *sqlite.Store {
	t.Helper()
	store, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func seedSubagentParent(t *testing.T, store *sqlite.Store, sessionKey string) (string, string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	conversationID := "conv-" + strings.ReplaceAll(sessionKey, ":", "-")
	sessionID := "sess-" + strings.ReplaceAll(sessionKey, ":", "-")
	if err := store.CreateConversation(ctx, model.Conversation{
		ID: conversationID, Kind: model.ConversationGateway, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	if err := store.CreateSession(ctx, model.Session{
		ID: sessionID, ConversationID: conversationID, Source: model.SourceGateway,
		Status: model.SessionActive, StartedAt: now,
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if sessionKey != "" {
		if err := store.BindSession(ctx, sqlite.Binding{
			SessionKey:      sessionKey,
			ConversationID:  conversationID,
			ActiveSessionID: sessionID,
			UpdatedAt:       now,
		}); err != nil {
			t.Fatalf("bind session: %v", err)
		}
	}
	return conversationID, sessionID
}

// seedFinishedBatch persists one task batch and finishes it in reverse order so
// the notice text must be ordered by task_index, not completion time.
func seedFinishedBatch(t *testing.T, store *sqlite.Store, conversationID, batchID string,
	goals []string,
) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	jobs := make([]model.SubagentJob, len(goals))
	for i, goal := range goals {
		jobs[i] = model.SubagentJob{
			ID:                   batchID + "-job-" + goal,
			ParentConversationID: conversationID,
			BatchID:              batchID,
			TaskIndex:            i,
			Goal:                 goal,
			Status:               model.SubagentQueued,
			CreatedAt:            now,
		}
	}
	if err := store.CreateSubagentJobs(ctx, jobs); err != nil {
		t.Fatalf("create subagent jobs: %v", err)
	}
	for i := len(jobs) - 1; i >= 0; i-- {
		if _, err := store.StartSubagentJob(ctx, jobs[i].ID); err != nil {
			t.Fatalf("start job %s: %v", jobs[i].ID, err)
		}
		if _, err := store.FinishSubagentJob(ctx, jobs[i].ID, model.SubagentDone,
			"result for "+goals[i], "", time.Now().UTC()); err != nil {
			t.Fatalf("finish job %s: %v", jobs[i].ID, err)
		}
	}
}

func newSubagentTestManager(t *testing.T, store *sqlite.Store,
	notices subagent.NoticeDeliverer,
) *subagent.Manager {
	t.Helper()
	manager, err := subagent.NewManager(subagent.Options{
		Store:    store,
		Executor: staticExecutor{},
		Logger:   discardTestLogger(),
		Notices:  notices,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = manager.Close(ctx)
	})
	return manager
}

func TestSubagentNoticeDelivererRoutesThroughGatewayInbox(t *testing.T) {
	ctx := context.Background()
	store := openSubagentTestStore(t)
	conversationID, sessionID := seedSubagentParent(t, store, "local:cli:default")
	seedFinishedBatch(t, store, conversationID, "batch-1",
		[]string{"alpha", "bravo", "charlie"})
	deliverer, err := newSubagentNoticeDeliverer(store, discardTestLogger())
	if err != nil {
		t.Fatalf("newSubagentNoticeDeliverer: %v", err)
	}
	manager := newSubagentTestManager(t, store, deliverer)

	delivered, err := manager.DeliverPending(ctx, sessionID)
	if err != nil {
		t.Fatalf("DeliverPending: %v", err)
	}
	if !delivered {
		t.Fatal("DeliverPending delivered = false")
	}

	messages, err := store.Messages(ctx, sessionID)
	if err != nil {
		t.Fatalf("Messages: %v", err)
	}
	if len(messages) != 2 {
		t.Fatalf("parent messages = %d, want 2", len(messages))
	}
	notice := messages[0].Text()
	for _, goal := range []string{"alpha", "bravo", "charlie"} {
		if !strings.Contains(notice, goal) {
			t.Fatalf("notice missing goal %q: %q", goal, notice)
		}
	}
	alpha := strings.Index(notice, "alpha")
	bravo := strings.Index(notice, "bravo")
	charlie := strings.Index(notice, "charlie")
	if !(alpha >= 0 && alpha < bravo && bravo < charlie) {
		t.Fatalf("notice is not ordered by task_index: %q", notice)
	}
	if !strings.Contains(notice, "[subagent completion] batch batch-1") {
		t.Fatalf("notice header = %q", notice)
	}
	if messages[1].Role != model.RoleAssistant {
		t.Fatalf("notice confirmation role = %s", messages[1].Role)
	}
	if _, ok := messages[0].Extras["subagent_batch"]; !ok {
		t.Fatalf("notice message lacks the subagent_batch marker: %+v", messages[0].Extras)
	}

	row, err := store.GatewayInboxByIdempotencyKey(ctx, "subagent:batch-1:notice")
	if err != nil {
		t.Fatalf("inbox row: %v", err)
	}
	if row.Status != model.GatewayInboxCompleted {
		t.Fatalf("inbox status = %s, want completed", row.Status)
	}
	if row.Kind != string("subagent_event") || row.SessionKey != "local:cli:default" {
		t.Fatalf("inbox row = %+v", row)
	}

	// A replay from the same manager and from a fresh deliverer (which runs inbox
	// recovery) must not write the notice again.
	again, err := manager.DeliverPending(ctx, sessionID)
	if err != nil || again {
		t.Fatalf("replay DeliverPending = %v, %v", again, err)
	}
	restarted, err := newSubagentNoticeDeliverer(store, discardTestLogger())
	if err != nil {
		t.Fatalf("restart newSubagentNoticeDeliverer: %v", err)
	}
	restartedManager := newSubagentTestManager(t, store, restarted)
	again, err = restartedManager.DeliverPending(ctx, sessionID)
	if err != nil || again {
		t.Fatalf("restarted DeliverPending = %v, %v", again, err)
	}
	messages, err = store.Messages(ctx, sessionID)
	if err != nil {
		t.Fatalf("Messages after replay: %v", err)
	}
	if len(messages) != 2 {
		t.Fatalf("parent messages after replay = %d, want 2", len(messages))
	}
}

func TestSubagentNoticeDelivererFallsBackForUnboundSession(t *testing.T) {
	ctx := context.Background()
	store := openSubagentTestStore(t)
	conversationID, sessionID := seedSubagentParent(t, store, "")
	seedFinishedBatch(t, store, conversationID, "batch-direct", []string{"solo"})
	deliverer, err := newSubagentNoticeDeliverer(store, discardTestLogger())
	if err != nil {
		t.Fatalf("newSubagentNoticeDeliverer: %v", err)
	}
	manager := newSubagentTestManager(t, store, deliverer)

	delivered, err := manager.DeliverPending(ctx, sessionID)
	if err != nil || !delivered {
		t.Fatalf("DeliverPending = %v, %v", delivered, err)
	}
	if _, err := store.GatewayInboxByIdempotencyKey(ctx, "subagent:batch-direct:notice"); err == nil {
		t.Fatal("unbound session wrote a gateway inbox row")
	}
	messages, err := store.Messages(ctx, sessionID)
	if err != nil {
		t.Fatalf("Messages: %v", err)
	}
	if len(messages) != 2 || !strings.Contains(messages[0].Text(), "solo") {
		t.Fatalf("direct notice messages = %+v", messages)
	}
}

func TestSubagentNoticeDelivererRequiresStore(t *testing.T) {
	if _, err := newSubagentNoticeDeliverer(nil, discardTestLogger()); err == nil {
		t.Fatal("newSubagentNoticeDeliverer(nil) succeeded, want error")
	}
}
