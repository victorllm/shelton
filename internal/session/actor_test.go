package session_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"shelton/internal/agent"
	"shelton/internal/model"
	"shelton/internal/session"
)

type fakeRunner struct {
	mu      sync.Mutex
	handler func(ctx context.Context, input agent.TurnInput) (agent.TurnResult, error)
	calls   []agent.TurnInput

	compact func(ctx context.Context, sessionID string) (agent.CompactResult, error)
	reasons []string
}

func (r *fakeRunner) RunTurn(ctx context.Context, input agent.TurnInput) (agent.TurnResult, error) {
	r.mu.Lock()
	r.calls = append(r.calls, input)
	handler := r.handler
	r.mu.Unlock()
	if handler != nil {
		return handler(ctx, input)
	}
	return agent.TurnResult{
		SessionID: input.SessionID,
		Status:    agent.TurnStatusCompleted,
		Message:   model.AssistantMessage("reply to " + input.Text),
	}, nil
}

func (r *fakeRunner) Compact(ctx context.Context, sessionID string) (agent.CompactResult, error) {
	return r.compactWithReason(ctx, sessionID)
}

func (r *fakeRunner) CompactWithReason(ctx context.Context, sessionID, reason string) (agent.CompactResult, error) {
	r.mu.Lock()
	r.reasons = append(r.reasons, reason)
	r.mu.Unlock()
	return r.compactWithReason(ctx, sessionID)
}

func (r *fakeRunner) compactWithReason(ctx context.Context, sessionID string) (agent.CompactResult, error) {
	if r.compact == nil {
		return agent.CompactResult{SessionID: sessionID}, nil
	}
	return r.compact(ctx, sessionID)
}

func (r *fakeRunner) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func newActor(t *testing.T, runner session.Runner, mutate func(*session.Options)) *session.Actor {
	t.Helper()
	options := session.Options{SessionID: "sess-1", Runner: runner}
	if mutate != nil {
		mutate(&options)
	}
	actor, err := session.New(options)
	if err != nil {
		t.Fatalf("session.New() error = %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := actor.Close(ctx); err != nil {
			t.Errorf("actor.Close() error = %v", err)
		}
	})
	return actor
}

func receive(t *testing.T, actor *session.Actor) session.Outcome {
	t.Helper()
	select {
	case outcome := <-actor.Outcomes():
		return outcome
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for an outcome")
		return session.Outcome{}
	}
}

func waitIdle(t *testing.T, actor *session.Actor) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if actor.State() == session.StateIdle {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("state = %q, want idle", actor.State())
}

func TestActorRunsSubmittedTurns(t *testing.T) {
	runner := &fakeRunner{}
	actor := newActor(t, runner, nil)

	if err := actor.Submit(context.Background(), "hello"); err != nil {
		t.Fatalf("Submit() error = %v", err)
	}
	outcome := receive(t, actor)
	if outcome.Err != nil || outcome.Turn.Status != agent.TurnStatusCompleted {
		t.Fatalf("outcome = %#v", outcome)
	}
	if outcome.Turn.Message.Text() != "reply to hello" {
		t.Fatalf("message = %q", outcome.Turn.Message.Text())
	}
	if got := actor.SessionID(); got != "sess-1" {
		t.Fatalf("SessionID() = %q", got)
	}
	waitIdle(t, actor)
}

func TestActorInterruptsRunningTurnAndQueuesMessage(t *testing.T) {
	started := make(chan struct{})
	var once sync.Once
	runner := &fakeRunner{}
	runner.handler = func(ctx context.Context, input agent.TurnInput) (agent.TurnResult, error) {
		if input.Text == "first" {
			once.Do(func() { close(started) })
			<-ctx.Done()
			return agent.TurnResult{
				TurnID:    "turn-first",
				SessionID: input.SessionID,
				Status:    agent.TurnStatusCanceled,
			}, model.WrapError(model.CodeCanceled, "fake", ctx.Err())
		}
		return agent.TurnResult{
			TurnID:    "turn-" + input.Text,
			SessionID: input.SessionID,
			Status:    agent.TurnStatusCompleted,
			Message:   model.AssistantMessage("second done"),
		}, nil
	}
	actor := newActor(t, runner, nil)

	if err := actor.Submit(context.Background(), "first"); err != nil {
		t.Fatalf("Submit(first) error = %v", err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("first turn did not start")
	}
	if err := actor.Submit(context.Background(), "second"); err != nil {
		t.Fatalf("Submit(second) error = %v", err)
	}

	first := receive(t, actor)
	if !model.IsCode(first.Err, model.CodeCanceled) || first.Turn.Status != agent.TurnStatusCanceled {
		t.Fatalf("first outcome = %#v", first)
	}
	second := receive(t, actor)
	if second.Err != nil || second.Turn.Status != agent.TurnStatusCompleted {
		t.Fatalf("second outcome = %#v", second)
	}
	if matches := runner.callCount(); matches != 2 {
		t.Fatalf("runner calls = %d, want 2", matches)
	}
}

func TestActorQueueModeDoesNotCancel(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	runner := &fakeRunner{}
	runner.handler = func(ctx context.Context, input agent.TurnInput) (agent.TurnResult, error) {
		if input.Text == "first" {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return agent.TurnResult{SessionID: input.SessionID, Status: agent.TurnStatusCanceled},
					model.WrapError(model.CodeCanceled, "fake", ctx.Err())
			}
		}
		return agent.TurnResult{
			SessionID: input.SessionID,
			Status:    agent.TurnStatusCompleted,
			Message:   model.AssistantMessage("done " + input.Text),
		}, nil
	}
	actor := newActor(t, runner, func(options *session.Options) {
		options.QueueWhenRunning = true
	})

	if err := actor.Submit(context.Background(), "first"); err != nil {
		t.Fatalf("Submit(first) error = %v", err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("first turn did not start")
	}
	if err := actor.Submit(context.Background(), "second"); err != nil {
		t.Fatalf("Submit(second) error = %v", err)
	}
	select {
	case <-time.After(100 * time.Millisecond):
	case outcome := <-actor.Outcomes():
		t.Fatalf("first turn ended while queue mode was active: %#v", outcome)
	}
	close(release)

	first := receive(t, actor)
	if first.Err != nil {
		t.Fatalf("first outcome error = %v", first.Err)
	}
	second := receive(t, actor)
	if second.Err != nil || second.Turn.Message.Text() != "done second" {
		t.Fatalf("second outcome = %#v", second)
	}
}

func TestActorSubmitQueuedNeverCancels(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	runner := &fakeRunner{}
	runner.handler = func(ctx context.Context, input agent.TurnInput) (agent.TurnResult, error) {
		if input.Text == "first" {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return agent.TurnResult{SessionID: input.SessionID, Status: agent.TurnStatusCanceled},
					model.WrapError(model.CodeCanceled, "fake", ctx.Err())
			}
		}
		return agent.TurnResult{
			SessionID: input.SessionID,
			Status:    agent.TurnStatusCompleted,
			Message:   model.AssistantMessage("done " + input.Text),
		}, nil
	}
	actor := newActor(t, runner, nil)

	if err := actor.Submit(context.Background(), "first"); err != nil {
		t.Fatalf("Submit(first) error = %v", err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("first turn did not start")
	}
	if err := actor.SubmitQueued(context.Background(), "second"); err != nil {
		t.Fatalf("SubmitQueued() error = %v", err)
	}
	select {
	case <-time.After(100 * time.Millisecond):
	case outcome := <-actor.Outcomes():
		t.Fatalf("first turn ended after SubmitQueued: %#v", outcome)
	}
	close(release)
	if first := receive(t, actor); first.Err != nil {
		t.Fatalf("first outcome error = %v", first.Err)
	}
	if second := receive(t, actor); second.Err != nil || second.Turn.Message.Text() != "done second" {
		t.Fatalf("second outcome = %#v", second)
	}
}

func TestActorInterruptCancelsCurrentTurn(t *testing.T) {
	started := make(chan struct{})
	runner := &fakeRunner{}
	runner.handler = func(ctx context.Context, input agent.TurnInput) (agent.TurnResult, error) {
		close(started)
		<-ctx.Done()
		return agent.TurnResult{SessionID: input.SessionID, Status: agent.TurnStatusCanceled},
			model.WrapError(model.CodeCanceled, "fake", ctx.Err())
	}
	actor := newActor(t, runner, nil)

	if err := actor.Submit(context.Background(), "long turn"); err != nil {
		t.Fatalf("Submit() error = %v", err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("turn did not start")
	}
	if !actor.Interrupt() {
		t.Fatal("Interrupt() = false, want true")
	}
	outcome := receive(t, actor)
	if !model.IsCode(outcome.Err, model.CodeCanceled) {
		t.Fatalf("outcome error = %v", outcome.Err)
	}
	if actor.Interrupt() {
		t.Fatal("Interrupt() on idle actor = true")
	}
}

func TestActorMailboxIsBounded(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{})
	var once sync.Once
	runner := &fakeRunner{}
	runner.handler = func(ctx context.Context, input agent.TurnInput) (agent.TurnResult, error) {
		once.Do(func() { close(started) })
		<-release
		return agent.TurnResult{SessionID: input.SessionID, Status: agent.TurnStatusCompleted}, nil
	}
	actor := newActor(t, runner, func(options *session.Options) {
		options.MailboxSize = 2
		options.QueueWhenRunning = true
	})
	defer func() { close(release) }()

	if err := actor.Submit(context.Background(), "running"); err != nil {
		t.Fatalf("Submit(running) error = %v", err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("turn did not start")
	}
	if err := actor.Submit(context.Background(), "one"); err != nil {
		t.Fatalf("Submit(one) error = %v", err)
	}
	if err := actor.Submit(context.Background(), "two"); err != nil {
		t.Fatalf("Submit(two) error = %v", err)
	}
	if err := actor.Submit(context.Background(), "three"); !model.IsCode(err, model.CodeConflict) {
		t.Fatalf("Submit(three) error = %v, want conflict", err)
	}
	if got := actor.Pending(); got != 2 {
		t.Fatalf("Pending() = %d, want 2", got)
	}
}

func TestActorCompactOnlyWhenIdle(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	runner := &fakeRunner{}
	runner.handler = func(ctx context.Context, input agent.TurnInput) (agent.TurnResult, error) {
		close(started)
		<-release
		return agent.TurnResult{SessionID: input.SessionID, Status: agent.TurnStatusCompleted}, nil
	}
	runner.compact = func(ctx context.Context, sessionID string) (agent.CompactResult, error) {
		return agent.CompactResult{SessionID: "sess-child", Compressed: true}, nil
	}
	actor := newActor(t, runner, nil)

	result, err := actor.Compact(context.Background())
	if err != nil {
		t.Fatalf("Compact() error = %v", err)
	}
	if result.SessionID != "sess-child" || actor.SessionID() != "sess-child" {
		t.Fatalf("compact result = %#v, actor session = %q", result, actor.SessionID())
	}

	if err := actor.Submit(context.Background(), "run"); err != nil {
		t.Fatalf("Submit() error = %v", err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("turn did not start")
	}
	if _, err := actor.Compact(context.Background()); !model.IsCode(err, model.CodeConflict) {
		t.Fatalf("Compact(while running) error = %v, want conflict", err)
	}
	close(release)
}

func TestActorCompactWithReason(t *testing.T) {
	runner := &fakeRunner{}
	runner.compact = func(ctx context.Context, sessionID string) (agent.CompactResult, error) {
		return agent.CompactResult{SessionID: sessionID}, nil
	}
	actor := newActor(t, runner, nil)
	if _, err := actor.CompactWithReason(context.Background(), "background"); err != nil {
		t.Fatalf("CompactWithReason() error = %v", err)
	}
	runner.mu.Lock()
	reasons := append([]string(nil), runner.reasons...)
	runner.mu.Unlock()
	if len(reasons) != 1 || reasons[0] != "background" {
		t.Fatalf("reasons = %v, want background", reasons)
	}
}

func TestActorSubmitCancelsBackgroundCompaction(t *testing.T) {
	started := make(chan struct{})
	runner := &fakeRunner{}
	runner.compact = func(ctx context.Context, sessionID string) (agent.CompactResult, error) {
		close(started)
		<-ctx.Done()
		return agent.CompactResult{}, ctx.Err()
	}
	actor := newActor(t, runner, nil)
	go func() {
		_, _ = actor.CompactWithReason(context.Background(), "background")
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("background compaction did not start")
	}
	if err := actor.Submit(context.Background(), "new turn"); err != nil {
		t.Fatalf("Submit during background compaction = %v, want queued", err)
	}
	outcome := receive(t, actor)
	if outcome.Turn.Status != agent.TurnStatusCompleted {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestActorCloseCancelsAndRejectsSubmit(t *testing.T) {
	started := make(chan struct{})
	runner := &fakeRunner{}
	runner.handler = func(ctx context.Context, input agent.TurnInput) (agent.TurnResult, error) {
		close(started)
		<-ctx.Done()
		return agent.TurnResult{SessionID: input.SessionID, Status: agent.TurnStatusCanceled},
			model.WrapError(model.CodeCanceled, "fake", ctx.Err())
	}
	actor, err := session.New(session.Options{SessionID: "sess-1", Runner: runner})
	if err != nil {
		t.Fatalf("session.New() error = %v", err)
	}
	if err := actor.Submit(context.Background(), "run"); err != nil {
		t.Fatalf("Submit() error = %v", err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("turn did not start")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := actor.Close(ctx); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if err := actor.Submit(context.Background(), "after close"); !model.IsCode(err, model.CodeConflict) {
		t.Fatalf("Submit(after close) error = %v, want conflict", err)
	}
	if err := actor.Close(ctx); err != nil {
		t.Fatalf("second Close() error = %v", err)
	}
}

func TestActorConcurrentSubmitAndInterrupt(t *testing.T) {
	runner := &fakeRunner{}
	runner.handler = func(ctx context.Context, input agent.TurnInput) (agent.TurnResult, error) {
		select {
		case <-ctx.Done():
			return agent.TurnResult{SessionID: input.SessionID, Status: agent.TurnStatusCanceled},
				model.WrapError(model.CodeCanceled, "fake", ctx.Err())
		default:
			return agent.TurnResult{
				SessionID: input.SessionID,
				Status:    agent.TurnStatusCompleted,
				Message:   model.AssistantMessage("ok"),
			}, nil
		}
	}
	actor := newActor(t, runner, func(options *session.Options) {
		options.MailboxSize = 64
		options.QueueWhenRunning = true
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 50; i++ {
			_ = actor.Submit(context.Background(), "message")
			_ = actor.Interrupt()
			_ = actor.State()
			_ = actor.SessionID()
		}
	}()
	for i := 0; i < 50; i++ {
		_ = actor.Interrupt()
		_ = actor.Pending()
		_ = actor.State()
	}
	<-done
}
