package agent_test

import (
	"context"
	"testing"

	"shelton/internal/agent"
	"shelton/internal/model"
	"shelton/internal/provider"
)

type captureSink struct {
	events []model.Event
}

func (s *captureSink) Emit(_ context.Context, event model.Event) {
	s.events = append(s.events, event)
}

func TestRunTurnEmitsStreamingEventsInOrder(t *testing.T) {
	store := newTestStore(t)
	streamProvider := &scriptedProvider{stream: func(ctx context.Context, call int, request provider.Request) (<-chan provider.Event, error) {
		events := make(chan provider.Event, 6)
		usage := model.Usage{InputTokens: 10, OutputTokens: 2, CacheReadTokens: 3}
		events <- provider.Event{Type: provider.EventStarted}
		events <- provider.Event{Type: provider.EventTextDelta, Text: "hel"}
		events <- provider.Event{Type: provider.EventTextDelta, Text: "lo"}
		events <- provider.Event{Type: provider.EventReasoningDelta, Text: "think"}
		events <- provider.Event{Type: provider.EventUsage, Usage: &usage}
		message := model.AssistantMessage("hello")
		message.Reasoning = &model.Reasoning{Text: "think"}
		events <- provider.Event{Type: provider.EventCompleted, Message: &message, FinishReason: "stop"}
		close(events)
		return events, nil
	}}
	sink := &captureSink{}
	runner := newTestRunner(t, store, streamProvider, agent.Options{EventSink: sink})

	result, err := runner.RunTurn(context.Background(), agent.TurnInput{SessionID: testSessionID, Text: "hi"})
	if err != nil {
		t.Fatalf("RunTurn() error = %v", err)
	}
	if result.Status != agent.TurnStatusCompleted {
		t.Fatalf("status = %q, want completed", result.Status)
	}

	wantTypes := []model.EventType{
		model.EventTurnStarted,
		model.EventModelStarted,
		model.EventModelDelta,
		model.EventModelDelta,
		model.EventModelReasoning,
		model.EventModelUsage,
		model.EventTurnFinished,
	}
	if len(sink.events) != len(wantTypes) {
		t.Fatalf("events = %#v, want %d events", sink.events, len(wantTypes))
	}
	for i, want := range wantTypes {
		got := sink.events[i]
		if got.Type != want {
			t.Errorf("event %d type = %q, want %q", i, got.Type, want)
		}
		if got.SessionID != testSessionID || got.TurnID != result.TurnID {
			t.Errorf("event %d ids = session %q turn %q", i, got.SessionID, got.TurnID)
		}
		if got.At.IsZero() {
			t.Errorf("event %d has no timestamp", i)
		}
	}
	if sink.events[2].Text != "hel" || sink.events[3].Text != "lo" {
		t.Errorf("deltas = %q/%q", sink.events[2].Text, sink.events[3].Text)
	}
	if sink.events[4].Text != "think" {
		t.Errorf("reasoning = %q", sink.events[4].Text)
	}
	if sink.events[5].Usage == nil || *sink.events[5].Usage != result.Usage {
		t.Errorf("usage event = %#v, want %#v", sink.events[5].Usage, result.Usage)
	}
	finished := sink.events[6]
	if finished.Status != string(agent.TurnStatusCompleted) {
		t.Errorf("finished status = %q", finished.Status)
	}
	if finished.Usage == nil || *finished.Usage != result.Usage {
		t.Errorf("finished usage = %#v, want %#v", finished.Usage, result.Usage)
	}
	if finished.Error != nil {
		t.Errorf("finished error = %#v, want nil", finished.Error)
	}
}

func TestRunTurnEmitsFailureEvent(t *testing.T) {
	store := newTestStore(t)
	streamProvider := &scriptedProvider{stream: func(ctx context.Context, call int, request provider.Request) (<-chan provider.Event, error) {
		return nil, model.NewError(model.CodeContextOverflow, "test.overflow", "context too long")
	}}
	sink := &captureSink{}
	runner := newTestRunner(t, store, streamProvider, agent.Options{EventSink: sink})

	result, err := runner.RunTurn(context.Background(), agent.TurnInput{SessionID: testSessionID, Text: "too much"})
	if !model.IsCode(err, model.CodeContextOverflow) {
		t.Fatalf("RunTurn() = %v, want context overflow", err)
	}
	if result.Status != agent.TurnStatusFailed {
		t.Errorf("status = %q, want failed", result.Status)
	}

	wantTypes := []model.EventType{
		model.EventTurnStarted,
		model.EventModelStarted,
		model.EventTurnFinished,
	}
	if len(sink.events) != len(wantTypes) {
		t.Fatalf("events = %#v, want %d events", sink.events, len(wantTypes))
	}
	for i, want := range wantTypes {
		if sink.events[i].Type != want {
			t.Errorf("event %d = %q, want %q", i, sink.events[i].Type, want)
		}
	}
	finished := sink.events[2]
	if finished.Status != string(agent.TurnStatusFailed) {
		t.Errorf("finished status = %q, want failed", finished.Status)
	}
	if finished.Error == nil || finished.Error.Code != model.CodeContextOverflow {
		t.Fatalf("finished error = %#v, want context overflow", finished.Error)
	}
	if finished.Error.Message != "context too long" {
		t.Errorf("finished error message = %q", finished.Error.Message)
	}
	if finished.Usage == nil || finished.Usage.Total() != 0 {
		t.Errorf("finished usage = %#v, want zero usage", finished.Usage)
	}
}
