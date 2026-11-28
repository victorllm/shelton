package app

import (
	"context"
	"fmt"
	"io"

	"shelton/internal/agent"
	"shelton/internal/model"
)

// runTurn runs one agent turn while a subscription renders streaming events.
// The subscription is closed only after RunTurn returns, so events already
// emitted by the turn (including turn.finished) are delivered before output is
// finalized.
func (c *chatRuntime) runTurn(ctx context.Context, text string) (agent.TurnResult, bool, error) {
	if c.events == nil {
		turn, err := c.runner.RunTurn(ctx, agent.TurnInput{SessionID: c.sessionID, Text: text})
		return turn, false, err
	}

	sub := c.events.Subscribe()
	renderer := &streamRenderer{out: c.out, errOut: c.errOut}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for event := range sub.Events() {
			renderer.handle(event)
		}
		renderer.finish()
	}()

	turn, err := c.runner.RunTurn(ctx, agent.TurnInput{SessionID: c.sessionID, Text: text})
	sub.Close()
	<-done
	return turn, renderer.wroteText, err
}

// streamRenderer prints assistant deltas to stdout and tool activity to
// stderr. The final assistant message is printed by the caller only when no
// text was streamed, avoiding duplicate output for non-streaming fallbacks.
type streamRenderer struct {
	out       io.Writer
	errOut    io.Writer
	wroteText bool
	lastByte  byte
	lineEnded bool
}

func (r *streamRenderer) handle(event model.Event) {
	switch event.Type {
	case model.EventModelDelta:
		if event.Text == "" {
			return
		}
		_, _ = io.WriteString(r.out, event.Text)
		r.wroteText = true
		r.lastByte = event.Text[len(event.Text)-1]
	case model.EventToolStarted:
		fmt.Fprintf(r.errOut, "tool: %s started\n", toolLabel(event))
	case model.EventToolProgress:
		if event.Text == "" {
			fmt.Fprintf(r.errOut, "tool: %s running\n", toolLabel(event))
			return
		}
		fmt.Fprintf(r.errOut, "tool: %s %s\n", toolLabel(event), event.Text)
	case model.EventToolFinished:
		status := event.Status
		if status == "" {
			status = "finished"
		}
		fmt.Fprintf(r.errOut, "tool: %s %s\n", toolLabel(event), status)
	case model.EventSessionError:
		if event.Error != nil {
			fmt.Fprintf(r.errOut, "error: %s\n", eventErrorMessage(event.Error))
		}
	case model.EventTurnFinished:
		r.finishLine()
	}
}

// finishLine terminates a streamed answer with exactly one newline unless the
// provider already ended the text with one.
func (r *streamRenderer) finishLine() {
	if r.lineEnded || !r.wroteText || r.lastByte == '\n' {
		return
	}
	_, _ = io.WriteString(r.out, "\n")
	r.lineEnded = true
}

func (r *streamRenderer) finish() {
	r.finishLine()
}

func toolLabel(event model.Event) string {
	if event.ToolName != "" {
		return event.ToolName
	}
	if event.ToolCallID != "" {
		return event.ToolCallID
	}
	return "tool"
}

func eventErrorMessage(err *model.Error) string {
	if err == nil {
		return "unknown error"
	}
	if err.Message != "" {
		if err.Code != "" {
			return string(err.Code) + ": " + err.Message
		}
		return err.Message
	}
	if err.Code != "" {
		return string(err.Code)
	}
	return "unknown error"
}
