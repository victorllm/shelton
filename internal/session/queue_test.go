package session_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"shelton/internal/agent"
	"shelton/internal/model"
	"shelton/internal/session"
)

type fakeQueueStore struct {
	mu            sync.Mutex
	enqueued      []string
	claimed       []string
	finished      []string
	finishErr     []model.SessionQueueState
	claimFailures int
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
	if f.claimFailures > 0 {
		f.claimFailures--
		return errors.New("transient claim failure")
	}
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

func TestActorClaimFailureRequeuesWithoutDroppingMessage(t *testing.T) {
	queue := &fakeQueueStore{claimFailures: 1}
	runner := &fakeRunner{}
	actor := newActor(t, runner, func(options *session.Options) {
		options.QueueStore = queue
	})
	if err := actor.Submit(context.Background(), "retry me"); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	outcome := receive(t, actor)
	if outcome.Err != nil || outcome.Turn.Status != agent.TurnStatusCompleted {
		t.Fatalf("outcome = %#v", outcome)
	}
	if runner.callCount() != 1 {
		t.Fatalf("runner calls = %d, want 1", runner.callCount())
	}
	queue.mu.Lock()
	defer queue.mu.Unlock()
	if len(queue.claimed) != 2 || len(queue.finished) != 1 {
		t.Fatalf("queue = %+v", queue)
	}
}
