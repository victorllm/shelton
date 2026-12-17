package app

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"shelton/internal/app/kernel"
	"testing"
	"time"

	"shelton/internal/model"
)

type recordingTurnStore struct {
	marked  []string
	cleared []string
	err     error
}

func (s *recordingTurnStore) MarkTurnRunning(_ context.Context, turnID, sessionID string) error {
	s.marked = append(s.marked, turnID+"/"+sessionID)
	return s.err
}

func (s *recordingTurnStore) ClearTurnRunning(_ context.Context, turnID string) error {
	s.cleared = append(s.cleared, turnID)
	return s.err
}

type recordingEmitter struct{ events []model.Event }

func (e *recordingEmitter) Emit(_ context.Context, event model.Event) {
	e.events = append(e.events, event)
}

func TestTurnStateSinkMarksAndClearsAroundTurn(t *testing.T) {
	store := &recordingTurnStore{}
	next := &recordingEmitter{}
	sink := &kernel.TurnStateSink{Next: next, Store: store, Logger: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))}
	ctx := context.Background()

	sink.Emit(ctx, model.Event{Type: model.EventTurnStarted, SessionID: "sess-1", TurnID: "turn-1"})
	if len(store.marked) != 1 || store.marked[0] != "turn-1/sess-1" {
		t.Fatalf("marked = %v, want turn-1/sess-1", store.marked)
	}
	sink.Emit(ctx, model.Event{Type: model.EventTurnFinished, SessionID: "sess-1", TurnID: "turn-1"})
	if len(store.cleared) != 1 || store.cleared[0] != "turn-1" {
		t.Fatalf("cleared = %v, want turn-1", store.cleared)
	}
	if len(next.events) != 2 {
		t.Fatalf("forwarded events = %d, want 2", len(next.events))
	}

	// Non-turn events pass through untouched.
	sink.Emit(ctx, model.Event{Type: model.EventModelDelta, SessionID: "sess-1", TurnID: "turn-1"})
	if len(store.marked) != 1 || len(store.cleared) != 1 {
		t.Fatalf("non-turn event changed markers: marked=%v cleared=%v", store.marked, store.cleared)
	}

	// Incomplete identities are not persisted.
	sink.Emit(ctx, model.Event{Type: model.EventTurnStarted, TurnID: "turn-2"})
	sink.Emit(ctx, model.Event{Type: model.EventTurnFinished, SessionID: "sess-1"})
	if len(store.marked) != 1 || len(store.cleared) != 1 {
		t.Fatalf("incomplete events changed markers: marked=%v cleared=%v", store.marked, store.cleared)
	}
}

func TestTurnStateSinkFailureDoesNotBlockEvents(t *testing.T) {
	store := &recordingTurnStore{err: errors.New("disk full")}
	next := &recordingEmitter{}
	sink := &kernel.TurnStateSink{Next: next, Store: store, Logger: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))}

	sink.Emit(context.Background(), model.Event{Type: model.EventTurnStarted, SessionID: "sess-1", TurnID: "turn-1"})
	if len(next.events) != 1 {
		t.Fatalf("forwarded events = %d, want 1", len(next.events))
	}
}

func TestTurnStateSinkUsesOwnTimeout(t *testing.T) {
	sink := &kernel.TurnStateSink{Next: nil, Store: &timeoutTurnStore{}, Logger: nil}
	done := make(chan struct{})
	go func() {
		sink.Emit(context.Background(), model.Event{Type: model.EventTurnStarted, SessionID: "s", TurnID: "t"})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2*time.Second + 2*time.Second):
		t.Fatal("marker write did not honor its timeout")
	}
}

type timeoutTurnStore struct{}

func (timeoutTurnStore) MarkTurnRunning(ctx context.Context, _, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

func (timeoutTurnStore) ClearTurnRunning(ctx context.Context, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}
