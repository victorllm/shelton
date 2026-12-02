package openairesponses

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"shelton/internal/provider"
)

// streamEvent is the shared envelope for Responses SSE events. Only the fields
// used by this adapter are decoded; unknown fields and unknown event types are
// ignored for forward compatibility.
type streamEvent struct {
	Type     string             `json:"type"`
	Delta    string             `json:"delta"`
	Response *responsesResponse `json:"response"`
	Error    *wireError         `json:"error"`

	// Top-level error events use these fields instead of a nested error object.
	Code    string `json:"code"`
	Message string `json:"message"`
	Param   string `json:"param"`
}

// limitedBodyReader bounds the total bytes read from a response body. It
// probes one extra byte at the limit so a body of exactly the limit is still
// accepted as a clean EOF.
type limitedBodyReader struct {
	reader    io.Reader
	remaining int64
}

func (r *limitedBodyReader) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		var probe [1]byte
		n, err := io.ReadFull(r.reader, probe[:])
		if n > 0 {
			return 0, errResponseTooLarge
		}
		return 0, err
	}
	if int64(len(p)) > r.remaining {
		p = p[:r.remaining]
	}
	n, err := r.reader.Read(p)
	r.remaining -= int64(n)
	return n, err
}

// consumeSSE reads one Responses SSE stream and emits normalized events.
// visible reports whether any text or reasoning reached the consumer; the
// caller uses it to decide whether a non-streaming fallback is safe.
func (c *Client) consumeSSE(ctx context.Context, body io.Reader, events chan<- provider.Event) (visible bool, err error) {
	scanner := newSSEScanner(body)
	completed := false

	for {
		event, ok, scanErr := scanner.Next()
		if scanErr != nil {
			if errors.Is(scanErr, bufio.ErrTooLong) {
				return visible, c.contractErrorf("stream event exceeds the configured size limit")
			}
			return visible, classifyReadError(ctx, scanErr)
		}
		if !ok {
			break
		}
		data := strings.TrimSpace(event.Data)
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			break
		}

		var decoded streamEvent
		if err := json.Unmarshal([]byte(data), &decoded); err != nil {
			return visible, c.contractErrorf("malformed stream event JSON")
		}
		eventType := decoded.Type
		if eventType == "" {
			eventType = event.Event
		}

		switch eventType {
		case "response.output_text.delta", "response.refusal.delta":
			if decoded.Delta == "" {
				continue
			}
			visible = true
			if !sendProviderEvent(ctx, events, provider.Event{Type: provider.EventTextDelta, Text: decoded.Delta}) {
				return visible, ctx.Err()
			}
		case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
			if decoded.Delta == "" {
				continue
			}
			visible = true
			if !sendProviderEvent(ctx, events, provider.Event{Type: provider.EventReasoningDelta, Text: decoded.Delta}) {
				return visible, ctx.Err()
			}
		case "response.completed", "response.incomplete":
			if decoded.Response == nil {
				return visible, c.contractErrorf("%s event has no response object", eventType)
			}
			parsed, err := c.convertResponse(*decoded.Response)
			if err != nil {
				return visible, err
			}
			if !sendFinalEvents(ctx, events, parsed) {
				return visible, ctx.Err()
			}
			completed = true
		case "response.failed":
			if decoded.Error != nil {
				return visible, c.responseError(decoded.Error)
			}
			if decoded.Response != nil && decoded.Response.Error != nil {
				return visible, c.responseError(decoded.Response.Error)
			}
			return visible, c.contractErrorf("provider reported a failed response without error details")
		case "error":
			wireErr := decoded.Error
			if wireErr == nil {
				wireErr = &wireError{Code: decoded.Code, Message: decoded.Message, Param: decoded.Param}
			}
			return visible, c.responseError(wireErr)
		default:
			// response.created / in_progress / output_item.* / content_part.*
			// carry no information the normalized event stream needs.
		}
	}

	if !completed {
		return visible, c.contractErrorf("stream ended without a terminal response event")
	}
	return visible, nil
}

// sendFinalEvents emits the complete tool calls, usage and completed message
// from an assembled response. Tool calls are only emitted once the response is
// terminal so a failed stream cannot trigger side effects.
func sendFinalEvents(ctx context.Context, events chan<- provider.Event, parsed provider.Response) bool {
	for _, call := range parsed.Message.ToolCalls {
		callCopy := call
		if !sendProviderEvent(ctx, events, provider.Event{Type: provider.EventToolCall, ToolCall: &callCopy}) {
			return false
		}
	}
	usage := parsed.Usage
	if !sendProviderEvent(ctx, events, provider.Event{Type: provider.EventUsage, Usage: &usage}) {
		return false
	}
	message := parsed.Message
	return sendProviderEvent(ctx, events, provider.Event{
		Type:         provider.EventCompleted,
		Message:      &message,
		FinishReason: message.FinishReason,
	})
}

func sendProviderEvent(ctx context.Context, events chan<- provider.Event, event provider.Event) bool {
	select {
	case events <- event:
		return true
	case <-ctx.Done():
		return false
	}
}
