package session_test

import (
	"context"
	"sync"
	"testing"

	"shelton/internal/model"
	"shelton/internal/session"
)

type fakeQueueStore struct {
	mu        sync.Mutex
	enqueued  []string
	claimed   []string
	finished  []string
	finishErr []model.SessionQueueState
}

func (f *fakeQueueStore) Enqueue(_ context.Context, text string, _ []model.ContentPart) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.enqueued = append(f.enqueued, text)
	return "q-1", nil
}

func (f *fakeQueueStore) Claim(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claimed = append(f.claimed, id)
	return nil
}

func (f *fakeQueueStore) Finish(_ context.Context, id string, state model.SessionQueueState, _, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.finished = append(f.finished, id)
	f.finishErr = append(f.finishErr, state)
	return nil
}

func TestActorPersistsQueueLifecycle(t *testing.T) {
	queue := &fakeQueueStore{}
	actor := newActor(t, &fakeRunner{}, func(options *session.Options) {
		options.QueueStore = queue
	})
	if err := actor.Submit(context.Background(), "persist me"); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	outcome := receive(t, actor)
	if outcome.Turn.Status != "completed" {
		t.Fatalf("outcome = %+v", outcome)
	}
	queue.mu.Lock()
	defer queue.mu.Unlock()
	if len(queue.enqueued) != 1 || len(queue.claimed) != 1 || len(queue.finished) != 1 {
		t.Fatalf("queue = %+v", queue)
	}
	if queue.claimed[0] != "q-1" || queue.finished[0] != "q-1" ||
		queue.finishErr[0] != model.SessionQueueCompleted {
		t.Fatalf("queue = %+v", queue)
	}
}

func TestActorRestoreQueuedDoesNotReenqueue(t *testing.T) {
	queue := &fakeQueueStore{}
	actor := newActor(t, &fakeRunner{}, func(options *session.Options) {
		options.QueueStore = queue
	})
	if err := actor.RestoreQueued([]session.QueuedSubmission{{ID: "q-restored", Text: "restored"}}); err != nil {
		t.Fatalf("RestoreQueued: %v", err)
	}
	outcome := receive(t, actor)
	if outcome.Turn.Status != "completed" {
		t.Fatalf("outcome = %+v", outcome)
	}
	queue.mu.Lock()
	defer queue.mu.Unlock()
	if len(queue.enqueued) != 0 || len(queue.claimed) != 1 || queue.claimed[0] != "q-restored" {
		t.Fatalf("queue = %+v", queue)
	}
}
