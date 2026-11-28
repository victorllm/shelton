package provider

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"shelton/internal/model"
)

func testTemperature(value float64) *float64 { return &value }

func validRequest() Request {
	return Request{
		Model:    "test-model",
		System:   []Block{{Text: "be helpful"}},
		Messages: []model.Message{model.UserMessage("hello")},
		Tools: []ToolDefinition{{
			Name:        "read_file",
			Description: "read a file",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`),
		}},
		Temperature: testTemperature(0.2),
		MaxTokens:   100,
	}
}

func TestRequestValidate(t *testing.T) {
	tests := []struct {
		name     string
		request  Request
		wantCode model.ErrorCode
	}{
		{name: "valid", request: validRequest()},
		{
			name: "empty model",
			request: func() Request {
				r := validRequest()
				r.Model = "  "
				return r
			}(),
			wantCode: model.CodeInvalidInput,
		},
		{
			name: "no messages",
			request: func() Request {
				r := validRequest()
				r.Messages = nil
				return r
			}(),
			wantCode: model.CodeInvalidInput,
		},
		{
			name: "system message in history",
			request: func() Request {
				r := validRequest()
				r.Messages = []model.Message{model.SystemMessage("system"), model.UserMessage("hi")}
				return r
			}(),
			wantCode: model.CodeInvalidInput,
		},
		{
			name: "consecutive user messages",
			request: func() Request {
				r := validRequest()
				r.Messages = []model.Message{model.UserMessage("one"), model.UserMessage("two")}
				return r
			}(),
			wantCode: model.CodeInvalidSequence,
		},
		{
			name: "unpaired tool call",
			request: func() Request {
				r := validRequest()
				r.Messages = []model.Message{
					model.UserMessage("use a tool"),
					{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{
						{ID: "call-1", Name: "read_file", Arguments: json.RawMessage(`{}`)},
					}},
				}
				return r
			}(),
			wantCode: model.CodeInvalidSequence,
		},
		{
			name: "negative max tokens",
			request: func() Request {
				r := validRequest()
				r.MaxTokens = -1
				return r
			}(),
			wantCode: model.CodeInvalidInput,
		},
		{
			name: "temperature too low",
			request: func() Request {
				r := validRequest()
				r.Temperature = testTemperature(-0.1)
				return r
			}(),
			wantCode: model.CodeInvalidInput,
		},
		{
			name: "temperature too high",
			request: func() Request {
				r := validRequest()
				r.Temperature = testTemperature(2.1)
				return r
			}(),
			wantCode: model.CodeInvalidInput,
		},
		{
			name: "duplicate tools",
			request: func() Request {
				r := validRequest()
				r.Tools = []ToolDefinition{{Name: "same"}, {Name: "same"}}
				return r
			}(),
			wantCode: model.CodeInvalidInput,
		},
		{
			name: "invalid tool schema",
			request: func() Request {
				r := validRequest()
				r.Tools = []ToolDefinition{{Name: "bad", Parameters: json.RawMessage(`not-json`)}}
				return r
			}(),
			wantCode: model.CodeInvalidInput,
		},
		{
			name: "non-object tool schema",
			request: func() Request {
				r := validRequest()
				r.Tools = []ToolDefinition{{Name: "bad", Parameters: json.RawMessage(`[]`)}}
				return r
			}(),
			wantCode: model.CodeInvalidInput,
		},
		{
			name: "empty tool name",
			request: func() Request {
				r := validRequest()
				r.Tools = []ToolDefinition{{Name: " "}}
				return r
			}(),
			wantCode: model.CodeInvalidInput,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := test.request.Validate()
			if test.wantCode == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if !model.IsCode(err, test.wantCode) {
				t.Fatalf("Validate() = %v, want code %s", err, test.wantCode)
			}
		})
	}
}

func TestCollectSuccess(t *testing.T) {
	message := model.AssistantMessage("done")
	usage := model.Usage{InputTokens: 10, OutputTokens: 4, CacheReadTokens: 2}
	events := make(chan Event, 5)
	events <- Event{Type: EventStarted}
	events <- Event{Type: EventTextDelta, Text: "do"}
	events <- Event{Type: EventUsage, Usage: &usage}
	events <- Event{
		Type:     EventToolCall,
		ToolCall: &model.ToolCall{ID: "call-1", Name: "read_file", Arguments: json.RawMessage(`{}`)},
	}
	events <- Event{Type: EventCompleted, Message: &message}
	close(events)

	response, err := Collect(context.Background(), events)
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if response.Message.Text() != "done" {
		t.Errorf("message text = %q, want done", response.Message.Text())
	}
	if response.Usage != usage {
		t.Errorf("usage = %#v, want %#v", response.Usage, usage)
	}
}

func TestCollectWithHandlerSeesEventsInOrder(t *testing.T) {
	message := model.AssistantMessage("done")
	usage := model.Usage{InputTokens: 3, OutputTokens: 2}
	events := make(chan Event, 5)
	events <- Event{Type: EventStarted}
	events <- Event{Type: EventTextDelta, Text: "do"}
	events <- Event{Type: EventUsage, Usage: &usage}
	events <- Event{Type: EventToolCall, ToolCall: &model.ToolCall{
		ID: "call-1", Name: "read_file", Arguments: json.RawMessage(`{}`),
	}}
	events <- Event{Type: EventCompleted, Message: &message}
	close(events)

	var got []EventType
	response, err := CollectWithHandler(context.Background(), events, func(event Event) {
		got = append(got, event.Type)
	})
	if err != nil {
		t.Fatalf("CollectWithHandler() error = %v", err)
	}
	if response.Message.Text() != "done" {
		t.Errorf("message text = %q", response.Message.Text())
	}
	want := []EventType{EventStarted, EventTextDelta, EventUsage, EventToolCall, EventCompleted}
	if len(got) != len(want) {
		t.Fatalf("handler events = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("handler event %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestCollectUnknownEventIsIgnored(t *testing.T) {
	message := model.AssistantMessage("ok")
	events := make(chan Event, 2)
	events <- Event{Type: EventType("future.event")}
	events <- Event{Type: EventCompleted, Message: &message}
	close(events)

	if _, err := Collect(context.Background(), events); err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
}

func TestCollectErrors(t *testing.T) {
	typed := model.NewError(model.CodeUnauthorized, "test", "no key")
	tests := []struct {
		name     string
		events   func() <-chan Event
		wantCode model.ErrorCode
	}{
		{
			name: "stream ends without completion",
			events: func() <-chan Event {
				events := make(chan Event, 1)
				events <- Event{Type: EventTextDelta, Text: "partial"}
				close(events)
				return events
			},
			wantCode: model.CodeProvider,
		},
		{
			name: "completed without message",
			events: func() <-chan Event {
				events := make(chan Event, 1)
				events <- Event{Type: EventCompleted}
				close(events)
				return events
			},
			wantCode: model.CodeProvider,
		},
		{
			name: "invalid completed message",
			events: func() <-chan Event {
				message := model.Message{Role: "invalid"}
				events := make(chan Event, 1)
				events <- Event{Type: EventCompleted, Message: &message}
				close(events)
				return events
			},
			wantCode: model.CodeProvider,
		},
		{
			name: "completed message is not assistant",
			events: func() <-chan Event {
				message := model.UserMessage("wrong role")
				events := make(chan Event, 1)
				events <- Event{Type: EventCompleted, Message: &message}
				close(events)
				return events
			},
			wantCode: model.CodeProvider,
		},
		{
			name: "nil tool call",
			events: func() <-chan Event {
				events := make(chan Event, 1)
				events <- Event{Type: EventToolCall}
				close(events)
				return events
			},
			wantCode: model.CodeProvider,
		},
		{
			name: "negative usage",
			events: func() <-chan Event {
				usage := model.Usage{InputTokens: -1}
				events := make(chan Event, 1)
				events <- Event{Type: EventUsage, Usage: &usage}
				close(events)
				return events
			},
			wantCode: model.CodeProvider,
		},
		{
			name: "error event preserves typed code",
			events: func() <-chan Event {
				events := make(chan Event, 1)
				events <- Event{Type: EventError, Err: typed}
				close(events)
				return events
			},
			wantCode: model.CodeUnauthorized,
		},
		{
			name: "error event wraps plain error",
			events: func() <-chan Event {
				events := make(chan Event, 1)
				events <- Event{Type: EventError, Err: errors.New("boom")}
				close(events)
				return events
			},
			wantCode: model.CodeProvider,
		},
		{
			name: "error event without error",
			events: func() <-chan Event {
				events := make(chan Event, 1)
				events <- Event{Type: EventError}
				close(events)
				return events
			},
			wantCode: model.CodeProvider,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := Collect(context.Background(), test.events())
			if !model.IsCode(err, test.wantCode) {
				t.Fatalf("Collect() = %v, want code %s", err, test.wantCode)
			}
		})
	}
}

func TestCollectContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := Collect(ctx, make(chan Event))
	if !model.IsCode(err, model.CodeCanceled) {
		t.Fatalf("Collect(open stream) = %v, want canceled", err)
	}

	// A provider commonly closes its event channel when the caller cancels.
	// The closed stream must not be reported as a provider contract error.
	closed := make(chan Event)
	close(closed)
	_, err = Collect(ctx, closed)
	if !model.IsCode(err, model.CodeCanceled) {
		t.Fatalf("Collect(closed stream) = %v, want canceled", err)
	}
}

func TestCollectNilContext(t *testing.T) {
	_, err := Collect(nil, make(chan Event))
	if !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("Collect(nil ctx) = %v, want invalid input", err)
	}
}
