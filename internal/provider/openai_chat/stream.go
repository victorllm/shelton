package openaichat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"shelton/internal/model"
	"shelton/internal/provider"
)

// Chat Completions streaming chunks. The delta fields mirror the non-streaming
// response but are partial; tool call arguments arrive as string fragments.
type chatStreamChunk struct {
	ID      string             `json:"id"`
	Model   string             `json:"model"`
	Choices []chatStreamChoice `json:"choices"`
	Usage   *chatUsage         `json:"usage"`
	Error   *chatAPIError      `json:"error"`
}

type chatStreamChoice struct {
	Index        int              `json:"index"`
	Delta        *chatStreamDelta `json:"delta"`
	FinishReason string           `json:"finish_reason"`
}

type chatStreamDelta struct {
	Role             string               `json:"role"`
	Content          json.RawMessage      `json:"content"`
	ReasoningContent string               `json:"reasoning_content"`
	Reasoning        string               `json:"reasoning"`
	ToolCalls        []chatStreamToolCall `json:"tool_calls"`
}

type chatStreamToolCall struct {
	Index    int              `json:"index"`
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function chatStreamCallFn `json:"function"`
}

type chatStreamCallFn struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type streamToolState struct {
	id        string
	callType  string
	name      strings.Builder
	arguments strings.Builder
	// Some OpenAI-compatible endpoints resend the complete arguments-so-far
	// in every chunk instead of sending only the new suffix. Track whether
	// every non-empty fragment has extended the previous one; only then can
	// the final fragment replace the concatenation.
	lastFragment string
	fragments    int
	cumulative   bool
}

type streamState struct {
	text         strings.Builder
	reasoning    strings.Builder
	toolCalls    map[int]*streamToolState
	usage        model.Usage
	finishReason string
	done         bool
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

// consumeSSE reads one Chat Completions SSE stream and emits provider events.
// visible reports whether any text or reasoning reached the consumer; the
// caller uses it to decide whether a non-streaming fallback is safe.
func (c *Client) consumeSSE(ctx context.Context, body io.Reader, events chan<- provider.Event) (visible bool, err error) {
	scanner := newSSEScanner(body)
	state := streamState{toolCalls: make(map[int]*streamToolState)}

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
		if event.Event != "" && event.Event != "message" && event.Event != "error" {
			continue
		}
		data := strings.TrimSpace(event.Data)
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			state.done = true
			break
		}

		var chunk chatStreamChunk
		if err := json.Unmarshal([]byte(event.Data), &chunk); err != nil {
			return visible, c.contractErrorf("malformed stream event JSON")
		}
		if chunk.Error != nil {
			return visible, c.streamProviderError(chunk.Error)
		}
		if chunk.Usage != nil {
			usage, err := convertUsage(chunk.Usage)
			if err != nil {
				return visible, c.contractErrorf("invalid usage: %v", err)
			}
			state.usage = usage
		}

		choice := firstStreamChoice(chunk.Choices)
		if choice == nil || choice.Delta == nil {
			continue
		}
		delta := choice.Delta
		if delta.Role != "" && delta.Role != "assistant" {
			return visible, c.contractErrorf("stream role is %q, want assistant", delta.Role)
		}
		if choice.FinishReason != "" {
			state.finishReason = choice.FinishReason
		}

		if len(delta.Content) > 0 {
			content, err := decodeResponseContent(delta.Content)
			if err != nil {
				return visible, c.contractErrorf("invalid assistant content: %v", err)
			}
			for _, part := range content {
				if part.Type != model.ContentText || part.Text == "" {
					continue
				}
				state.text.WriteString(part.Text)
				visible = true
				if !sendProviderEvent(ctx, events, provider.Event{Type: provider.EventTextDelta, Text: part.Text}) {
					return visible, ctx.Err()
				}
			}
		}
		if reasoning := streamReasoningText(delta); reasoning != "" {
			state.reasoning.WriteString(reasoning)
			visible = true
			if !sendProviderEvent(ctx, events, provider.Event{Type: provider.EventReasoningDelta, Text: reasoning}) {
				return visible, ctx.Err()
			}
		}
		for _, call := range delta.ToolCalls {
			if err := state.mergeToolCall(call); err != nil {
				return visible, c.contractErrorf("%v", err)
			}
		}
	}

	if !state.done {
		return visible, c.contractErrorf("stream ended without a [DONE] marker")
	}

	message, err := state.message()
	if err != nil {
		return visible, c.contractErrorf("invalid assistant message: %v%s", err, finishReasonDetail(state.finishReason))
	}
	for _, call := range message.ToolCalls {
		callCopy := call
		if !sendProviderEvent(ctx, events, provider.Event{Type: provider.EventToolCall, ToolCall: &callCopy}) {
			return visible, ctx.Err()
		}
	}
	usage := state.usage
	if !sendProviderEvent(ctx, events, provider.Event{Type: provider.EventUsage, Usage: &usage}) {
		return visible, ctx.Err()
	}
	messageCopy := message
	if !sendProviderEvent(ctx, events, provider.Event{
		Type:         provider.EventCompleted,
		Message:      &messageCopy,
		FinishReason: message.FinishReason,
	}) {
		return visible, ctx.Err()
	}
	return visible, nil
}

func firstStreamChoice(choices []chatStreamChoice) *chatStreamChoice {
	for i := range choices {
		if choices[i].Index == 0 {
			return &choices[i]
		}
	}
	if len(choices) > 0 {
		return &choices[0]
	}
	return nil
}

func streamReasoningText(delta *chatStreamDelta) string {
	if delta.ReasoningContent != "" {
		return delta.ReasoningContent
	}
	return delta.Reasoning
}

func (s *streamState) mergeToolCall(call chatStreamToolCall) error {
	if call.Index < 0 {
		return fmt.Errorf("tool call index is negative")
	}
	if call.Type != "" && call.Type != "function" {
		return fmt.Errorf("tool call %d has unsupported type %q", call.Index, call.Type)
	}
	state := s.toolCalls[call.Index]
	if state == nil {
		state = &streamToolState{}
		s.toolCalls[call.Index] = state
	}
	if call.ID != "" {
		if state.id != "" && state.id != call.ID {
			return fmt.Errorf("tool call %d changed id", call.Index)
		}
		state.id = call.ID
	}
	if call.Type != "" {
		state.callType = call.Type
	}
	if call.Function.Name != "" {
		state.name.WriteString(call.Function.Name)
	}
	if len(call.Function.Arguments) > 0 {
		argument, err := decodeStreamArguments(call.Function.Arguments)
		if err != nil {
			return fmt.Errorf("tool call %d has malformed argument fragments", call.Index)
		}
		state.arguments.WriteString(argument)
		if argument != "" {
			if state.fragments == 0 {
				state.cumulative = true
			} else if !strings.HasPrefix(argument, state.lastFragment) {
				state.cumulative = false
			}
			state.lastFragment = argument
			state.fragments++
		}
	}
	return nil
}

// mergedArguments combines the streamed argument fragments. Most providers
// send incremental suffixes. Some compatible endpoints (DeepSeek thinking mode)
// resend the complete arguments so far, so concatenating every chunk produces
// invalid JSON; for those, use the final fragment when it is a complete JSON
// object and every earlier fragment was one of its prefixes. The recovery only
// runs after concatenation fails, so it cannot alter a valid incremental
// stream.
func (s *streamToolState) mergedArguments() string {
	merged := s.arguments.String()
	if merged == "" {
		return "{}"
	}
	if json.Valid([]byte(merged)) || !s.cumulative || s.fragments < 2 {
		return merged
	}
	candidate := bytes.TrimSpace([]byte(s.lastFragment))
	if len(candidate) == 0 || candidate[0] != '{' || !json.Valid(candidate) {
		return merged
	}
	return s.lastFragment
}

func decodeStreamArguments(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", nil
	}
	if trimmed[0] == '"' {
		var fragment string
		if err := json.Unmarshal(trimmed, &fragment); err != nil {
			return "", err
		}
		return fragment, nil
	}
	// Some compatible endpoints send complete objects instead of fragments.
	if !json.Valid(trimmed) {
		return "", fmt.Errorf("argument fragment is not valid JSON")
	}
	return string(trimmed), nil
}

func (s *streamState) message() (model.Message, error) {
	message := model.Message{
		Role:         model.RoleAssistant,
		FinishReason: s.finishReason,
		TokenCount:   s.usage.OutputTokens,
	}
	if text := s.text.String(); text != "" {
		message.Content = []model.ContentPart{model.TextPart(text)}
	}
	if reasoning := s.reasoning.String(); reasoning != "" {
		message.Reasoning = &model.Reasoning{Text: reasoning}
	}
	if len(s.toolCalls) > 0 {
		indexes := make([]int, 0, len(s.toolCalls))
		for index := range s.toolCalls {
			indexes = append(indexes, index)
		}
		sort.Ints(indexes)
		wireCalls := make([]chatResponseToolCall, 0, len(indexes))
		for _, index := range indexes {
			state := s.toolCalls[index]
			arguments := state.mergedArguments()
			wireCalls = append(wireCalls, chatResponseToolCall{
				ID:   state.id,
				Type: state.callType,
				Function: chatResponseFunctionCall{
					Name:      state.name.String(),
					Arguments: json.RawMessage(arguments),
				},
			})
		}
		calls, err := decodeToolCalls(wireCalls)
		if err != nil {
			return model.Message{}, err
		}
		message.ToolCalls = calls
	}
	if err := message.Validate(); err != nil {
		return model.Message{}, err
	}
	return message, nil
}

func (c *Client) streamProviderError(err *chatAPIError) error {
	detail := strings.TrimSpace(err.Message)
	if err.Type != "" {
		detail = strings.TrimSpace(err.Type + ": " + detail)
	}
	if detail == "" {
		detail = "provider returned an error object"
	}
	return c.contractErrorf("provider error: %s", detail)
}

func sendProviderEvent(ctx context.Context, events chan<- provider.Event, event provider.Event) bool {
	select {
	case events <- event:
		return true
	case <-ctx.Done():
		return false
	}
}
