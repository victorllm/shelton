package provider

import (
	"context"
	"sync"
	"testing"
	"time"

	"shelton/internal/model"
)

// scriptProvider runs a function per call and records the requests it saw. It
// is deliberately independent of the network so fallback policy is tested in
// isolation.
type scriptProvider struct {
	name string
	run  func(context.Context, Request, int) (<-chan Event, error)

	mu       sync.Mutex
	requests []Request
}

func (p *scriptProvider) Name() string { return p.name }

func (p *scriptProvider) Stream(ctx context.Context, request Request) (<-chan Event, error) {
	p.mu.Lock()
	p.requests = append(p.requests, request)
	call := len(p.requests)
	p.mu.Unlock()
	return p.run(ctx, request, call)
}

func (p *scriptProvider) Requests() []Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Request(nil), p.requests...)
}

func (p *scriptProvider) Calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.requests)
}

func successProvider(name, text string) *scriptProvider {
	return &scriptProvider{name: name, run: func(context.Context, Request, int) (<-chan Event, error) {
		return eventStream(
			Event{Type: EventUsage, Usage: &model.Usage{InputTokens: 3, OutputTokens: 2}},
			Event{Type: EventCompleted, Message: messagePtr(model.AssistantMessage(text)), FinishReason: "stop"},
		), nil
	}}
}

func errorProvider(name string, err error) *scriptProvider {
	return &scriptProvider{name: name, run: func(context.Context, Request, int) (<-chan Event, error) {
		return nil, err
	}}
}

func eventStream(events ...Event) <-chan Event {
	ch := make(chan Event, len(events))
	for _, event := range events {
		ch <- event
	}
	close(ch)
	return ch
}

func messagePtr(message model.Message) *model.Message { return &message }

func testTarget(name, modelID string, p Provider, maxOutput int) Target {
	info := ConservativeModelInfo(modelID)
	info.Provider = name
	if maxOutput > 0 {
		info.MaxOutputTokens = maxOutput
	}
	return Target{Provider: p, ProviderName: name, Model: modelID, Info: info}
}

func retryableProviderError() error {
	return &model.Error{Code: model.CodeProvider, Op: "test", Message: "upstream failed", Retryable: true}
}

func testRequest() Request {
	return Request{Model: "primary-model", Messages: []model.Message{model.UserMessage("hello")}}
}

func TestFallbackSwitchesProviderAndReportsActualTarget(t *testing.T) {
	primary := errorProvider("primary", retryableProviderError())
	backup := successProvider("backup", "from backup")
	provider, err := NewFallbackProvider(
		testTarget("primary", "primary-model", primary, 0),
		[]Target{testTarget("backup", "backup-model", backup, 0)},
		FallbackOptions{},
	)
	if err != nil {
		t.Fatalf("NewFallbackProvider() error = %v", err)
	}
	events, err := provider.Stream(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	response, err := Collect(context.Background(), events)
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if response.Message.Text() != "from backup" {
		t.Errorf("text = %q", response.Message.Text())
	}
	if response.ProviderName != "backup" || response.Model != "backup-model" {
		t.Errorf("served by = %q/%q, want backup/backup-model", response.ProviderName, response.Model)
	}
	if response.Info == nil || response.Info.Provider != "backup" {
		t.Errorf("info = %#v", response.Info)
	}
	if response.Usage.InputTokens != 3 || response.Usage.OutputTokens != 2 {
		t.Errorf("usage = %#v", response.Usage)
	}
	if primary.Calls() != 1 || backup.Calls() != 1 {
		t.Errorf("calls = %d/%d, want 1/1", primary.Calls(), backup.Calls())
	}
	if got := backup.Requests()[0].Model; got != "backup-model" {
		t.Errorf("backup request model = %q", got)
	}
}

func TestFallbackPolicy(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantBackup bool
	}{
		{name: "rate limited", err: &model.Error{Code: model.CodeRateLimited, Retryable: true}, wantBackup: true},
		{name: "unauthorized", err: &model.Error{Code: model.CodeUnauthorized}, wantBackup: true},
		{name: "forbidden", err: &model.Error{Code: model.CodeForbidden}, wantBackup: true},
		{name: "timeout", err: &model.Error{Code: model.CodeTimeout, Retryable: true}, wantBackup: true},
		{name: "unavailable", err: &model.Error{Code: model.CodeUnavailable, Retryable: true}, wantBackup: true},
		{name: "retryable provider", err: retryableProviderError(), wantBackup: true},
		{name: "non-retryable provider", err: &model.Error{Code: model.CodeProvider, Message: "bad request"}, wantBackup: false},
		{name: "context overflow", err: &model.Error{Code: model.CodeContextOverflow}, wantBackup: false},
		{name: "invalid input", err: &model.Error{Code: model.CodeInvalidInput}, wantBackup: false},
		{name: "untyped", err: context.Canceled, wantBackup: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			primary := errorProvider("primary", tc.err)
			backup := successProvider("backup", "ok")
			provider, err := NewFallbackProvider(
				testTarget("primary", "primary-model", primary, 0),
				[]Target{testTarget("backup", "backup-model", backup, 0)},
				FallbackOptions{},
			)
			if err != nil {
				t.Fatalf("NewFallbackProvider() error = %v", err)
			}
			events, err := provider.Stream(context.Background(), testRequest())
			if err != nil {
				t.Fatalf("Stream() error = %v", err)
			}
			_, collectErr := Collect(context.Background(), events)
			if tc.wantBackup {
				if collectErr != nil {
					t.Fatalf("Collect() error = %v, want fallback success", collectErr)
				}
				if backup.Calls() != 1 {
					t.Errorf("backup calls = %d, want 1", backup.Calls())
				}
				return
			}
			if collectErr == nil {
				t.Fatal("Collect() succeeded, want original error")
			}
			if backup.Calls() != 0 {
				t.Errorf("backup calls = %d, want 0", backup.Calls())
			}
		})
	}
}

func TestFallbackAfterStreamErrorBeforeVisibleOutput(t *testing.T) {
	primary := &scriptProvider{name: "primary", run: func(context.Context, Request, int) (<-chan Event, error) {
		return eventStream(
			Event{Type: EventStarted},
			Event{Type: EventUsage, Usage: &model.Usage{InputTokens: 1}},
			Event{Type: EventError, Err: retryableProviderError()},
		), nil
	}}
	backup := successProvider("backup", "ok")
	provider, err := NewFallbackProvider(
		testTarget("primary", "primary-model", primary, 0),
		[]Target{testTarget("backup", "backup-model", backup, 0)},
		FallbackOptions{},
	)
	if err != nil {
		t.Fatalf("NewFallbackProvider() error = %v", err)
	}
	events, err := provider.Stream(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	response, err := Collect(context.Background(), events)
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if response.Message.Text() != "ok" || backup.Calls() != 1 {
		t.Errorf("response = %q, backup calls = %d", response.Message.Text(), backup.Calls())
	}
}

func TestFallbackAfterVisibleOutputDoesNotSwitch(t *testing.T) {
	primary := &scriptProvider{name: "primary", run: func(context.Context, Request, int) (<-chan Event, error) {
		return eventStream(
			Event{Type: EventTextDelta, Text: "partial"},
			Event{Type: EventError, Err: retryableProviderError()},
		), nil
	}}
	backup := successProvider("backup", "ok")
	provider, err := NewFallbackProvider(
		testTarget("primary", "primary-model", primary, 0),
		[]Target{testTarget("backup", "backup-model", backup, 0)},
		FallbackOptions{},
	)
	if err != nil {
		t.Fatalf("NewFallbackProvider() error = %v", err)
	}
	events, err := provider.Stream(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	if _, err := Collect(context.Background(), events); err == nil {
		t.Fatal("Collect() succeeded, want stream error")
	}
	if backup.Calls() != 0 {
		t.Errorf("backup calls = %d, want 0 after visible output", backup.Calls())
	}
}

func TestFallbackBreakerSkipsFailingProvider(t *testing.T) {
	primary := errorProvider("primary", retryableProviderError())
	backup := successProvider("backup", "ok")
	parent := NewBreakerRegistry(2, time.Hour)
	provider, err := NewFallbackProvider(
		testTarget("primary", "primary-model", primary, 0),
		[]Target{testTarget("backup", "backup-model", backup, 0)},
		FallbackOptions{Breakers: parent},
	)
	if err != nil {
		t.Fatalf("NewFallbackProvider() error = %v", err)
	}
	for i := 0; i < 3; i++ {
		events, err := provider.Stream(context.Background(), testRequest())
		if err != nil {
			t.Fatalf("Stream() error = %v", err)
		}
		if _, err := Collect(context.Background(), events); err != nil {
			t.Fatalf("Collect() call %d error = %v", i, err)
		}
	}
	if primary.Calls() != 2 {
		t.Errorf("primary calls = %d, want 2 before the breaker opened", primary.Calls())
	}
	if backup.Calls() != 3 {
		t.Errorf("backup calls = %d, want 3", backup.Calls())
	}
	if !parent.Open("primary/primary-model") {
		t.Error("breaker is not open")
	}
}

func TestFallbackAllBreakersOpen(t *testing.T) {
	primary := successProvider("primary", "primary")
	backup := successProvider("backup", "backup")
	parent := NewBreakerRegistry(1, time.Hour)
	parent.RecordFailure("primary/primary-model")
	parent.RecordFailure("backup/backup-model")
	provider, err := NewFallbackProvider(
		testTarget("primary", "primary-model", primary, 0),
		[]Target{testTarget("backup", "backup-model", backup, 0)},
		FallbackOptions{Breakers: parent},
	)
	if err != nil {
		t.Fatalf("NewFallbackProvider() error = %v", err)
	}
	events, err := provider.Stream(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	_, err = Collect(context.Background(), events)
	if !model.IsCode(err, model.CodeUnavailable) {
		t.Fatalf("Collect() error = %v, want unavailable", err)
	}
	if primary.Calls() != 0 || backup.Calls() != 0 {
		t.Errorf("providers were called with open breakers: %d/%d", primary.Calls(), backup.Calls())
	}
}

func TestFallbackClampsMaxTokens(t *testing.T) {
	primary := errorProvider("primary", retryableProviderError())
	backup := successProvider("backup", "ok")
	provider, err := NewFallbackProvider(
		testTarget("primary", "primary-model", primary, 0),
		[]Target{testTarget("backup", "backup-model", backup, 64)},
		FallbackOptions{},
	)
	if err != nil {
		t.Fatalf("NewFallbackProvider() error = %v", err)
	}
	request := testRequest()
	request.MaxTokens = 1000
	events, err := provider.Stream(context.Background(), request)
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	if _, err := Collect(context.Background(), events); err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if got := backup.Requests()[0].MaxTokens; got != 64 {
		t.Errorf("fallback max tokens = %d, want 64", got)
	}

	// A smaller caller limit is preserved.
	events, err = provider.Stream(context.Background(), func() Request {
		r := testRequest()
		r.MaxTokens = 32
		return r
	}())
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	if _, err := Collect(context.Background(), events); err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if got := backup.Requests()[1].MaxTokens; got != 32 {
		t.Errorf("fallback max tokens = %d, want 32", got)
	}
}

func TestNewFallbackProviderValidation(t *testing.T) {
	if _, err := NewFallbackProvider(Target{Model: "m"}, nil, FallbackOptions{}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("nil provider = %v, want invalid input", err)
	}
	if _, err := NewFallbackProvider(Target{Provider: successProvider("p", "x")}, nil, FallbackOptions{}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("empty model = %v, want invalid input", err)
	}
}
