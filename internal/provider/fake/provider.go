// Package fake provides a scripted provider.Provider for agent and router
// tests. It never performs network I/O.
package fake

import (
	"context"
	"strings"
	"sync"

	"shelton/internal/model"
	"shelton/internal/provider"
)

// Provider returns queued responses and records every request it receives.
// When no responses are configured it returns a default assistant message, so
// multi-turn agent tests can run without scripting every call.
type Provider struct {
	name string

	mu        sync.Mutex
	responses []provider.Response
	next      int
	streamErr error
	requests  []provider.Request
}

// New creates a fake provider. An empty name becomes "fake".
func New(name string, responses ...provider.Response) *Provider {
	if strings.TrimSpace(name) == "" {
		name = "fake"
	}
	return &Provider{name: name, responses: responses}
}

// Name implements provider.Provider.
func (p *Provider) Name() string { return p.name }

// SetError makes subsequent Stream calls fail immediately with err. Passing
// nil clears the error.
func (p *Provider) SetError(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.streamErr = err
}

// Enqueue appends scripted responses to the queue.
func (p *Provider) Enqueue(responses ...provider.Response) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.responses = append(p.responses, responses...)
}

// Requests returns a shallow copy of the recorded requests.
func (p *Provider) Requests() []provider.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]provider.Request, len(p.requests))
	copy(out, p.requests)
	return out
}

// Calls returns the number of recorded Stream calls.
func (p *Provider) Calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.requests)
}

// Stream implements provider.Provider. It validates the request, records it,
// and returns a closed channel with a usage event and a completed event.
func (p *Provider) Stream(ctx context.Context, request provider.Request) (<-chan provider.Event, error) {
	if ctx == nil {
		return nil, model.NewError(model.CodeInvalidInput, "fake.stream", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, model.WrapError(model.CodeCanceled, "fake.stream", err)
	}
	if err := request.Validate(); err != nil {
		return nil, err
	}

	p.mu.Lock()
	p.requests = append(p.requests, cloneRequest(request))
	if p.streamErr != nil {
		err := p.streamErr
		p.mu.Unlock()
		return nil, err
	}

	var response provider.Response
	switch {
	case len(p.responses) == 0:
		response = provider.Response{Message: model.AssistantMessage("fake response")}
	case p.next < len(p.responses):
		response = p.responses[p.next]
		p.next++
	default:
		p.mu.Unlock()
		return nil, model.NewError(model.CodeProvider, "fake.stream", "no scripted responses left")
	}
	p.mu.Unlock()

	if response.Message.Role != model.RoleAssistant {
		return nil, model.NewError(model.CodeProvider, "fake.stream", "scripted response must be an assistant message")
	}
	if err := response.Message.Validate(); err != nil {
		return nil, model.WrapError(model.CodeProvider, "fake.stream", err)
	}
	if err := response.Usage.Validate(); err != nil {
		return nil, model.WrapError(model.CodeProvider, "fake.stream", err)
	}

	events := make(chan provider.Event, 2)
	usage := response.Usage
	events <- provider.Event{Type: provider.EventUsage, Usage: &usage}
	message := response.Message
	events <- provider.Event{
		Type:         provider.EventCompleted,
		Message:      &message,
		FinishReason: message.FinishReason,
	}
	close(events)
	return events, nil
}

func cloneRequest(request provider.Request) provider.Request {
	cloned := request
	cloned.System = append([]provider.Block(nil), request.System...)
	cloned.Messages = append([]model.Message(nil), request.Messages...)
	cloned.Tools = append([]provider.ToolDefinition(nil), request.Tools...)
	if request.Temperature != nil {
		temperature := *request.Temperature
		cloned.Temperature = &temperature
	}
	return cloned
}
