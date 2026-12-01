package anthropic

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"shelton/internal/provider"
)

type streamStartMessage struct {
	Role  string     `json:"role"`
	Usage *wireUsage `json:"usage"`
}

type streamContentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Signature string          `json:"signature"`
	Data      string          `json:"data"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
}

type streamDelta struct {
	Type         string  `json:"type"`
	Text         string  `json:"text"`
	Thinking     string  `json:"thinking"`
	Signature    string  `json:"signature"`
	PartialJSON  string  `json:"partial_json"`
	StopReason   string  `json:"stop_reason"`
	StopSequence *string `json:"stop_sequence"`
}

// streamEnvelope is one Messages API SSE event. Type duplicates the event name
// so a proxy that drops the `event:` field still works.
type streamEnvelope struct {
	Type         string              `json:"type"`
	Index        *int                `json:"index"`
	Message      *streamStartMessage `json:"message"`
	ContentBlock *streamContentBlock `json:"content_block"`
	Delta        *streamDelta        `json:"delta"`
	Usage        *wireUsage          `json:"usage"`
	Error        *wireError          `json:"error"`
}

type streamBlockState struct {
	kind         string
	text         strings.Builder
	thinking     strings.Builder
	signature    strings.Builder
	data         string
	id           string
	name         string
	initialInput json.RawMessage
	partialInput strings.Builder
	stopped      bool
}

func (b *streamBlockState) complete() completeBlock {
	input := b.initialInput
	if b.partialInput.Len() > 0 {
		input = json.RawMessage(b.partialInput.String())
	}
	return completeBlock{
		kind:      b.kind,
		text:      b.text.String(),
		thinking:  b.thinking.String(),
		signature: b.signature.String(),
		data:      b.data,
		id:        b.id,
		name:      b.name,
		input:     input,
	}
}

type sseStreamState struct {
	started    bool
	blocks     map[int]*streamBlockState
	order      []*streamBlockState
	usage      wireUsage
	stopReason string
	done       bool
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

// consumeSSE reads one Messages SSE stream and emits provider events. visible
// reports whether any text or reasoning reached the consumer; the caller uses
// it to decide whether a non-streaming fallback is safe.
func (c *Client) consumeSSE(ctx context.Context, body io.Reader, events chan<- provider.Event) (visible bool, err error) {
	scanner := newSSEScanner(body)
	state := sseStreamState{blocks: make(map[int]*streamBlockState)}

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
			// The Messages API does not send this sentinel; tolerate it for
			// compatible proxies.
			continue
		}

		var envelope streamEnvelope
		if err := json.Unmarshal([]byte(data), &envelope); err != nil {
			return visible, c.contractErrorf("malformed stream event JSON")
		}
		eventType := envelope.Type
		if eventType == "" {
			eventType = event.Event
		}

		switch eventType {
		case "ping":
			continue
		case "error":
			return visible, c.streamProviderError(envelope.Error)
		case "message_start":
			if state.started {
				return visible, c.contractErrorf("duplicate message_start event")
			}
			if envelope.Message == nil {
				return visible, c.contractErrorf("message_start event has no message")
			}
			if envelope.Message.Role != "" && envelope.Message.Role != "assistant" {
				return visible, c.contractErrorf("stream role is %q, want assistant", envelope.Message.Role)
			}
			state.started = true
			if envelope.Message.Usage != nil {
				state.usage = *envelope.Message.Usage
			}
		case "content_block_start":
			if !state.started {
				return visible, c.contractErrorf("content block arrived before message_start")
			}
			if err := c.startStreamBlock(&state, envelope); err != nil {
				return visible, err
			}
		case "content_block_delta":
			nextVisible, err := c.applyStreamDelta(ctx, &state, envelope, events)
			if nextVisible {
				visible = true
			}
			if err != nil {
				return visible, err
			}
		case "content_block_stop":
			if err := c.stopStreamBlock(&state, envelope); err != nil {
				return visible, err
			}
		case "message_delta":
			if envelope.Delta != nil {
				if envelope.Delta.StopReason != "" {
					state.stopReason = envelope.Delta.StopReason
				}
			}
			if envelope.Usage != nil {
				mergeStreamUsage(&state.usage, envelope.Usage)
			}
		case "message_stop":
			state.done = true
		default:
			// Forward-compatible: ignore unknown events that do not change the
			// assistant message.
		}
		if state.done {
			break
		}
	}

	if !state.done {
		return visible, c.contractErrorf("stream ended without a message_stop event")
	}
	if !state.started {
		return visible, c.contractErrorf("stream ended without a message_start event")
	}
	blocks := make([]completeBlock, 0, len(state.order))
	for _, block := range state.order {
		if !block.stopped {
			return visible, c.contractErrorf("stream ended with an unfinished content block")
		}
		blocks = append(blocks, block.complete())
	}
	usage, err := convertUsage(&state.usage)
	if err != nil {
		return visible, c.contractErrorf("invalid usage: %v", err)
	}
	message, err := assembleMessage(blocks, usage, state.stopReason)
	if err != nil {
		return visible, c.contractErrorf("invalid assistant message: %v", err)
	}

	for _, call := range message.ToolCalls {
		callCopy := call
		if !sendProviderEvent(ctx, events, provider.Event{Type: provider.EventToolCall, ToolCall: &callCopy}) {
			return visible, ctx.Err()
		}
	}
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

func (c *Client) startStreamBlock(state *sseStreamState, envelope streamEnvelope) error {
	if envelope.Index == nil {
		return c.contractErrorf("content_block_start event has no index")
	}
	index := *envelope.Index
	if index < 0 {
		return c.contractErrorf("content block index is negative")
	}
	if _, exists := state.blocks[index]; exists {
		return c.contractErrorf("duplicate content block index %d", index)
	}
	if envelope.ContentBlock == nil {
		return c.contractErrorf("content_block_start event has no content block")
	}
	block := &streamBlockState{
		kind:         envelope.ContentBlock.Type,
		data:         envelope.ContentBlock.Data,
		id:           envelope.ContentBlock.ID,
		name:         envelope.ContentBlock.Name,
		initialInput: envelope.ContentBlock.Input,
	}
	block.text.WriteString(envelope.ContentBlock.Text)
	block.thinking.WriteString(envelope.ContentBlock.Thinking)
	block.signature.WriteString(envelope.ContentBlock.Signature)
	switch block.kind {
	case "text", "thinking", "redacted_thinking", "tool_use":
	case "":
		return c.contractErrorf("content block has no type")
	default:
		return c.contractErrorf("unsupported content block type %q", block.kind)
	}
	state.blocks[index] = block
	state.order = append(state.order, block)
	return nil
}

func (c *Client) stopStreamBlock(state *sseStreamState, envelope streamEnvelope) error {
	if envelope.Index == nil {
		return c.contractErrorf("content_block_stop event has no index")
	}
	block, ok := state.blocks[*envelope.Index]
	if !ok {
		return c.contractErrorf("content_block_stop for unknown index %d", *envelope.Index)
	}
	if block.stopped {
		return c.contractErrorf("content block %d stopped twice", *envelope.Index)
	}
	block.stopped = true
	return nil
}

func (c *Client) applyStreamDelta(ctx context.Context, state *sseStreamState, envelope streamEnvelope, events chan<- provider.Event) (bool, error) {
	if envelope.Index == nil {
		return false, c.contractErrorf("content_block_delta event has no index")
	}
	if envelope.Delta == nil {
		return false, c.contractErrorf("content_block_delta event has no delta")
	}
	block, ok := state.blocks[*envelope.Index]
	if !ok {
		return false, c.contractErrorf("content_block_delta for unknown index %d", *envelope.Index)
	}
	if block.stopped {
		return false, c.contractErrorf("content_block_delta after block %d stopped", *envelope.Index)
	}

	visible := false
	switch envelope.Delta.Type {
	case "text_delta":
		if block.kind != "text" {
			return false, c.contractErrorf("text_delta for %s block", block.kind)
		}
		if envelope.Delta.Text == "" {
			return false, nil
		}
		block.text.WriteString(envelope.Delta.Text)
		visible = true
		if !sendProviderEvent(ctx, events, provider.Event{Type: provider.EventTextDelta, Text: envelope.Delta.Text}) {
			return visible, ctx.Err()
		}
	case "thinking_delta":
		if block.kind != "thinking" {
			return false, c.contractErrorf("thinking_delta for %s block", block.kind)
		}
		if envelope.Delta.Thinking == "" {
			return false, nil
		}
		block.thinking.WriteString(envelope.Delta.Thinking)
		visible = true
		if !sendProviderEvent(ctx, events, provider.Event{Type: provider.EventReasoningDelta, Text: envelope.Delta.Thinking}) {
			return visible, ctx.Err()
		}
	case "signature_delta":
		if block.kind != "thinking" {
			return false, c.contractErrorf("signature_delta for %s block", block.kind)
		}
		block.signature.WriteString(envelope.Delta.Signature)
	case "input_json_delta":
		if block.kind != "tool_use" {
			return false, c.contractErrorf("input_json_delta for %s block", block.kind)
		}
		block.partialInput.WriteString(envelope.Delta.PartialJSON)
	default:
		return false, c.contractErrorf("unsupported stream delta type %q", envelope.Delta.Type)
	}
	return visible, nil
}

// mergeStreamUsage applies the final output_tokens from message_delta while
// keeping the input and cache counters reported in message_start.
func mergeStreamUsage(current *wireUsage, update *wireUsage) {
	current.OutputTokens = update.OutputTokens
	if update.InputTokens != 0 {
		current.InputTokens = update.InputTokens
	}
	if update.CacheCreationInputTokens != 0 {
		current.CacheCreationInputTokens = update.CacheCreationInputTokens
	}
	if update.CacheReadInputTokens != 0 {
		current.CacheReadInputTokens = update.CacheReadInputTokens
	}
	if update.CacheCreation != nil {
		current.CacheCreation = update.CacheCreation
	}
	if update.CacheRead != nil {
		current.CacheRead = update.CacheRead
	}
}

func (c *Client) streamProviderError(providerErr *wireError) error {
	kind := ""
	detail := ""
	if providerErr != nil {
		kind = strings.TrimSpace(providerErr.Type)
		detail = strings.TrimSpace(providerErr.Message)
	}
	if kind != "" {
		detail = strings.TrimSpace(kind + ": " + detail)
	}
	if detail == "" {
		detail = "provider returned an error object"
	}
	return c.errorForType(kind, "anthropic.stream", detail)
}

func sendProviderEvent(ctx context.Context, events chan<- provider.Event, event provider.Event) bool {
	select {
	case events <- event:
		return true
	case <-ctx.Done():
		return false
	}
}
