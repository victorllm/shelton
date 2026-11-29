package agent_test

import (
	"context"
	"errors"
	"testing"

	"shelton/internal/agent"
	"shelton/internal/model"
	"shelton/internal/provider"
	"shelton/internal/provider/fake"
)

type noticeFunc func(ctx context.Context, sessionID string) (bool, error)

func (f noticeFunc) DeliverPending(ctx context.Context, sessionID string) (bool, error) {
	return f(ctx, sessionID)
}

func TestRunnerDeliversNoticeBeforeTurn(t *testing.T) {
	store := newTestStore(t)
	var calls int
	notices := noticeFunc(func(ctx context.Context, sessionID string) (bool, error) {
		calls++
		_, err := store.AppendMessages(ctx, sessionID, []model.Message{
			model.UserMessage("[subagent completion] summary"),
			model.AssistantMessage("Subagent results received."),
		})
		return err == nil, err
	})
	p := fake.New("fake", provider.Response{Message: model.AssistantMessage("answer")})
	runner := newTestRunner(t, store, p, agent.Options{Notices: notices})

	if _, err := runner.RunTurn(context.Background(), agent.TurnInput{
		SessionID: testSessionID, Text: "continue",
	}); err != nil {
		t.Fatalf("RunTurn() error = %v", err)
	}
	if calls != 1 {
		t.Fatalf("notice calls = %d", calls)
	}
	requests := p.Requests()
	if len(requests) != 1 {
		t.Fatalf("provider requests = %d", len(requests))
	}
	messages := requests[0].Messages
	if len(messages) != 3 {
		t.Fatalf("request messages = %d: %+v", len(messages), messages)
	}
	if messages[0].Text() != "[subagent completion] summary" ||
		messages[1].Role != model.RoleAssistant ||
		messages[2].Text() != "continue" {
		t.Errorf("message order = %+v", messages)
	}
}

func TestRunnerContinuesWhenNoticeDeliveryFails(t *testing.T) {
	store := newTestStore(t)
	notices := noticeFunc(func(context.Context, string) (bool, error) {
		return false, errors.New("store unavailable")
	})
	p := fake.New("fake", provider.Response{Message: model.AssistantMessage("answer")})
	runner := newTestRunner(t, store, p, agent.Options{Notices: notices})

	if _, err := runner.RunTurn(context.Background(), agent.TurnInput{
		SessionID: testSessionID, Text: "continue",
	}); err != nil {
		t.Fatalf("RunTurn() error = %v", err)
	}
	requests := p.Requests()
	if len(requests) != 1 || len(requests[0].Messages) != 1 {
		t.Fatalf("request = %+v", requests)
	}
}

func TestRunnerNoticeCancellationAbortsTurn(t *testing.T) {
	store := newTestStore(t)
	notices := noticeFunc(func(context.Context, string) (bool, error) {
		return false, model.NewError(model.CodeCanceled, "subagent.deliver", "shutting down")
	})
	p := fake.New("fake", provider.Response{Message: model.AssistantMessage("answer")})
	runner := newTestRunner(t, store, p, agent.Options{Notices: notices})

	result, err := runner.RunTurn(context.Background(), agent.TurnInput{
		SessionID: testSessionID, Text: "continue",
	})
	if err == nil || !model.IsCode(err, model.CodeCanceled) {
		t.Fatalf("RunTurn() error = %v, want canceled", err)
	}
	if result.Status != agent.TurnStatusCanceled {
		t.Errorf("turn status = %q", result.Status)
	}
	if len(p.Requests()) != 0 {
		t.Error("provider was called after canceled notice delivery")
	}
}
