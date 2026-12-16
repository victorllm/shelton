package sqlite

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"shelton/internal/model"
)

func TestSessionQueueLifecycle(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	now := time.Now().UTC()
	if err := store.CreateConversation(ctx, model.Conversation{
		ID: "conv-q", Kind: model.ConversationCLI, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	message := model.SessionQueueMessage{
		ID: "q-1", SessionKey: "cli:local:q", ConversationID: "conv-q",
		Text: "hello", State: model.SessionQueueQueued, Priority: 50,
		CreatedAt: now,
	}
	if err := store.EnqueueSessionMessage(ctx, message); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	queued, err := store.ListQueuedSessionMessages(ctx, "cli:local:q", 10)
	if err != nil || len(queued) != 1 || queued[0].Text != "hello" {
		t.Fatalf("queued = %+v err=%v", queued, err)
	}
	if err := store.ClaimSessionMessage(ctx, message.ID); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if queued, err = store.ListQueuedSessionMessages(ctx, "cli:local:q", 10); err != nil || len(queued) != 0 {
		t.Fatalf("queued after claim = %+v err=%v", queued, err)
	}
	if err := store.FinishSessionMessage(ctx, message.ID, model.SessionQueueCompleted, "", ""); err != nil {
		t.Fatalf("Finish: %v", err)
	}
}

func TestSessionQueueRecoveryInterruptsDispatchedOnly(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	now := time.Now().UTC()
	if err := store.CreateConversation(ctx, model.Conversation{
		ID: "conv-r", Kind: model.ConversationCLI, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	for _, id := range []string{"q-queued", "q-running"} {
		message := model.SessionQueueMessage{
			ID: id, SessionKey: "cli:local:r", ConversationID: "conv-r",
			Text: id, State: model.SessionQueueQueued, Priority: 50, CreatedAt: now,
		}
		if err := store.EnqueueSessionMessage(ctx, message); err != nil {
			t.Fatalf("Enqueue %s: %v", id, err)
		}
	}
	if err := store.ClaimSessionMessage(ctx, "q-running"); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if count, err := store.RecoverSessionQueue(ctx, now); err != nil || count != 1 {
		t.Fatalf("RecoverSessionQueue = %d err=%v", count, err)
	}
	queued, err := store.ListQueuedSessionMessages(ctx, "cli:local:r", 10)
	if err != nil || len(queued) != 1 || queued[0].ID != "q-queued" {
		t.Fatalf("queued after recovery = %+v err=%v", queued, err)
	}
	if count, err := store.PruneSessionQueue(ctx, now.Add(time.Hour)); err != nil || count != 1 {
		t.Fatalf("PruneSessionQueue = %d err=%v", count, err)
	}
}

func TestSessionQueueKeyStatsReportsCountsAndOldest(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	now := time.Now().UTC().Truncate(time.Second)
	if err := store.CreateConversation(ctx, model.Conversation{
		ID: "conv-stats", Kind: model.ConversationCLI, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	for index, id := range []string{"q-stats-1", "q-stats-2"} {
		message := model.SessionQueueMessage{
			ID: id, SessionKey: "cli:local:stats", ConversationID: "conv-stats",
			Text: id, State: model.SessionQueueQueued, Priority: 50,
			CreatedAt: now.Add(time.Duration(index) * time.Second),
		}
		if err := store.EnqueueSessionMessage(ctx, message); err != nil {
			t.Fatalf("Enqueue %s: %v", id, err)
		}
	}
	if err := store.ClaimSessionMessage(ctx, "q-stats-2"); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if err := store.FinishSessionMessage(ctx, "q-stats-2", model.SessionQueueCompleted, "", ""); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	stats, err := store.SessionQueueKeyStats(ctx, "cli:local:stats")
	if err != nil {
		t.Fatalf("SessionQueueKeyStats: %v", err)
	}
	if stats.Queued != 1 || stats.Terminal != 1 || stats.Dispatched != 0 {
		t.Fatalf("stats = %+v", stats)
	}
	if stats.OldestQueuedAt == nil || !stats.OldestQueuedAt.Equal(now) {
		t.Fatalf("oldest queued = %v, want %v", stats.OldestQueuedAt, now)
	}
	global, err := store.SessionQueueStats(ctx)
	if err != nil || global.Queued != 1 || global.Terminal != 1 || global.OldestQueuedAt == nil {
		t.Fatalf("global = %+v err=%v", global, err)
	}
}

func TestEnqueueSessionMessageLimitedIsAtomic(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	now := time.Now().UTC()
	if err := store.CreateConversation(ctx, model.Conversation{
		ID: "conv-limit", Kind: model.ConversationCLI, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for index := 0; index < workers; index++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			message := model.SessionQueueMessage{
				ID: "q-" + string(rune('a'+index)), SessionKey: "cli:local:limit",
				ConversationID: "conv-limit", Text: "hello", State: model.SessionQueueQueued,
				Priority: 50, CreatedAt: now,
			}
			errs <- store.EnqueueSessionMessageLimited(ctx, message, 3)
		}(index)
	}
	wg.Wait()
	close(errs)
	success, full := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			success++
		case model.IsCode(err, model.CodeQueueFull):
			full++
		default:
			t.Fatalf("unexpected enqueue error: %v", err)
		}
	}
	if success != 3 || full != workers-3 {
		t.Fatalf("success=%d full=%d, want 3/%d", success, full, workers-3)
	}
	if depth, err := store.SessionQueueDepth(ctx, "cli:local:limit"); err != nil || depth != 3 {
		t.Fatalf("depth=%d err=%v", depth, err)
	}
}
