package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"shelton/internal/model"
)

// Block is one system-prompt block. Cacheable marks a stable prefix that
// providers with explicit cache breakpoints may cache independently.
type Block struct {
	Text      string `json:"text"`
	Cacheable bool   `json:"cacheable,omitempty"`
}

// ToolDefinition describes one function tool exposed to the model. Parameters
// must be a JSON Schema object.
type ToolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

// Validate checks the tool name and schema payload.
func (t ToolDefinition) Validate() error {
	if strings.TrimSpace(t.Name) == "" {
		return model.NewError(model.CodeInvalidInput, "tool_definition.validate", "tool name is empty")
	}
	if len(t.Parameters) == 0 {
		return nil
	}
	if !json.Valid(t.Parameters) {
		return model.NewError(model.CodeInvalidInput, "tool_definition.validate",
			fmt.Sprintf("tool %q parameters are invalid JSON", t.Name))
	}
	trimmed := strings.TrimSpace(string(t.Parameters))
	if !strings.HasPrefix(trimmed, "{") {
		return model.NewError(model.CodeInvalidInput, "tool_definition.validate",
			fmt.Sprintf("tool %q parameters must be a JSON object", t.Name))
	}
	return nil
}

// Request is one model invocation. System is kept separate from Messages so
// prompt builders can mark cacheable blocks; Messages must be a valid
// model.ValidateSequence history without duplicating System.
type Request struct {
	Model       string
	System      []Block
	Messages    []model.Message
	Tools       []ToolDefinition
	Temperature *float64
	MaxTokens   int
	CacheKey    string
}

// Validate checks request-level fields and the history invariants. System
// prompts must use Request.System, not a system-role message.
func (r Request) Validate() error {
	if strings.TrimSpace(r.Model) == "" {
		return model.NewError(model.CodeInvalidInput, "provider.request", "model is empty")
	}
	if len(r.Messages) == 0 {
		return model.NewError(model.CodeInvalidInput, "provider.request", "messages are empty")
	}
	for i, message := range r.Messages {
		if message.Role == model.RoleSystem {
			return model.NewError(model.CodeInvalidInput, "provider.request",
				fmt.Sprintf("messages[%d]: system prompts must use Request.System", i))
		}
	}
	if err := model.ValidateSequence(r.Messages); err != nil {
		return model.WrapError(model.CodeInvalidSequence, "provider.request", err)
	}
	if r.MaxTokens < 0 {
		return model.NewError(model.CodeInvalidInput, "provider.request", "max tokens must be non-negative")
	}
	if r.Temperature != nil && (*r.Temperature < 0 || *r.Temperature > 2) {
		return model.NewError(model.CodeInvalidInput, "provider.request", "temperature must be between 0 and 2")
	}
	seen := make(map[string]bool, len(r.Tools))
	for _, tool := range r.Tools {
		if err := tool.Validate(); err != nil {
			return err
		}
		if seen[tool.Name] {
			return model.NewError(model.CodeInvalidInput, "provider.request",
				fmt.Sprintf("duplicate tool definition %q", tool.Name))
		}
		seen[tool.Name] = true
	}
	return nil
}

// EventType identifies one normalized provider event.
type EventType string

const (
	EventStarted        EventType = "started"
	EventTextDelta      EventType = "text_delta"
	EventReasoningDelta EventType = "reasoning_delta"
	EventToolCall       EventType = "tool_call"
	EventUsage          EventType = "usage"
	EventCompleted      EventType = "completed"
	EventError          EventType = "error"
)

// Event is one normalized provider event. Deltas carry Text; EventToolCall
// carries one complete call; EventCompleted carries the authoritative final
// assistant message; EventError carries Err.
//
// ProviderName, Model and Info identify the target that actually produced the
// event. Fallback and credential-pool wrappers set them so callers can bill
// and audit the provider that served the request rather than the configured
// primary.
type Event struct {
	Type         EventType
	Text         string
	ToolCall     *model.ToolCall
	Usage        *model.Usage
	Message      *model.Message
	FinishReason string
	Err          error

	ProviderName string
	Model        string
	Info         *ModelInfo
}

// Provider streams one model response. Stream may return an error before any
// events are produced (connection, authentication, request validation). Once a
// channel is returned it must eventually be closed and end with exactly one
// EventCompleted or EventError. Non-streaming adapters may emit a single
// completed event.
type Provider interface {
	Name() string
	Stream(ctx context.Context, request Request) (<-chan Event, error)
}

// Response is a fully assembled model response. ProviderName, Model and Info
// report the target that served it when the provider was resolved through a
// fallback chain; they are zero for direct adapters.
type Response struct {
	Message model.Message
	Usage   model.Usage

	ProviderName string
	Model        string
	Info         *ModelInfo
}

// Collect drains a provider event channel into one response without observing
// intermediate events.
func Collect(ctx context.Context, events <-chan Event) (Response, error) {
	return CollectWithHandler(ctx, events, nil)
}

// CollectWithHandler drains a provider event channel into one response and
// invokes handler for every event that passes basic validation. The handler is
// called in stream order and must not block; it is intended for translating
// deltas and usage into frontend events. A nil handler is equivalent to
// Collect.
func CollectWithHandler(ctx context.Context, events <-chan Event, handler func(Event)) (Response, error) {
	if ctx == nil {
		return Response{}, model.NewError(model.CodeInvalidInput, "provider.collect", "context is nil")
	}
	var response Response
	completed := false
	for {
		// Check cancellation before accepting a closed stream: a provider that
		// closes its channel because the caller canceled must surface
		// cancellation, not a spurious "stream ended" contract error.
		if err := ctx.Err(); err != nil {
			return Response{}, model.WrapError(model.CodeCanceled, "provider.collect", err)
		}
		select {
		case <-ctx.Done():
			return Response{}, model.WrapError(model.CodeCanceled, "provider.collect", ctx.Err())
		case event, ok := <-events:
			if !ok {
				if !completed {
					// A provider that closes its channel because the caller
					// canceled must surface cancellation, not a contract error.
					if err := ctx.Err(); err != nil {
						return Response{}, model.WrapError(model.CodeCanceled, "provider.collect", err)
					}
					return Response{}, model.NewError(model.CodeProvider, "provider.collect",
						"provider stream ended without a completed event")
				}
				return response, nil
			}
			switch event.Type {
			case EventTextDelta, EventReasoningDelta, EventStarted:
				// Deltas are informative for streaming frontends. The completed
				// message is authoritative for persistence.
				if handler != nil {
					handler(event)
				}
			case EventToolCall:
				if event.ToolCall == nil {
					return Response{}, model.NewError(model.CodeProvider, "provider.collect",
						"tool call event has no tool call")
				}
				if handler != nil {
					handler(event)
				}
			case EventUsage:
				if event.Usage != nil {
					if err := event.Usage.Validate(); err != nil {
						return Response{}, model.WrapError(model.CodeProvider, "provider.collect", err)
					}
					response.Usage = *event.Usage
				}
				response.applyMetadata(event)
				if handler != nil {
					handler(event)
				}
			case EventCompleted:
				if event.Message == nil {
					return Response{}, model.NewError(model.CodeProvider, "provider.collect",
						"completed event has no message")
				}
				if event.Message.Role != model.RoleAssistant {
					return Response{}, model.NewError(model.CodeProvider, "provider.collect",
						fmt.Sprintf("completed message role is %q, want assistant", event.Message.Role))
				}
				if err := event.Message.Validate(); err != nil {
					return Response{}, model.WrapError(model.CodeProvider, "provider.collect", err)
				}
				response.Message = *event.Message
				response.applyMetadata(event)
				completed = true
				if handler != nil {
					handler(event)
				}
			case EventError:
				if event.Err == nil {
					return Response{}, model.NewError(model.CodeProvider, "provider.collect",
						"error event has no error")
				}
				if handler != nil {
					handler(event)
				}
				if model.CodeOf(event.Err) != model.CodeUnknown {
					return Response{}, event.Err
				}
				return Response{}, model.WrapError(model.CodeProvider, "provider.collect", event.Err)
			}
		}
	}
}

// applyMetadata records the serving target when an event carries it. Events
// from direct adapters leave the fields empty, so an earlier usage event's
// metadata is not cleared by a later completed event.
func (r *Response) applyMetadata(event Event) {
	if event.ProviderName != "" {
		r.ProviderName = event.ProviderName
	}
	if event.Model != "" {
		r.Model = event.Model
	}
	if event.Info != nil {
		r.Info = event.Info
	}
}
