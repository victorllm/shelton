package chatrt

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"shelton/internal/model"
)

// streamRenderer prints assistant deltas to stdout and tool activity to
// stderr. The final assistant message is printed by the caller only when no
// text was streamed, avoiding duplicate output for non-streaming fallbacks.
func NewRenderer(out, errOut io.Writer) *Renderer {
	return &Renderer{out: out, errOut: errOut}
}

func (r *Renderer) WroteText() bool {
	if r == nil {
		return false
	}
	return r.wroteText
}

type Renderer struct {
	out       io.Writer
	errOut    io.Writer
	wroteText bool
	lastByte  byte
	lineEnded bool
	running   map[string]string
}

func (r *Renderer) Handle(event model.Event) {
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
		fmt.Fprintf(r.errOut, "tool: %s started\n", ToolLabel(event))
	case model.EventToolProgress:
		if event.Text == "" {
			fmt.Fprintf(r.errOut, "tool: %s running\n", ToolLabel(event))
			return
		}
		fmt.Fprintf(r.errOut, "tool: %s %s\n", ToolLabel(event), event.Text)
	case model.EventToolFinished:
		r.trackTool(event, false)
		status := event.Status
		if status == "" {
			status = "finished"
		}
		fmt.Fprintf(r.errOut, "tool: %s %s\n", ToolLabel(event), status)
	case model.EventApprovalRequested:
		r.renderApprovalRequested(event)
	case model.EventApprovalResolved:
		r.renderApprovalResolved(event)
	case model.EventContextCompressed:
		label := event.Text
		if label == "" {
			label = "context compacted"
		}
		fmt.Fprintf(r.errOut, "%s\n", label)
	case model.EventSessionError:
		if event.Error != nil {
			fmt.Fprintf(r.errOut, "error: %s\n", EventErrorMessage(event.Error))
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

func (r *Renderer) renderApprovalRequested(event model.Event) {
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

func (r *Renderer) renderApprovalResolved(event model.Event) {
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

func (r *Renderer) trackTool(event model.Event, started bool) {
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
		r.running[key] = ToolLabel(event)
		return
	}
	delete(r.running, key)
}

// activeTools returns the sorted display names of tools whose start event was
// seen without a matching finish event. It is used by /status.
func (r *Renderer) ActiveTools() []string {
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
func (r *Renderer) finishLine() {
	if r.lineEnded || !r.wroteText || r.lastByte == '\n' {
		return
	}
	_, _ = io.WriteString(r.out, "\n")
	r.lineEnded = true
}

func (r *Renderer) Finish() {
	r.finishLine()
	r.running = nil
}

// reset clears per-turn state before the next asynchronous turn.
func (r *Renderer) Reset() {
	r.wroteText = false
	r.lastByte = 0
	r.lineEnded = false
	r.running = nil
}

func ToolLabel(event model.Event) string {
	if event.ToolName != "" {
		return event.ToolName
	}
	if event.ToolCallID != "" {
		return event.ToolCallID
	}
	return "tool"
}

func EventErrorMessage(err *model.Error) string {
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
