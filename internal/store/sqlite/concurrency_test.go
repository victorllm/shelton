package sqlite

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"shelton/internal/model"
)

func TestConcurrentReadersAndWriter(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())

	const messageCount = 100
	done := make(chan struct{})
	errCh := make(chan error, 8)

	var readers sync.WaitGroup
	for i := 0; i < 4; i++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				if _, err := store.Messages(ctx, "sess-1"); err != nil {
					errCh <- fmt.Errorf("read messages: %w", err)
					return
				}
				if _, err := store.GetSession(ctx, "sess-1"); err != nil {
					errCh <- fmt.Errorf("read session: %w", err)
					return
				}
				if _, err := store.ActiveSession(ctx, "conv-1"); err != nil {
					errCh <- fmt.Errorf("read active session: %w", err)
					return
				}
				time.Sleep(time.Millisecond)
			}
		}()
	}

	for i := 0; i < messageCount; i++ {
		if _, err := store.AppendMessage(ctx, "sess-1", model.UserMessage(fmt.Sprintf("message %d", i))); err != nil {
			close(done)
			readers.Wait()
			t.Fatalf("append message %d: %v", i, err)
		}
	}
	close(done)
	readers.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}

	messages, err := store.Messages(ctx, "sess-1")
	if err != nil {
		t.Fatalf("read messages: %v", err)
	}
	if len(messages) != messageCount {
		t.Errorf("messages = %d, want %d", len(messages), messageCount)
	}
	session, err := store.GetSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("read session: %v", err)
	}
	if session.MessageCount != messageCount {
		t.Errorf("message_count = %d, want %d", session.MessageCount, messageCount)
	}
}

func TestConcurrentWritersSerialize(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())

	const (
		writers       = 4
		perWriter     = 25
		expectedCount = writers * perWriter
	)
	errCh := make(chan error, writers)
	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				message := model.UserMessage(fmt.Sprintf("worker %d message %d", worker, i))
				if _, err := store.AppendMessage(ctx, "sess-1", message); err != nil {
					errCh <- fmt.Errorf("worker %d append %d: %w", worker, i, err)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	messages, err := store.Messages(ctx, "sess-1")
	if err != nil {
		t.Fatalf("read messages: %v", err)
	}
	if len(messages) != expectedCount {
		t.Errorf("messages = %d, want %d", len(messages), expectedCount)
	}
	seen := make(map[string]bool, len(messages))
	for _, message := range messages {
		if seen[message.ID] {
			t.Errorf("duplicate message id %q", message.ID)
		}
		seen[message.ID] = true
	}

	var distinctSeq int
	if err := store.db.QueryRowContext(ctx,
		`SELECT COUNT(DISTINCT seq) FROM messages WHERE session_id = ?`, "sess-1").Scan(&distinctSeq); err != nil {
		t.Fatalf("count distinct seq: %v", err)
	}
	if distinctSeq != expectedCount {
		t.Errorf("distinct seq = %d, want %d", distinctSeq, expectedCount)
	}

	session, err := store.GetSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("read session: %v", err)
	}
	if session.MessageCount != expectedCount {
		t.Errorf("message_count = %d, want %d", session.MessageCount, expectedCount)
	}
}
