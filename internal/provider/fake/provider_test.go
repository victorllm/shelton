package fake

import (
	"context"
	"errors"
	"testing"

	"shelton/internal/model"
	"shelton/internal/provider"
)

func validRequest() provider.Request {
	return provider.Request{
		Model:    "fake-model",
		Messages: []model.Message{model.UserMessage("hello")},
	}
}

func collect(t *testing.T, p *Provider, request provider.Request) provider.Response {
	t.Helper()
	events, err := p.Stream(context.Background(), request)
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	response, err := provider.Collect(context.Background(), events)
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	return response
}

func TestProviderDefaultResponse(t *testing.T) {
	p := New("")
	if p.Name() != "fake" {
		t.Errorf("name = %q, want fake", p.Name())
	}
	response := collect(t, p, validRequest())
	if response.Message.Text() != "fake response" {
		t.Errorf("message = %q", response.Message.Text())
	}
	if p.Calls() != 1 {
		t.Errorf("calls = %d, want 1", p.Calls())
	}
	requests := p.Requests()
	if len(requests) != 1 || requests[0].Model != "fake-model" {
		t.Errorf("requests = %#v", requests)
	}
	if len(requests[0].Messages) != 1 || requests[0].Messages[0].Text() != "hello" {
		t.Errorf("recorded messages = %#v", requests[0].Messages)
	}
}

func TestProviderScriptedResponses(t *testing.T) {
	first := provider.Response{
		Message: model.AssistantMessage("one"),
		Usage:   model.Usage{InputTokens: 3, OutputTokens: 2},
	}
	second := provider.Response{
		Message: model.Message{
			Role: model.RoleAssistant,
			ToolCalls: []model.ToolCall{
				{ID: "call-1", Name: "read_file", Arguments: []byte(`{"path":"a"}`)},
			},
			FinishReason: "tool_calls",
		},
	}
	p := New("scripted", first, second)

	response := collect(t, p, validRequest())
	if response.Message.Text() != "one" || response.Usage.InputTokens != 3 {
		t.Errorf("first response = %#v", response)
	}

	response = collect(t, p, validRequest())
	if len(response.Message.ToolCalls) != 1 || response.Message.FinishReason != "tool_calls" {
		t.Errorf("second response = %#v", response)
	}

	if _, err := p.Stream(context.Background(), validRequest()); !model.IsCode(err, model.CodeProvider) {
		t.Fatalf("exhausted Stream() = %v, want provider error", err)
	}
}

func TestProviderErrorMode(t *testing.T) {
	p := New("failing")
	sentinel := model.NewError(model.CodeRateLimited, "test", "slow down")
	p.SetError(sentinel)
	if _, err := p.Stream(context.Background(), validRequest()); !errors.Is(err, sentinel) {
		t.Fatalf("Stream() = %v, want sentinel", err)
	}
	if p.Calls() != 1 {
		t.Errorf("calls = %d, want recorded failed call", p.Calls())
	}

	p.SetError(nil)
	collect(t, p, validRequest())
}

func TestProviderEnqueue(t *testing.T) {
	p := New("queued")
	p.Enqueue(provider.Response{Message: model.AssistantMessage("later")})
	response := collect(t, p, validRequest())
	if response.Message.Text() != "later" {
		t.Errorf("message = %q", response.Message.Text())
	}
}

func TestProviderRejectsNonAssistantResponse(t *testing.T) {
	p := New("strict", provider.Response{Message: model.UserMessage("not assistant")})
	if _, err := p.Stream(context.Background(), validRequest()); !model.IsCode(err, model.CodeProvider) {
		t.Fatalf("Stream() = %v, want provider error", err)
	}
}

func TestProviderRejectsInvalidRequests(t *testing.T) {
	p := New("strict")
	if _, err := p.Stream(context.Background(), provider.Request{Model: "m"}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("Stream() = %v, want invalid input", err)
	}
}

func TestProviderContext(t *testing.T) {
	p := New("ctx")
	if _, err := p.Stream(nil, validRequest()); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("nil ctx Stream() = %v, want invalid input", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Stream(ctx, validRequest()); !model.IsCode(err, model.CodeCanceled) {
		t.Fatalf("canceled Stream() = %v, want canceled", err)
	}
}

func TestRequestsAreCopied(t *testing.T) {
	p := New("copy")
	request := validRequest()
	collect(t, p, request)
	request.Messages[0] = model.UserMessage("changed")
	recorded := p.Requests()
	if recorded[0].Messages[0].Text() != "hello" {
		t.Error("recorded request changed with caller mutation")
	}
}
