package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"shelton/internal/agent"
	"shelton/internal/model"
)

// runTurn runs one agent turn while a subscription renders streaming events.
// The subscription is closed only after RunTurn returns, so events already
// emitted by the turn (including turn.finished) are delivered before output is
// finalized.
func (c *chatRuntime) runTurn(ctx context.Context, text string) (agent.TurnResult, bool, error) {
	attachments := c.takePendingAttachments()
	if c.events == nil {
		turn, err := c.runner.RunTurn(ctx, agent.TurnInput{
			SessionID: c.sessionID, Text: text, Attachments: attachments,
		})
		c.adoptTurnSession(turn)
		c.scheduleTitle(turn)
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

	turn, err := c.runner.RunTurn(ctx, agent.TurnInput{
		SessionID: c.sessionID, Text: text, Attachments: attachments,
	})
	c.adoptTurnSession(turn)
	c.scheduleTitle(turn)
	sub.Close()
	<-done
	return turn, renderer.wroteText, err
}

// scheduleTitle requests one async automatic title after a successful final
// answer. Failures are handled inside the generator and never affect the turn.
func (c *chatRuntime) scheduleTitle(turn agent.TurnResult) {
	if c.titles == nil || c.conversationID == "" {
		return
	}
	if turn.Status != agent.TurnStatusCompleted || strings.TrimSpace(turn.Message.Text()) == "" {
		return
	}
	sessionID := turn.SessionID
	if sessionID == "" {
		sessionID = c.sessionID
	}
	c.titles.Schedule(c.conversationID, sessionID, turn.TurnID, c.emitTitleEvent)
}

func (c *chatRuntime) emitTitleEvent(event model.Event) {
	sink := &auditEventSink{next: c.events, audit: c.audit}
	sink.Emit(context.Background(), event)
}

// adoptTurnSession follows a session segment created by compression, even when
// the turn ended in an error: the old segment is already ended and the child is
// the only session that may receive the next turn.
func (c *chatRuntime) adoptTurnSession(turn agent.TurnResult) {
	if turn.SessionID != "" && turn.SessionID != c.sessionID {
		c.sessionID = turn.SessionID
	}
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
	running   map[string]string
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
		r.trackTool(event, true)
		fmt.Fprintf(r.errOut, "tool: %s started\n", toolLabel(event))
	case model.EventToolProgress:
		if event.Text == "" {
			fmt.Fprintf(r.errOut, "tool: %s running\n", toolLabel(event))
			return
		}
		fmt.Fprintf(r.errOut, "tool: %s %s\n", toolLabel(event), event.Text)
	case model.EventToolFinished:
		r.trackTool(event, false)
		status := event.Status
		if status == "" {
			status = "finished"
		}
		fmt.Fprintf(r.errOut, "tool: %s %s\n", toolLabel(event), status)
	case model.EventApprovalRequested:
		r.renderApprovalRequested(event)
	case model.EventApprovalResolved:
		r.renderApprovalResolved(event)
	case model.EventContextCompressed:
		label := event.Text
		if label == "" {
			label = "context compacted"
		}
		if event.SessionID != "" {
			fmt.Fprintf(r.errOut, "%s (continued as %s)\n", label, event.SessionID)
		} else {
			fmt.Fprintf(r.errOut, "%s\n", label)
		}
	case model.EventSessionError:
		if event.Error != nil {
			fmt.Fprintf(r.errOut, "error: %s\n", eventErrorMessage(event.Error))
		}
	case model.EventTurnFinished:
		r.finishLine()
	}
}

type approvalRequestedData struct {
	ApprovalID string   `json:"approval_id"`
	Command    string   `json:"command"`
	Risk       string   `json:"risk"`
	Reasons    []string `json:"reasons,omitempty"`
}

type approvalResolvedData struct {
	ApprovalID string `json:"approval_id"`
	Decision   string `json:"decision"`
}

func (r *streamRenderer) renderApprovalRequested(event model.Event) {
	var payload approvalRequestedData
	if err := json.Unmarshal(event.Data, &payload); err != nil || payload.ApprovalID == "" {
		fmt.Fprintln(r.errOut, "approval required (details unavailable)")
		return
	}
	header := fmt.Sprintf("approval required: %s", payload.ApprovalID)
	if payload.Risk != "" {
		header += " (" + payload.Risk
		if len(payload.Reasons) > 0 {
			header += ": " + strings.Join(payload.Reasons, ", ")
		}
		header += ")"
	}
	fmt.Fprintln(r.errOut, header)
	fmt.Fprintf(r.errOut, "command: %s\n", strings.ReplaceAll(payload.Command, "\n", "\n  "))
	fmt.Fprintf(r.errOut, "reply /approve %s or /deny %s\n", payload.ApprovalID, payload.ApprovalID)
}

func (r *streamRenderer) renderApprovalResolved(event model.Event) {
	var payload approvalResolvedData
	if err := json.Unmarshal(event.Data, &payload); err != nil || payload.ApprovalID == "" {
		fmt.Fprintln(r.errOut, "approval resolved")
		return
	}
	decision := payload.Decision
	if decision == "" {
		decision = "resolved"
	}
	fmt.Fprintf(r.errOut, "approval %s: %s\n", payload.ApprovalID, decision)
}

func (r *streamRenderer) trackTool(event model.Event, started bool) {
	key := event.ToolCallID
	if key == "" {
		key = event.ToolName
	}
	if key == "" {
		return
	}
	if started {
		if r.running == nil {
			r.running = make(map[string]string)
		}
		r.running[key] = toolLabel(event)
		return
	}
	delete(r.running, key)
}

// activeTools returns the sorted display names of tools whose start event was
// seen without a matching finish event. It is used by /status.
func (r *streamRenderer) activeTools() []string {
	if r == nil || len(r.running) == 0 {
		return nil
	}
	tools := make([]string, 0, len(r.running))
	for _, name := range r.running {
		tools = append(tools, name)
	}
	sort.Strings(tools)
	return tools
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
	r.running = nil
}

// reset clears per-turn state before the next asynchronous turn.
func (r *streamRenderer) reset() {
	r.wroteText = false
	r.lastByte = 0
	r.lineEnded = false
	r.running = nil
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
